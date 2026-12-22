package panel

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"sova/internal/agent"
	"sova/internal/fsop"
)

// Importing an SQL dump into a database: from the user's computer, in pieces
// that survive a broken connection and a proxy's size limit, or from a file
// already on the server. The agent does the work (internal/agent/dbimport.go);
// the queue has a lane for it, as a large dump takes hours.

// An upload's token says whose it is: <database>-<user>-<random>.
func importToken(db, user int64) string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%d-%d-%s", db, user, hex.EncodeToString(b))
}

type dbImportTask struct {
	Gen string `json:"gen"`
	DB  int64  `json:"db"`
	agent.DBImportParams
	File string `json:"file"`
}

// DBImport is the last import into a database, for its page.
type DBImport struct {
	Status string `json:"status"` // queued | running | done | failed
	File   string `json:"file"`
	Token  string `json:"token"` // of an upload that can be tried again
	Error  string `json:"error"`
	Code   string `json:"code"` // what went wrong, when the panel can explain it
	At     int64  `json:"at"`
	agent.DBImportState
}

func (s *Server) lastImport(d *Database) (task dbImportTask, x *DBImport) {
	x = &DBImport{}
	var params string
	err := s.db.QueryRow(`SELECT params, status, error, COALESCE(finished_at, started_at, created_at) FROM tasks
		WHERE kind = 'dbimport.run' AND json_extract(params, '$.db') = ? AND json_extract(params, '$.gen') = ? ORDER BY id DESC LIMIT 1`, d.ID, d.Gen).Scan(&params, &x.Status, &x.Error, &x.At)
	if err != nil || json.Unmarshal([]byte(params), &task) != nil {
		return task, nil
	}
	x.File = task.File
	return task, x
}

// importingDBs: the databases an import is queued or running for.
func (s *Server) importingDBs() map[int64]bool {
	m := map[int64]bool{}
	rows, err := s.db.Query(`SELECT json_extract(params, '$.db') FROM tasks WHERE kind = 'dbimport.run' AND status IN ('queued', 'running')`)
	if err != nil {
		return m
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			m[id] = true
		}
	}
	return m
}

// Hold the reservation until the export finishes or the import is visible in the queue.
func (s *Server) reserveTransfer(w http.ResponseWriter, id int64, conflict string) bool {
	if code, busy := s.transfers.LoadOrStore(id, conflict); busy {
		apiError(w, 409, code.(string))
		return false
	}
	var active bool
	if err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM tasks WHERE kind='dbimport.run' AND status IN ('queued','running') AND json_extract(params,'$.db')=?)`, id).Scan(&active); err != nil || active {
		s.transfers.Delete(id)
		if err != nil {
			apiError(w, 500, "internal")
		} else {
			apiError(w, 409, "db_importing")
		}
		return false
	}
	return true
}

// importFor loads the database and refuses while an import into it goes on.
func (s *Server) importFor(w http.ResponseWriter, r *http.Request) (*Database, *User, bool) {
	d, payer, ok := s.dbShared(w, r)
	if !ok {
		return nil, nil, false
	}
	if s.importingDBs()[d.ID] {
		apiError(w, 409, "db_importing")
		return nil, nil, false
	}
	if len(d.Users) == 0 {
		apiError(w, 409, "db_no_user")
		return nil, nil, false
	}
	return d, payer, true
}

// uploadToken reads the token of the path, which must be this user's for
// this database.
func uploadToken(w http.ResponseWriter, r *http.Request, d *Database, token string) bool {
	if agent.ValidImportToken(token) && strings.HasPrefix(token, fmt.Sprintf("%d-%d-", d.ID, userFrom(r).ID)) {
		return true
	}
	apiError(w, 404, "not_found")
	return false
}

func importAgentError(w http.ResponseWriter, err error) {
	if code := agent.ImportErrorCode(err.Error()); code != "" {
		apiError(w, 409, "dbimport_"+code)
		return
	}
	apiError(w, 500, "agent_error", err.Error())
}

// planRoom is what the user's plan leaves of its disk space, 0: no limit.
func (s *Server) planRoom(u *User) (int64, error) {
	if u.IsAdmin() {
		return 0, nil
	}
	p, err := s.userPlanErr(u.ID)
	if err != nil || p == nil || p.DiskMB == 0 {
		return 0, err
	}
	use, err := s.usageErr(u.ID)
	return max(int64(p.DiskMB)<<20-use.DiskBytes, 1), err
}

// handleDBImportUpload begins an upload: {"size": bytes} → {"token", "chunk"}.
func (s *Server) handleDBImportUpload(w http.ResponseWriter, r *http.Request) {
	d, payer, ok := s.importFor(w, r)
	if !ok {
		return
	}
	var in struct {
		Size int64 `json:"size"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Size <= 0 {
		apiError(w, 400, "bad_request")
		return
	}
	u := userFrom(r)
	room, err := s.planRoom(payer)
	if err != nil || s.overDisk(payer) || room > 0 && in.Size > room {
		apiError(w, 403, "plan_limit", "disk")
		return
	}
	token := importToken(d.ID, u.ID)
	if err := s.agent.Call(r.Context(), "db.import_begin", agent.DBImportChunkParams{Token: token, Size: in.Size}, nil); err != nil {
		importAgentError(w, err)
		return
	}
	writeJSON(w, 201, map[string]any{"token": token, "chunk": importChunk})
}

