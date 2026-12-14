package panel

import (
	"net/http"
	"time"
)

// What the panel is doing at this moment, for the small window shown on every
// page: tasks that wait or run, and the ones that have just ended.

type NowItem struct {
	ID        int64  `json:"id"` // of the task; 0 for what is not a task
	Kind      string `json:"kind"`
	SiteID    *int64 `json:"site_id"`
	Target    string `json:"target"`
	Status    string `json:"status"`
	Error     string `json:"error"`
	CreatedAt int64  `json:"created_at"`
	StartedAt int64  `json:"started_at"`
}

const (
	nowDone   = 12 // seconds a finished task is still told about
	nowFailed = 60
	nowMost   = 30
	nowQuick  = 3 * time.Second // a background round shorter than this is not shown
)

func (s *Server) handleNow(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	where, args := "", []any{nowDone, nowFailed}
	if !u.IsAdmin() {
		// Their own, and what is done to their sites.
		where = ` AND (user_id = ? OR site_id IN (SELECT s.id FROM sites s JOIN sysusers o ON o.id = s.sysuser_id WHERE o.panel_user_id = ?))`
		args = append(args, u.ID, u.ID)
	}
	args = append(args, nowMost)
	rows, err := s.db.Query(`SELECT id, kind, site_id, target, status, error, created_at, COALESCE(started_at, 0) FROM tasks
		WHERE (status IN ('running', 'queued') OR (status = 'done' AND finished_at > unixepoch() - ?) OR (status = 'failed' AND finished_at > unixepoch() - ?))`+where+`
		ORDER BY CASE status WHEN 'running' THEN 0 WHEN 'queued' THEN 1 ELSE 2 END, id LIMIT ?`, args...)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	list := []NowItem{}
	for rows.Next() {
		var n NowItem
		if rows.Scan(&n.ID, &n.Kind, &n.SiteID, &n.Target, &n.Status, &n.Error, &n.CreatedAt, &n.StartedAt) == nil {
			list = append(list, n)
		}
	}
	rows.Close()
	if j := s.webpNow.Load(); j != nil && time.Since(j.since) > nowQuick && s.canSeeSite(u, j.site) {
		n := NowItem{Kind: "webp", SiteID: &j.site, Status: "running", CreatedAt: j.since.Unix(), StartedAt: j.since.Unix()}
		_ = s.db.QueryRow(`SELECT domain FROM sites WHERE id = ?`, j.site).Scan(&n.Target)
		list = append([]NowItem{n}, list...)
	}
	writeJSON(w, 200, map[string]any{"now": time.Now().Unix(), "items": list})
}
