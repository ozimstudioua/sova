package panel

import (
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"sova/internal/agent"
	"sova/internal/fsop"
)

// File manager over the agent. Each owner's files live in
// /var/www/<owner>/data; paths in the API are relative to it.

type ownerInfo struct {
	Name  string   `json:"name"`
	Sites []string `json:"sites"`
}

// visibleOwners lists the site owners a user may manage.
func (s *Server) visibleOwners(u *User) []ownerInfo {
	q := `SELECT su.name, COALESCE(GROUP_CONCAT(s.domain, ' '), '') FROM sysusers su LEFT JOIN sites s ON s.sysuser_id = su.id AND s.trashed = 0 WHERE su.trashed = 0 `
	args := []any{}
	if !u.IsAdmin() {
		q += `AND su.panel_user_id = ? `
		args = append(args, u.ID)
	}
	rows, err := s.db.Query(q+`GROUP BY su.id ORDER BY su.name`, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	list := []ownerInfo{}
	for rows.Next() {
		var o ownerInfo
		var sites string
		if rows.Scan(&o.Name, &sites) == nil {
			o.Sites = strings.Fields(sites)
			list = append(list, o)
		}
	}
	return list
}

func (s *Server) ownerFor(w http.ResponseWriter, r *http.Request) (string, bool) {
	name := r.PathValue("owner")
	for _, o := range s.visibleOwners(userFrom(r)) {
		if o.Name == name {
			return name, true
		}
	}
	apiError(w, 404, "not_found")
	return "", false
}

func fsAPIError(w http.ResponseWriter, err error) {
	msg := err.Error()
	switch {
	case msg == fsop.ErrExists.Error() || strings.Contains(msg, "file exists"):
		apiError(w, 409, "file_exists")
	case strings.Contains(msg, "no such file"):
		apiError(w, 404, "file_not_found")
	case strings.Contains(msg, "permission denied"), strings.Contains(msg, "operation not permitted"):
		apiError(w, 403, "file_denied")
	case strings.Contains(msg, "path escapes"):
		apiError(w, 400, "invalid_path")
	case msg == fsop.ErrOtherDisk.Error():
		apiError(w, 409, "file_other_disk")
	case msg == "binary file":
		apiError(w, 415, "file_binary")
	case msg == "file too large to edit":
		apiError(w, 413, "file_too_large")
	case strings.Contains(msg, "directory not empty"):
		apiError(w, 409, "dir_not_empty")
	default:
		apiError(w, 400, "file_error", msg)
	}
}

func (s *Server) handleFileOwners(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.visibleOwners(userFrom(r)))
}

// fsWrites: the paths a file manager action writes (under data/).
func fsWrites(op fsop.Op) []string {
	var out []string
	add := func(p string) {
		if c, err := fsop.Clean(p); err == nil && c != "." {
			out = append(out, c)
		}
	}
	switch op.Op {
	case "mkdir":
		add(op.Path)
	case "rename", "copy", "extract", "compress":
		add(op.To)
	case "chmod":
		for _, p := range op.Paths {
			add(p)
		}
	}
	return out
}

func (s *Server) fsCall(w http.ResponseWriter, r *http.Request, owner string, op fsop.Op) (json.RawMessage, bool) {
	var out json.RawMessage
	if err := s.agent.CallTimeout(r.Context(), 30*time.Minute, "fs", agent.FSParams{Owner: owner, Op: op}, &out); err != nil {
		fsAPIError(w, err)
		return nil, false
	}
	return out, true
}

func (s *Server) handleFileList(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.ownerFor(w, r)
	if !ok {
		return
	}
	p, err := fsop.Clean(r.URL.Query().Get("path"))
	if err != nil {
		apiError(w, 400, "invalid_path")
		return
	}
	out, ok := s.fsCall(w, r, owner, fsop.Op{Op: "list", Path: p})
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	fmt.Fprintf(w, `{"path":%q,"base":%q,"entries":%s}`, p, agent.WWWRoot+"/"+owner+"/data", out)
}

func (s *Server) handleFileRead(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.ownerFor(w, r)
	if !ok {
		return
	}
	out, ok := s.fsCall(w, r, owner, fsop.Op{Op: "read", Path: r.URL.Query().Get("path")})
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(out)
}