// importChunk is small enough for the proxies a panel may be behind.
const importChunk = 8 << 20

// handleDBImportChunk takes the next piece: PUT ?offset=&size= with its bytes.
// The answer says how much of the file is here, also after a failure.
func (s *Server) handleDBImportChunk(w http.ResponseWriter, r *http.Request) {
	d, _, ok := s.dbShared(w, r)
	if !ok {
		return
	}
	token := r.PathValue("token")
	if !uploadToken(w, r, d, token) {
		return
	}
	q := r.URL.Query()
	offset, err1 := strconv.ParseInt(q.Get("offset"), 10, 64)
	size, err2 := strconv.ParseInt(q.Get("size"), 10, 64)
	if err1 != nil || err2 != nil || r.ContentLength <= 0 || r.ContentLength > agent.ImportChunkMax {
		apiError(w, 400, "bad_request")
		return
	}
	// A slow line may need minutes; a dead one must not hold the file.
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(10 * time.Minute))
	_ = rc.SetWriteDeadline(time.Now().Add(11 * time.Minute))
	p := agent.DBImportChunkParams{Token: token, Size: size, Offset: offset, Length: r.ContentLength}
	if err := s.agent.Upload(r.Context(), "db.import_chunk", p, r.Body); err != nil {
		importAgentError(w, err)
		return
	}
	writeJSON(w, 200, map[string]int64{"received": offset + r.ContentLength})
}

func (s *Server) handleDBImportReceived(w http.ResponseWriter, r *http.Request) {
	d, _, ok := s.dbShared(w, r)
	if !ok || !uploadToken(w, r, d, r.PathValue("token")) {
		return
	}
	var st agent.DBImportState
	if err := s.agent.Call(r.Context(), "db.import_status", agent.DBImportStatusParams{Token: r.PathValue("token")}, &st); err != nil {
		apiError(w, 500, "agent_error", err.Error())
		return
	}
	writeJSON(w, 200, map[string]int64{"received": st.Received})
}

