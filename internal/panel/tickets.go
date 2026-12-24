package panel

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"sova/internal/buildinfo"
	"sova/internal/sysinfo"
	"sova/internal/update"
)

// The "Support" page: administrators write to SOVA's developer, attach files
// and read the answers here. A request is saved in the panel first and sent to
// the product site by ticketLoop, which also brings the answers back, so the
// server needs no public address and nothing is lost while the site is away.
//
// Nothing leaves the server until somebody writes a request, and what goes
// along about the server (supportDiag) is shown to them beforehand.

const (
	ticketFiles   = 5       // with one message
	ticketBytes   = 8 << 20 // all files of one message
	ticketBody    = 10000   // characters
	ticketRequest = 12 << 20
)

var (
	ticketKinds  = map[string]bool{"bug": true, "question": true, "idea": true, "other": true}
	ticketAreaRe = regexp.MustCompile(`^[a-z0-9_-]{0,40}$`)
)

type ticketFile struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Size int64  `json:"size"`
}

type ticketMessage struct {
	ID        int64        `json:"id"`
	Side      string       `json:"side"`
	Login     string       `json:"login"`
	Body      string       `json:"body"`
	State     string       `json:"state"`
	CreatedAt int64        `json:"created_at"`
	Files     []ticketFile `json:"files"`
}

type ticket struct {
	ID         int64  `json:"id"`
	Number     int64  `json:"number"`
	Login      string `json:"login"`
	Kind       string `json:"kind"`
	Area       string `json:"area"`
	AreaName   string `json:"area_name"`
	Subject    string `json:"subject"`
	Status     string `json:"status"`
	NotifyTG   bool   `json:"notify_tg"`
	NotifyMail bool   `json:"notify_mail"`
	Mine       bool   `json:"mine"`
	Unread     bool   `json:"unread"`
	Error      string `json:"error"`
	CreatedAt  int64  `json:"created_at"`
	UpdatedAt  int64  `json:"updated_at"`
	LastSide   string `json:"last_side"`
}

const ticketCols = `t.id, t.number, t.login, t.kind, t.area, t.area_name, t.subject, t.status, t.notify_tg, t.notify_mail, COALESCE(t.user_id, 0),
	t.unread, t.error, t.created_at, t.updated_at, COALESCE((SELECT side FROM support_messages WHERE ticket_id = t.id ORDER BY id DESC LIMIT 1), '')`

func scanTicket(row interface{ Scan(...any) error }, me int64) (ticket, error) {
	var t ticket
	var uid int64
	err := row.Scan(&t.ID, &t.Number, &t.Login, &t.Kind, &t.Area, &t.AreaName, &t.Subject, &t.Status, &t.NotifyTG, &t.NotifyMail, &uid,
		&t.Unread, &t.Error, &t.CreatedAt, &t.UpdatedAt, &t.LastSide)
	t.Mine = uid == me
	return t, err
}