func (s *Server) handleFileWrite(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.ownerFor(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, fsop.MaxEdit+64<<10)
	var in struct {
		Path    string `json:"path"`
		Content string `json:"content"`
		Create  bool   `json:"create"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		apiError(w, 413, "file_too_large")
		return
	}
	u := userFrom(r)
	if c, err := fsop.Clean(in.Path); err == nil {
		q := s.panelWriting(owner, c, "files:"+u.Login)
		defer s.panelWrote(owner, q, true)
	}
	err := s.agent.CallTimeout(r.Context(), 5*time.Minute, "fs.write", agent.FSWriteParams{Owner: owner, Path: in.Path, Content: in.Content, Create: in.Create}, nil)
	if err != nil {
		fsAPIError(w, err)
		return
	}
	action := "file.save"
	if in.Create {
		action = "file.create"
	}
	s.audit(r, u, action, owner+":"+in.Path, true, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

var fileActions = map[string]string{"mkdir": "file.mkdir", "rename": "file.rename", "copy": "file.copy", "delete": "file.delete",
	"chmod": "file.chmod", "extract": "file.extract", "compress": "file.compress", "du": ""}

func (s *Server) handleFileOp(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.ownerFor(w, r)
	if !ok {
		return
	}
	var op fsop.Op
	if !readJSON(w, r, &op) {
		return
	}
	action, known := fileActions[op.Op]
	if !known {
		apiError(w, 400, "bad_request")
		return
	}
	// What is in the trash is changed on its page only: its records must
	// not be left without their files.
	for _, p := range append([]string{op.Path, op.To}, op.Paths...) {
		if c, err := fsop.Clean(p); err != nil || fsop.InTrash(c) {
			apiError(w, 400, "invalid_path")
			return
		}
	}
	if op.Op == "delete" && s.trashFiles(w, r, owner, op) {
		return
	}
	// What this writes is the user's own doing through the panel: not news
	// for the file watch.
	var quiet []*quietDir
	for _, p := range fsWrites(op) {
		quiet = append(quiet, s.panelWriting(owner, p, "files:"+userFrom(r).Login))
	}
	out, ok := s.fsCall(w, r, owner, op)
	for _, q := range quiet {
		s.panelWrote(owner, q, true)
	}
	if !ok {
		if action != "" {
			s.audit(r, userFrom(r), action, owner+":"+op.Path, false, "")
		}
		return
	}
	if action != "" {
		target := op.Path
		if len(op.Paths) > 0 {
			target = strings.Join(op.Paths, ", ")
		}
		if len(target) > 300 {
			target = target[:300] + "…"
		}
		details := ""
		if op.To != "" {
			details = "→ " + op.To
		}
		if op.Mode != "" {
			details = op.Mode
		}
		s.audit(r, userFrom(r), action, owner+":"+target, true, details)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(out)
}

// handleFileUpload streams the request body into a file: PUT ?path=&overwrite=1.
func (s *Server) handleFileUpload(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.ownerFor(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	p, err := fsop.Clean(q.Get("path"))
	if err != nil || p == "." {
		apiError(w, 400, "invalid_path")
		return
	}
	if s.overDisk(userFrom(r)) {
		apiError(w, 403, "plan_limit", "disk")
		return
	}
	if r.ContentLength < 0 {
		// Without the length a broken-off upload cannot be told from a whole one.
		apiError(w, 411, "bad_request")
		return
	}
	longTransfer(w)
	size := r.ContentLength
	op := fsop.Op{Path: p, Overwrite: q.Get("overwrite") == "1", Size: &size}
	quiet := s.panelWriting(owner, p, "files:"+userFrom(r).Login)
	defer s.panelWrote(owner, quiet, true)
	if err := s.agent.Upload(r.Context(), "fs.upload", agent.FSParams{Owner: owner, Op: op}, r.Body); err != nil {
		fsAPIError(w, err)
		return
	}
	s.audit(r, userFrom(r), "file.upload", owner+":"+p, true, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleFileDownload(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.ownerFor(w, r)
	if !ok {
		return
	}
	p, err := fsop.Clean(r.URL.Query().Get("path"))
	if err != nil {
		apiError(w, 400, "invalid_path")
		return
	}
	longTransfer(w)
	var e fsop.Entry
	rc, err := s.agent.Download(r.Context(), "fs.download", agent.FSParams{Owner: owner, Op: fsop.Op{Path: p}}, &e)
	if err != nil {
		fsAPIError(w, err)
		return
	}
	defer rc.Close()
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Length", strconv.FormatInt(e.Size, 10))
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(p)}))
	h.Set("Cache-Control", "no-store")
	_, _ = io.Copy(w, rc)
}

// longTransfer lifts the server's read/write deadlines for big files.
func longTransfer(w http.ResponseWriter) {
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(3 * time.Hour))
	_ = rc.SetWriteDeadline(time.Now().Add(3 * time.Hour))
}
