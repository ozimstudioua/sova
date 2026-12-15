package panel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"sova/internal/agent"
)

// Checks for viruses with ClamAV (an add-on): by hand or at night, one owner
// at a time. Nothing is deleted without a person; a false alarm is marked
// and not told about again.

type VirusSettings struct {
	Schedule string `json:"schedule"` // "", daily, weekly
}

type virusTask struct {
	Owner string `json:"owner"`
	Night bool   `json:"night,omitempty"`
}

func (s *Server) virusStatus(ctx context.Context) agent.VirusStatus {
	var st agent.VirusStatus
	_ = s.agent.Call(ctx, "virus.status", nil, &st)
	return st
}

type virusOwner struct {
	Name     string   `json:"name"`
	Sites    []string `json:"sites"`
	State    string   `json:"state"` // "", queued, running
	Progress int64    `json:"progress"`
	Files    int64    `json:"files"`
	Error    string   `json:"error"`
	At       int64    `json:"finished_at"`
}

type virusHit struct {
	ID        int64  `json:"id"`
	Owner     string `json:"owner"`
	Path      string `json:"path"`
	Signature string `json:"signature"`
	Ignored   bool   `json:"ignored"`
	FoundAt   int64  `json:"found_at"`
}

// virusTasks: owners whose check waits or goes on.
func (s *Server) virusTasks() (map[string]string, error) {
	rows, err := s.db.Query(`SELECT target, status FROM tasks WHERE kind = 'virus.scan' AND status IN ('queued', 'running')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := map[string]string{}
	for rows.Next() {
		var o, st string
		if err := rows.Scan(&o, &st); err != nil {
			return nil, err
		}
		if m[o] != "running" {
			m[o] = st
		}
	}
	return m, rows.Err()
}

func (s *Server) handleVirus(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	st := s.virusStatus(r.Context())
	tasks, err := s.virusTasks()
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	owners, hits, mine := []*virusOwner{}, []virusHit{}, map[string]bool{}
	for _, o := range s.visibleOwners(u) {
		x := &virusOwner{Name: o.Name, Sites: o.Sites, State: tasks[o.Name], Progress: st.Running[o.Name]}
		_ = s.db.QueryRow(`SELECT v.files, v.error, v.finished_at FROM virus_scans v JOIN sysusers o ON o.id = v.sysuser_id WHERE o.name = ?`, o.Name).Scan(&x.Files, &x.Error, &x.At)
		owners, mine[o.Name] = append(owners, x), true
	}
	rows, err := s.db.Query(`SELECT h.id, o.name, h.path, h.signature, h.ignored, h.found_at FROM virus_hits h JOIN sysusers o ON o.id = h.sysuser_id ORDER BY o.name, h.path`)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	defer rows.Close()
	for rows.Next() {
		var h virusHit
		if rows.Scan(&h.ID, &h.Owner, &h.Path, &h.Signature, &h.Ignored, &h.FoundAt) == nil && mine[h.Owner] {
			hits = append(hits, h)
		}
	}
	var set VirusSettings
	s.getSetting("virus", &set)
	writeJSON(w, 200, map[string]any{"installed": st.Installed, "base_at": st.BaseAt, "owners": owners, "hits": hits, "schedule": set.Schedule})
}

// virusOwners: the one named, or all the user may manage.
func (s *Server) virusOwners(w http.ResponseWriter, r *http.Request) ([]string, bool) {
	var in struct {
		Owner string `json:"owner"`
	}
	if !readJSON(w, r, &in) {
		return nil, false
	}
	var list []string
	for _, o := range s.visibleOwners(userFrom(r)) {
		if in.Owner == "" || o.Name == in.Owner {
			list = append(list, o.Name)
		}
	}
	if len(list) == 0 {
		apiError(w, 404, "not_found")
		return nil, false
	}
	return list, true
}

func (s *Server) handleVirusScan(w http.ResponseWriter, r *http.Request) {
	owners, ok := s.virusOwners(w, r)
	if !ok {
		return
	}
	st := s.virusStatus(r.Context())
	if !st.Installed {
		apiError(w, 409, "virus_no_clamav")
		return
	}
	if st.BaseAt == 0 {
		apiError(w, 409, "virus_no_base")
		return
	}
	u := userFrom(r)
	n, err := s.queueVirus(u, owners, false)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, u, "virus.scan", strings.Join(owners, ", "), true, "")
	writeJSON(w, 202, map[string]int{"queued": n})
}

func (s *Server) queueVirus(u *User, owners []string, night bool) (int, error) {
	s.virusMu.Lock()
	defer s.virusMu.Unlock()
	busy, err := s.virusTasks()
	if err != nil {
		return 0, err
	}
	n := 0
	for _, o := range owners {
		if busy[o] != "" {
			continue
		}
		if _, err := s.enqueue("virus.scan", nil, u, o, virusTask{Owner: o, Night: night}); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

func (s *Server) handleVirusCancel(w http.ResponseWriter, r *http.Request) {
	owners, ok := s.virusOwners(w, r)
	if !ok {
		return
	}
	for _, o := range owners {
		_, _ = s.db.Exec(`UPDATE tasks SET status = 'failed', error = ?, finished_at = unixepoch() WHERE kind = 'virus.scan' AND status = 'queued' AND target = ?`, agent.ErrVirusStopped.Error(), o)
		if err := s.agent.Call(r.Context(), "virus.cancel", agent.VirusParams{Owner: o}, nil); err != nil {
			apiError(w, 502, "agent_error", err.Error())
			return
		}
	}
	s.audit(r, userFrom(r), "virus.cancel", strings.Join(owners, ", "), true, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// handleVirusHit: a false alarm, not one after all, or a file already gone.
func (s *Server) handleVirusHit(w http.ResponseWriter, r *http.Request) {
	var in struct {
		State string `json:"state"` // ignored, open, gone
	}
	if !readJSON(w, r, &in) {
		return
	}
	var owner, path string
	err := s.db.QueryRow(`SELECT o.name, h.path FROM virus_hits h JOIN sysusers o ON o.id = h.sysuser_id WHERE h.id = ?`, r.PathValue("id")).Scan(&owner, &path)
	mine := false
	for _, o := range s.visibleOwners(userFrom(r)) {
		mine = mine || o.Name == owner
	}
	if err != nil || !mine {
		apiError(w, 404, "not_found")
		return
	}
	switch in.State {
	case "ignored", "open":
		_, err = s.db.Exec(`UPDATE virus_hits SET ignored = ? WHERE id = ?`, in.State == "ignored", r.PathValue("id"))
	case "gone":
		_, err = s.db.Exec(`DELETE FROM virus_hits WHERE id = ?`, r.PathValue("id"))
	default:
		apiError(w, 400, "bad_request")
		return
	}
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, userFrom(r), "virus."+in.State, owner+":"+path, true, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleVirusSettings(w http.ResponseWriter, r *http.Request) {
	var in VirusSettings
	if !readJSON(w, r, &in) {
		return
	}
	if in.Schedule != "" && in.Schedule != "daily" && in.Schedule != "weekly" {
		apiError(w, 400, "bad_request")
		return
	}
	if s.setSetting("virus", in) != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, userFrom(r), "virus.settings", in.Schedule, true, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) taskVirusScan(ctx context.Context, params string, logf func(string, ...any)) error {
	var p virusTask
	if err := json.Unmarshal([]byte(params), &p); err != nil {
		return err
	}
	var id int64
	var user sql.NullInt64
	if err := s.db.QueryRow(`SELECT id, panel_user_id FROM sysusers WHERE name = ? AND trashed = 0`, p.Owner).Scan(&id, &user); errors.Is(err, sql.ErrNoRows) {
		logf("the owner no longer exists")
		return nil
	} else if err != nil {
		return err
	}
	var res agent.VirusResult
	if err := s.agent.CallTimeout(ctx, 13*time.Hour, "virus.scan", agent.VirusParams{Owner: p.Owner}, &res); err != nil {
		if ctx.Err() == nil {
			// What was known before stays.
			_, _ = s.db.Exec(`INSERT INTO virus_scans (sysuser_id, error, finished_at) VALUES (?, ?, unixepoch())
				ON CONFLICT(sysuser_id) DO UPDATE SET error = excluded.error, finished_at = excluded.finished_at`, id, err.Error())
		}
		return err
	}
	fresh, err := s.saveVirus(id, res)
	if err != nil {
		return err
	}
	logf("%d files checked, %d found, %d of them new", res.Files, len(res.Hits), len(fresh))
	if len(fresh) > 0 {
		n := notice{Cat: "files", Admins: true, Text: func(l string) string {
			var b strings.Builder
			fmt.Fprintf(&b, "🦠 <b>%s</b>\n\n", esc(tr(l, "virus.found", p.Owner, len(fresh))))
			for i, h := range fresh {
				if i == 10 {
					fmt.Fprintf(&b, "… %s\n", esc(tr(l, "watch.more", len(fresh)-10)))
					break
				}
				fmt.Fprintf(&b, "<code>%s</code>\n    <i>%s</i>\n", esc(clip(h.Path, 120)), esc(clip(h.Signature, 80)))
			}
			return b.String() + "\n" + esc(tr(l, "virus.where"))
		}}
		if user.Valid {
			n.Users = []int64{user.Int64}
		}
		s.notify(n)
	}
	return nil
}

// saveVirus replaces an owner's findings and returns the new ones. A false
// alarm stays one as long as the same file gives the same name.
func (s *Server) saveVirus(id int64, res agent.VirusResult) (fresh []agent.VirusHit, err error) {
	err = s.inTx(func(tx *sql.Tx) error {
		was := map[string]string{}
		rows, err := tx.Query(`SELECT path, signature FROM virus_hits WHERE sysuser_id = ?`, id)
		if err != nil {
			return err
		}
		for rows.Next() {
			var p, sig string
			if err := rows.Scan(&p, &sig); err != nil {
				rows.Close()
				return err
			}
			was[p] = sig
		}
		rows.Close()
		for _, h := range res.Hits {
			old, known := was[h.Path]
			delete(was, h.Path)
			if known && old == h.Signature {
				continue
			}
			fresh = append(fresh, h)
			if _, err := tx.Exec(`INSERT INTO virus_hits (sysuser_id, path, signature) VALUES (?,?,?)
				ON CONFLICT(sysuser_id, path) DO UPDATE SET signature = excluded.signature, ignored = 0, found_at = unixepoch()`, id, h.Path, h.Signature); err != nil {
				return err
			}
		}
		for p := range was {
			if _, err := tx.Exec(`DELETE FROM virus_hits WHERE sysuser_id = ? AND path = ?`, id, p); err != nil {
				return err
			}
		}
		_, err = tx.Exec(`INSERT INTO virus_scans (sysuser_id, files, error, finished_at) VALUES (?, ?, '', unixepoch())
			ON CONFLICT(sysuser_id) DO UPDATE SET files = excluded.files, error = '', finished_at = excluded.finished_at`, id, res.Files)
		return err
	})
	return fresh, err
}

// virusLoop begins the nightly checks between three and five o'clock.
func (s *Server) virusLoop(ctx context.Context) {
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		s.nightVirus(ctx, time.Now())
	}
}

func (s *Server) nightVirus(ctx context.Context, now time.Time) {
	var set VirusSettings
	s.getSetting("virus", &set)
	if set.Schedule == "" || now.Hour() < 3 || now.Hour() >= 5 {
		return
	}
	var last int64
	s.getSetting("virus_night", &last)
	every := 20 * time.Hour
	if set.Schedule == "weekly" {
		every += 6 * 24 * time.Hour
	}
	if now.Sub(time.Unix(last, 0)) < every {
		return
	}
	if st := s.virusStatus(ctx); !st.Installed || st.BaseAt == 0 {
		return
	}
	owners, err := s.column(`SELECT name FROM sysusers WHERE trashed = 0 ORDER BY name`)
	if err != nil || s.setSetting("virus_night", now.Unix()) != nil {
		return
	}
	_, _ = s.queueVirus(nil, owners, true)
}