func (s *Server) ticketsUnread() int {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM support_tickets WHERE unread = 1`).Scan(&n)
	return n
}

// ---- what goes along about the server ----

func (s *Server) supportDiag(r *http.Request, page, view string) map[string]any {
	ctx := r.Context()
	u := userFrom(r)
	info := sysinfo.Collect()
	server := map[string]any{"hostname": info.Hostname, "os": info.OS, "kernel": info.Kernel, "arch": info.Arch, "cpu": info.CPUModel,
		"cores": info.Cores, "uptime_seconds": info.Uptime, "ips": info.IPs}
	disks := []map[string]any{}
	for _, d := range info.Disks {
		disks = append(disks, map[string]any{"mount": d.Mount, "fs": d.FS, "total": d.Total, "used": d.Used, "free": d.Free})
	}
	server["disks"] = disks
	if m, ok := s.metrics.Latest(); ok {
		server["cpu_percent"] = int(m.CPU)
		server["load"] = []float64{m.Load1, m.Load5, m.Load15}
		server["memory"] = map[string]uint64{"total": m.MemTotal, "used": m.MemUsed, "swap_total": m.SwapTotal, "swap_used": m.SwapUsed}
	}
	modules := []map[string]string{}
	for name, m := range installedModules() {
		modules = append(modules, map[string]string{"name": name, "version": m.Version})
	}
	services := []map[string]string{}
	if list, err := s.services(ctx, false); err == nil {
		for _, sv := range list {
			services = append(services, map[string]string{"unit": sv.Unit, "active": sv.Active})
		}
	}
	issues := []string{}
	found, _ := s.systemIssues(ctx, info, true)
	for _, i := range found {
		issues = append(issues, issueText("en", i))
	}
	failed := []map[string]any{}
	if rows, err := s.db.QueryContext(ctx, `SELECT kind, target, error, COALESCE(finished_at, created_at) FROM tasks
		WHERE status = 'failed' AND created_at > unixepoch() - 7 * 86400 ORDER BY id DESC LIMIT 10`); err == nil {
		for rows.Next() {
			var kind, target, text string
			var at int64
			if rows.Scan(&kind, &target, &text, &at) == nil {
				failed = append(failed, map[string]any{"task": kind, "target": target, "error": clip(text, 400), "at": time.Unix(at, 0).UTC().Format(time.RFC3339)})
			}
		}
		rows.Close()
	}
	return map[string]any{
		"panel":        map[string]any{"number": s.panelID(), "version": buildinfo.Version, "name": s.branding().public().Name, "url": s.panelURL()},
		"server":       server,
		"modules":      modules,
		"services":     services,
		"issues":       issues,
		"failed_tasks": failed,
		"user":         map[string]any{"login": u.Login, "role": u.Role, "ip": clientIP(r)},
		"browser":      map[string]any{"agent": clip(r.UserAgent(), 400), "view": clip(view, 200), "page": clip(page, 200)},
	}
}

// ---- API ----

// ticketChannels says where this user can be told about an answer.
func (s *Server) ticketChannels(u *User) map[string]any {
	out := map[string]any{"telegram": "", "mail": ""}
	var name string
	if s.tg != nil && s.tg.ready() && s.db.QueryRow(`SELECT tg_name FROM telegram_links WHERE user_id = ?`, u.ID).Scan(&name) == nil {
		out["telegram"] = "Telegram"
		if name != "" {
			out["telegram"] = name
		}
	}
	if s.canMail() && u.Email != "" {
		out["mail"] = u.Email
	}
	return out
}

func (s *Server) handleTickets(w http.ResponseWriter, r *http.Request) {
	list := []ticket{}
	rows, err := s.db.QueryContext(r.Context(), `SELECT `+ticketCols+` FROM support_tickets t ORDER BY t.status = 'closed', t.updated_at DESC, t.id DESC LIMIT 200`)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	defer rows.Close()
	for rows.Next() {
		t, err := scanTicket(rows, userFrom(r).ID)
		if err != nil {
			apiError(w, 500, "internal")
			return
		}
		list = append(list, t)
	}
	s.wakeTickets()
	writeJSON(w, 200, map[string]any{"tickets": list})
}

// handleTicketForm is what the form of a new request needs: where answers can
// be sent and what would go along about the server.
func (s *Server) handleTicketForm(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	writeJSON(w, 200, map[string]any{"channels": s.ticketChannels(userFrom(r)), "diag": s.supportDiag(r, q.Get("page"), q.Get("view")),
		"files": ticketFiles, "bytes": ticketBytes})
}

type ticketUpload struct {
	Name string `json:"name"`
	Data []byte `json:"data"`
}

type ticketInput struct {
	Kind       string         `json:"kind"`
	Area       string         `json:"area"`
	AreaName   string         `json:"area_name"`
	Subject    string         `json:"subject"`
	Body       string         `json:"body"`
	Files      []ticketUpload `json:"files"`
	Diag       bool           `json:"diag"`
	Page       string         `json:"page"`
	View       string         `json:"view"`
	NotifyTG   bool           `json:"notify_tg"`
	NotifyMail bool           `json:"notify_mail"`
}

// readTicket reads a message with files and checks it; needText: a file alone
// is not enough.
func readTicket(w http.ResponseWriter, r *http.Request, needText bool) (ticketInput, bool) {
	var in ticketInput
	r.Body = http.MaxBytesReader(w, r.Body, ticketRequest)
	if err := decodeJSON(r.Body, &in); err != nil {
		var big *http.MaxBytesError
		if errors.As(err, &big) {
			apiError(w, http.StatusRequestEntityTooLarge, "ticket_files")
		} else {
			apiError(w, 400, "bad_request", err.Error())
		}
		return in, false
	}
	in.Body = strings.TrimSpace(strings.ReplaceAll(in.Body, "\r\n", "\n"))
	if in.Body == "" && (needText || len(in.Files) == 0) || utf8.RuneCountInString(in.Body) > ticketBody {
		apiError(w, 400, "ticket_text")
		return in, false
	}
	size := 0
	for i, f := range in.Files {
		size += len(f.Data)
		in.Files[i].Name = ticketFileName(f.Name)
		if len(f.Data) == 0 {
			size = ticketBytes + 1
		}
	}
	if len(in.Files) > ticketFiles || size > ticketBytes {
		apiError(w, 400, "ticket_files")
		return in, false
	}
	return in, true
}

func ticketFileName(s string) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || strings.ContainsRune(`/\"<>:|?*`, r) {
			return '_'
		}
		return r
	}, s))
	if r := []rune(s); len(r) > 100 {
		s = string(r[len(r)-100:])
	}
	if s == "" {
		return "file"
	}
	return s
}