// handleDBImportStart queues the import of an upload or of a file on the server.
func (s *Server) handleDBImportStart(w http.ResponseWriter, r *http.Request) {
	d, payer, ok := s.importFor(w, r)
	if !ok {
		return
	}
	var in struct {
		Token string `json:"token"`
		Size  int64  `json:"size"`
		Name  string `json:"name"`
		Owner string `json:"owner"`
		Path  string `json:"path"`
		Empty bool   `json:"empty"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	u := userFrom(r)
	run := make([]byte, 6)
	_, _ = rand.Read(run)
	t := dbImportTask{DB: d.ID, Gen: d.Gen, DBImportParams: agent.DBImportParams{Engine: d.Engine, Name: d.Name, Empty: in.Empty, Run: hex.EncodeToString(run)}}
	for _, x := range d.Users {
		t.Users = append(t.Users, x.Name)
	}
	if in.Owner != "" {
		if !u.tokenMay("files") {
			apiError(w, 403, "token_forbidden", "files")
			return
		}
		r.SetPathValue("owner", in.Owner)
		f, ok := s.filesFor(w, r)
		if !ok {
			return
		}
		p, err := fsop.Clean(in.Path)
		within, rel, inside := f.at(p)
		if inside && f.roots != nil {
			// Not through a link to somewhere else.
			if _, ok := s.fsCall(w, r, f.owner, within, fsop.Op{Op: "stat", Path: rel}); !ok {
				return
			}
		}
		if err != nil || !inside || p == "." || fsop.InTrash(p) {
			apiError(w, 400, "invalid_path")
			return
		}
		t.Owner, t.Path, t.File, t.Token = in.Owner, p, in.Owner+":"+p, importToken(d.ID, u.ID)
	} else {
		if !uploadToken(w, r, d, in.Token) {
			return
		}
		if in.Size <= 0 {
			apiError(w, 400, "bad_request")
			return
		}
		name := []rune(strings.ToValidUTF8(in.Name, ""))
		t.Token, t.Size, t.File = in.Token, in.Size, string(name[:min(len(name), 200)])
	}
	var err error
	t.MaxBytes, err = s.planRoom(payer)
	// Clearing makes room: what is in the database now goes.
	var size int64
	if t.Empty && err == nil && t.MaxBytes > 0 {
		err = s.db.QueryRow(`SELECT disk_bytes FROM databases WHERE id = ?`, d.ID).Scan(&size)
		t.MaxBytes += size
	}
	if err != nil || size == 0 && s.overDisk(payer) {
		apiError(w, 403, "plan_limit", "disk")
		return
	}
	if !s.reserveTransfer(w, d.ID, "db_importing") {
		return
	}
	defer s.transfers.Delete(d.ID)
	id, err := s.enqueue("dbimport.run", d.SiteID, u, d.Engine+":"+d.Name, t)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	details := t.File
	if t.Empty {
		details += " (cleared first)"
	}
	s.audit(r, u, "db.import", d.Engine+":"+d.Name, true, details)
	writeJSON(w, 202, map[string]int64{"task_id": id})
}

func (s *Server) taskDBImport(ctx context.Context, params string, logf func(string, ...any)) error {
	var t dbImportTask
	if err := json.Unmarshal([]byte(params), &t); err != nil {
		return err
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM databases WHERE id = ? AND name = ? AND engine = ? AND gen = ? AND trashed = 0`, t.DB, t.Name, t.Engine, t.Gen).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return errors.New("the database does not exist")
	}
	logf("importing %s into %s", t.File, t.Name)
	// The agent may restart meanwhile (an update does it): asked again with
	// the same run it undoes what was cut off and starts over.
	var gone time.Time
	for {
		err := s.agent.CallTimeout(ctx, 48*time.Hour, "db.import", t.DBImportParams, nil)
		if err == nil {
			logf("imported")
			s.measureDBs(ctx)
			return nil
		}
		if ctx.Err() != nil || !errors.Is(err, agent.ErrUnavailable) && err.Error() != agent.ErrStopping.Error() {
			return err
		}
		if gone.IsZero() {
			gone = time.Now()
		} else if time.Since(gone) > 10*time.Minute {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
}

// handleDBImportState tells how the last import goes or went.
func (s *Server) handleDBImportState(w http.ResponseWriter, r *http.Request) {
	d, _, ok := s.dbShared(w, r)
	if !ok {
		return
	}
	t, x := s.lastImport(d)
	if x == nil {
		writeJSON(w, 200, map[string]any{"import": nil})
		return
	}
	var st agent.DBImportState
	if x.Status != "done" {
		_ = s.agent.Call(r.Context(), "db.import_status", agent.DBImportStatusParams{Token: t.Token}, &st)
	}
	x.DBImportState = st
	if x.Status == "failed" {
		x.Code = agent.ImportErrorCode(x.Error)
		// A whole upload that is still here need not be sent again.
		if t.Owner == "" && t.Size > 0 && st.Received == t.Size && strings.HasPrefix(t.Token, fmt.Sprintf("%d-%d-", d.ID, userFrom(r).ID)) {
			x.Token = t.Token
		}
	}
	writeJSON(w, 200, map[string]any{"import": x})
}

// handleDBImportCancel stops an import; the database goes back as it was.
func (s *Server) handleDBImportCancel(w http.ResponseWriter, r *http.Request) {
	d, _, ok := s.dbShared(w, r)
	if !ok {
		return
	}
	t, x := s.lastImport(d)
	if x == nil || x.Status != "queued" && x.Status != "running" {
		apiError(w, 404, "not_found")
		return
	}
	// One that waits has nothing to undo.
	res, err := s.db.Exec(`UPDATE tasks SET status = 'failed', error = 'the import was cancelled', finished_at = unixepoch()
		WHERE kind = 'dbimport.run' AND status = 'queued' AND json_extract(params, '$.db') = ? AND json_extract(params, '$.gen') = ?`, d.ID, d.Gen)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		if err := s.agent.Call(r.Context(), "db.import_cancel", agent.DBImportStatusParams{Token: t.Token}, nil); err != nil {
			apiError(w, 500, "agent_error", err.Error())
			return
		}
	}
	s.audit(r, userFrom(r), "db.import_cancel", d.Engine+":"+d.Name, true, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}