func addTicketMessage(tx *sql.Tx, id int64, login string, in ticketInput) error {
	res, err := tx.Exec(`INSERT INTO support_messages (ticket_id, key, side, login, body, state) VALUES (?, ?, 'me', ?, ?, 'sending')`, id, randomCode(16), login, in.Body)
	if err != nil {
		return err
	}
	mid, _ := res.LastInsertId()
	for _, f := range in.Files {
		if _, err := tx.Exec(`INSERT INTO support_files (message_id, name, size, data) VALUES (?, ?, ?, ?)`, mid, f.Name, len(f.Data), f.Data); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) handleTicketCreate(w http.ResponseWriter, r *http.Request) {
	in, ok := readTicket(w, r, true)
	if !ok {
		return
	}
	in.Subject = strings.Join(strings.Fields(in.Subject), " ")
	if n := utf8.RuneCountInString(in.Subject); n < 3 || n > 120 {
		apiError(w, 400, "ticket_subject")
		return
	}
	if !ticketKinds[in.Kind] || !ticketAreaRe.MatchString(in.Area) {
		apiError(w, 400, "bad_request")
		return
	}
	diag := ""
	if in.Diag {
		b, _ := json.Marshal(s.supportDiag(r, in.Page, in.View))
		diag = string(b)
	}
	u := userFrom(r)
	var id int64
	err := s.inTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`INSERT INTO support_tickets (token, user_id, login, kind, area, area_name, subject, diag, notify_tg, notify_mail) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			randomCode(32), u.ID, u.Login, in.Kind, in.Area, clip(strings.Join(strings.Fields(in.AreaName), " "), 60), in.Subject, diag, in.NotifyTG, in.NotifyMail)
		if err != nil {
			return err
		}
		id, _ = res.LastInsertId()
		return addTicketMessage(tx, id, u.Login, in)
	})
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, u, "support.new", in.Subject, true, "")
	s.wakeTickets()
	writeJSON(w, 200, map[string]int64{"id": id})
}

func (s *Server) ticketFor(w http.ResponseWriter, r *http.Request) (ticket, bool) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	t, err := scanTicket(s.db.QueryRowContext(r.Context(), `SELECT `+ticketCols+` FROM support_tickets t WHERE t.id = ?`, id), userFrom(r).ID)
	if err != nil {
		apiError(w, 404, "not_found")
		return t, false
	}
	return t, true
}

func (s *Server) handleTicket(w http.ResponseWriter, r *http.Request) {
	t, ok := s.ticketFor(w, r)
	if !ok {
		return
	}
	if t.Unread && !userFrom(r).ViaToken {
		_, _ = s.db.Exec(`UPDATE support_tickets SET unread = 0 WHERE id = ?`, t.ID)
	}
	messages, err := s.ticketMessages(r.Context(), t.ID)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.wakeTickets()
	writeJSON(w, 200, map[string]any{"ticket": t, "messages": messages, "channels": s.ticketChannels(userFrom(r))})
}

func (s *Server) ticketMessages(ctx context.Context, id int64) ([]ticketMessage, error) {
	out := []ticketMessage{}
	at := map[int64]int{}
	rows, err := s.db.QueryContext(ctx, `SELECT id, side, login, body, state, created_at FROM support_messages WHERE ticket_id = ? ORDER BY id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		m := ticketMessage{Files: []ticketFile{}}
		if err := rows.Scan(&m.ID, &m.Side, &m.Login, &m.Body, &m.State, &m.CreatedAt); err != nil {
			return nil, err
		}
		at[m.ID] = len(out)
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	files, err := s.db.QueryContext(ctx, `SELECT f.id, f.message_id, f.name, f.size FROM support_files f JOIN support_messages m ON m.id = f.message_id WHERE m.ticket_id = ? ORDER BY f.id`, id)
	if err != nil {
		return nil, err
	}
	defer files.Close()
	for files.Next() {
		var f ticketFile
		var mid int64
		if err := files.Scan(&f.ID, &mid, &f.Name, &f.Size); err != nil {
			return nil, err
		}
		if i, ok := at[mid]; ok { // not one that came between the two queries
			out[i].Files = append(out[i].Files, f)
		}
	}
	return out, files.Err()
}

func (s *Server) handleTicketMessage(w http.ResponseWriter, r *http.Request) {
	t, ok := s.ticketFor(w, r)
	if !ok {
		return
	}
	in, ok := readTicket(w, r, false)
	if !ok {
		return
	}
	u := userFrom(r)
	err := s.inTx(func(tx *sql.Tx) error {
		if err := addTicketMessage(tx, t.ID, u.Login, in); err != nil {
			return err
		}
		// Writing opens a closed request again.
		_, err := tx.Exec(`UPDATE support_tickets SET status = CASE status WHEN 'closed' THEN 'active' ELSE status END, closing = 0, updated_at = unixepoch() WHERE id = ?`, t.ID)
		return err
	})
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.wakeTickets()
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleTicketClose(w http.ResponseWriter, r *http.Request) {
	t, ok := s.ticketFor(w, r)
	if !ok {
		return
	}
	if t.Status != "closed" {
		if _, err := s.db.Exec(`UPDATE support_tickets SET status = 'closed', closing = 1, updated_at = unixepoch() WHERE id = ?`, t.ID); err != nil {
			apiError(w, 500, "internal")
			return
		}
		s.audit(r, userFrom(r), "support.close", t.Subject, true, "")
		s.wakeTickets()
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// handleTicketNotify: how the author hears about answers to this request.
func (s *Server) handleTicketNotify(w http.ResponseWriter, r *http.Request) {
	t, ok := s.ticketFor(w, r)
	if !ok {
		return
	}
	var in struct {
		NotifyTG   bool `json:"notify_tg"`
		NotifyMail bool `json:"notify_mail"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if !t.Mine {
		apiError(w, 403, "forbidden")
		return
	}
	if _, err := s.db.Exec(`UPDATE support_tickets SET notify_tg = ?, notify_mail = ? WHERE id = ?`, in.NotifyTG, in.NotifyMail, t.ID); err != nil {
		apiError(w, 500, "internal")
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleTicketFile(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var name, token string
	var remote int64
	var data []byte
	if s.db.QueryRowContext(r.Context(), `SELECT f.name, f.remote_id, f.data, t.token FROM support_files f JOIN support_messages m ON m.id = f.message_id
		JOIN support_tickets t ON t.id = m.ticket_id WHERE f.id = ?`, id).Scan(&name, &remote, &data, &token) != nil {
		apiError(w, 404, "not_found")
		return
	}
	if data == nil {
		var err error
		if data, err = askSupport(r.Context(), map[string]any{"act": "file", "token": token, "file": remote}); err != nil {
			apiError(w, 502, "ticket_site")
			return
		}
		_, _ = s.db.Exec(`UPDATE support_files SET data = ? WHERE id = ?`, data, id)
	}
	// Only pictures are shown in the panel; anything else is only saved.
	kind := "attachment"
	mimeType := http.DetectContentType(data)
	switch mimeType {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		kind = "inline"
	default:
		mimeType = "application/octet-stream"
	}
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Content-Disposition", mime.FormatMediaType(kind, map[string]string{"filename": name}))
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data)
}

// ---- the product site ----

// supportRefused is an answer that sending again will not change.
type supportRefused struct{ code string }

func (e supportRefused) Error() string { return e.code }

func askSupport(ctx context.Context, body map[string]any) ([]byte, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", update.ModulesURL()+"/api/tickets", bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "sova-panel")
	req.Header.Set("Content-Type", "application/json")
	resp, err := update.ModuleHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, ticketRequest+1))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == 200 && len(out) <= ticketRequest {
		return out, nil
	}
	// Only the site's own word is final: a page of a proxy or of an older site
	// (404 without it) may be gone tomorrow.
	var r struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(out, &r)
	switch r.Error {
	case "bad_request", "unknown_ticket", "too_large", "not_found":
		return nil, supportRefused{r.Error}
	case "too_many":
		return nil, errors.New("too_many")
	}
	return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
}

func (s *Server) wakeTickets() {
	select {
	case s.wakeTicket <- struct{}{}:
	default:
	}
}

// ticketLoop sends what is written here and brings the answers: every minute
// while a request is fresh, rarer later, not at all without requests. An open
// page of support asks sooner.
func (s *Server) ticketLoop(ctx context.Context) {
	var asked time.Time
	t := time.NewTimer(20 * time.Second)
	defer t.Stop()
	for {
		soon := false
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.wakeTicket:
			soon = true
		}
		sent := s.sendTickets(ctx)
		if wait := s.ticketPause(time.Now()); sent || wait > 0 && (time.Since(asked) >= wait || soon && time.Since(asked) > 8*time.Second) {
			asked = time.Now()
			if err := s.takeAnswers(ctx); err != nil && ctx.Err() == nil {
				s.log.Warn("support answers", "err", err)
			}
		}
		t.Reset(time.Minute)
	}
}

// ticketsWatched are requests an answer may still come to.
const ticketsWatched = `number > 0 AND (status <> 'closed' OR updated_at > unixepoch() - 14 * 86400)`

func (s *Server) ticketPause(now time.Time) time.Duration {
	var last int64
	if s.db.QueryRow(`SELECT COALESCE(MAX(updated_at), 0) FROM support_tickets WHERE `+ticketsWatched).Scan(&last) != nil || last == 0 {
		return 0
	}
	switch age := now.Sub(time.Unix(last, 0)); {
	case age < 24*time.Hour:
		return time.Minute
	case age < 7*24*time.Hour:
		return 10 * time.Minute
	}
	return time.Hour
}

type outgoing struct {
	id, ticket              int64
	key, login, body, token string
	number                  int64
}

// sendTickets posts waiting messages and closings; true when something went.
func (s *Server) sendTickets(ctx context.Context) bool {
	sent := false
	stuck := map[int64]bool{} // messages of one request go in order
	var list []outgoing
	rows, err := s.db.QueryContext(ctx, `SELECT m.id, m.ticket_id, m.key, m.login, m.body, t.token FROM support_messages m
		JOIN support_tickets t ON t.id = m.ticket_id WHERE m.state = 'sending' ORDER BY m.id LIMIT 50`)
	if err != nil {
		return false
	}
	for rows.Next() {
		var o outgoing
		if rows.Scan(&o.id, &o.ticket, &o.key, &o.login, &o.body, &o.token) == nil {
			list = append(list, o)
		}
	}
	rows.Close()
	for _, o := range list {
		if stuck[o.ticket] || ctx.Err() != nil {
			continue
		}
		err := s.sendTicket(ctx, o)
		var no supportRefused
		switch {
		case err == nil:
			sent = true
		case errors.As(err, &no):
			_, _ = s.db.Exec(`UPDATE support_messages SET state = 'refused' WHERE id = ?`, o.id)
			_, _ = s.db.Exec(`UPDATE support_tickets SET error = ? WHERE id = ?`, no.code, o.ticket)
		default:
			stuck[o.ticket] = true
			code := "offline"
			if err.Error() == "too_many" {
				code = "too_many"
			}
			_, _ = s.db.Exec(`UPDATE support_tickets SET error = ? WHERE id = ?`, code, o.ticket)
			s.log.Warn("support request not sent", "err", err)
		}
	}
	type closing struct {
		id    int64
		token string
	}
	var closed []closing
	rows, err = s.db.QueryContext(ctx, `SELECT id, token FROM support_tickets WHERE closing = 1 AND number > 0`)
	if err != nil {
		return sent
	}
	for rows.Next() {
		var c closing
		if rows.Scan(&c.id, &c.token) == nil && !stuck[c.id] {
			closed = append(closed, c)
		}
	}
	rows.Close()
	for _, c := range closed {
		_, err := askSupport(ctx, map[string]any{"act": "close", "token": c.token})
		var no supportRefused
		if err == nil || errors.As(err, &no) {
			_, _ = s.db.Exec(`UPDATE support_tickets SET closing = 0 WHERE id = ?`, c.id)
		}
	}
	return sent
}

func (s *Server) sendTicket(ctx context.Context, o outgoing) error {
	var kind, area, areaName, subject, diag string
	var uid sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT number, kind, area, area_name, subject, diag, user_id FROM support_tickets WHERE id = ?`, o.ticket).
		Scan(&o.number, &kind, &area, &areaName, &subject, &diag, &uid); err != nil {
		return err
	}
	files := []ticketUpload{}
	rows, err := s.db.QueryContext(ctx, `SELECT name, data FROM support_files WHERE message_id = ? ORDER BY id`, o.id)
	if err != nil {
		return err
	}
	for rows.Next() {
		var f ticketUpload
		if err := rows.Scan(&f.Name, &f.Data); err != nil {
			rows.Close()
			return err
		}
		files = append(files, f)
	}
	rows.Close()
	body := map[string]any{"act": "message", "token": o.token, "key": o.key, "login": o.login, "body": o.body, "files": files}
	if o.number == 0 {
		var email, lang, first, last string
		_ = s.db.QueryRowContext(ctx, `SELECT email, lang, first_name, last_name FROM users WHERE id = ?`, uid).Scan(&email, &lang, &first, &last)
		body["act"], body["panel"], body["kind"], body["area"], body["area_name"], body["subject"] = "new", s.panelID(), kind, area, areaName, subject
		body["email"], body["lang"], body["name"] = email, lang, fullName(first, last)
		if diag != "" {
			body["diag"] = json.RawMessage(diag)
		}
	}
	raw, err := askSupport(ctx, body)
	if err != nil {
		return err
	}
	var out struct {
		Number int64 `json:"number"`
	}
	if json.Unmarshal(raw, &out) != nil || out.Number <= 0 {
		return errors.New("no number in the answer")
	}
	return s.inTx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`UPDATE support_messages SET state = 'sent' WHERE id = ?`, o.id); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE support_tickets SET number = ?, error = '' WHERE id = ?`, out.Number, o.ticket)
		return err
	})
}

type supportAnswer struct {
	ID    int64        `json:"id"`
	Body  string       `json:"body"`
	At    int64        `json:"at"`
	Files []ticketFile `json:"files"`
}

func (s *Server) takeAnswers(ctx context.Context) error {
	type ask struct {
		Token string `json:"token"`
		After int64  `json:"after"`
	}
	var ids []int64
	var asks []ask
	rows, err := s.db.QueryContext(ctx, `SELECT id, token, last_remote FROM support_tickets WHERE `+ticketsWatched+` ORDER BY updated_at DESC LIMIT 50`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id int64
		var a ask
		if rows.Scan(&id, &a.Token, &a.After) == nil {
			ids, asks = append(ids, id), append(asks, a)
		}
	}
	rows.Close()
	if len(ids) == 0 {
		return nil
	}
	raw, err := askSupport(ctx, map[string]any{"act": "sync", "tickets": asks})
	if err != nil {
		return err
	}
	var out struct {
		Tickets []*struct {
			Status   string          `json:"status"`
			Messages []supportAnswer `json:"messages"`
		} `json:"tickets"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return err
	}
	if len(out.Tickets) != len(ids) {
		return errors.New("the site answered about other requests")
	}
	for i, t := range out.Tickets {
		if t == nil {
			continue // the site does not know it (any more)
		}
		if err := s.takeAnswer(ids[i], t.Status, t.Messages); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) takeAnswer(id int64, status string, answers []supportAnswer) error {
	var fresh []supportAnswer
	closed := false
	err := s.inTx(func(tx *sql.Tx) error {
		var was string
		var busy bool // something of ours is on its way: the site's state is old
		var last int64
		if err := tx.QueryRow(`SELECT status, last_remote, closing = 1 OR EXISTS (SELECT 1 FROM support_messages WHERE ticket_id = t.id AND state = 'sending') FROM support_tickets t WHERE id = ?`, id).
			Scan(&was, &last, &busy); err != nil {
			return err
		}
		for _, a := range answers {
			if a.ID <= last {
				continue
			}
			last = a.ID
			res, err := tx.Exec(`INSERT INTO support_messages (ticket_id, key, side, body, created_at) VALUES (?, ?, 'support', ?, ?)`, id, fmt.Sprintf("%d:%d", id, a.ID), a.Body, a.At)
			if err != nil {
				return err
			}
			mid, _ := res.LastInsertId()
			for _, f := range a.Files {
				if _, err := tx.Exec(`INSERT INTO support_files (message_id, remote_id, name, size) VALUES (?, ?, ?, ?)`, mid, f.ID, ticketFileName(f.Name), f.Size); err != nil {
					return err
				}
			}
			fresh = append(fresh, a)
		}
		if busy || status != "new" && status != "active" && status != "closed" {
			status = was
		}
		closed = status == "closed" && was != "closed"
		if len(fresh) == 0 && status == was {
			return nil
		}
		_, err := tx.Exec(`UPDATE support_tickets SET status = ?, last_remote = ?, unread = 1, updated_at = unixepoch() WHERE id = ?`, status, last, id)
		return err
	})
	if err != nil {
		return err
	}
	if len(fresh) > 0 || closed {
		go s.tellAnswer(id, fresh, closed)
	}
	return nil
}

// tellAnswer writes to the author of a request, where they asked for it.
func (s *Server) tellAnswer(id int64, answers []supportAnswer, closed bool) {
	var number, uid int64
	var subject, lang, email, first, last string
	var byTG, byMail bool
	if s.db.QueryRow(`SELECT t.number, t.subject, t.notify_tg, t.notify_mail, u.id, u.lang, u.email, u.first_name, u.last_name FROM support_tickets t
		JOIN users u ON u.id = t.user_id WHERE t.id = ? AND u.status = 'active' AND u.role = 'admin'`, id).
		Scan(&number, &subject, &byTG, &byMail, &uid, &lang, &email, &first, &last) != nil {
		return
	}
	title := tr(lang, "support.answer", number)
	var parts []string
	for _, a := range answers {
		if a.Body != "" {
			parts = append(parts, a.Body)
		}
		if len(a.Files) > 0 {
			parts = append(parts, "📎 "+tr(lang, "support.file"))
		}
	}
	if len(answers) == 0 {
		title = tr(lang, "support.closed", number)
	}
	if closed {
		parts = append(parts, tr(lang, "support.closed_hint"))
	}
	text := strings.Join(parts, "\n\n")
	link := ""
	if u := s.panelURL(); u != "" {
		link = strings.TrimRight(u, "/") + fmt.Sprintf("/support/%d", id)
	}
	if byTG && s.tg != nil && s.tg.ready() {
		var chat int64
		if s.db.QueryRow(`SELECT chat_id FROM telegram_links WHERE user_id = ?`, uid).Scan(&chat) == nil {
			var kb *tgKeyboard
			if link != "" {
				kb = &tgKeyboard{Rows: [][]tgButton{{{Text: tr(lang, "support.open"), URL: link}}}}
			}
			s.tg.notice(chat, "🛟 <b>"+esc(title)+"</b>\n<i>"+esc(subject)+"</i>\n\n"+esc(clip(text, 3000)), kb, false)
		}
	}
	if byMail && email != "" && s.canMail() {
		name := s.branding().public().Name
		who := fullName(first, last)
		l := letter{Lang: lang, Subject: "[" + name + "] " + title, Title: subject, Hello: greeting(lang, who), Body: title + "\n\n" + text, Foot: tr(lang, "support.footer", name)}
		if link != "" {
			l.Button, l.URL = tr(lang, "support.open"), link
		}
		if err := s.sendLetter(s.mailFrom(), mailTo(who, email), l); err != nil {
			s.log.Warn("support answer mail", "user", uid, "err", err)
		}
	}
}
