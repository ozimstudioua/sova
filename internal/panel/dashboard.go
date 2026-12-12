package panel

import (
	"encoding/json"
	"net/http"
	"regexp"
)

// The front page is made of widgets each user picks and orders. The panel
// keeps the list (so it follows the user to another device); what a widget
// shows comes from the usual API, with the user's usual rights.

var widgetIDRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,30}$`)

type dashWidget struct {
	ID   string `json:"id"`
	Wide bool   `json:"wide,omitempty"`
}

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	var raw string
	_ = s.db.QueryRow(`SELECT dashboard FROM users WHERE id = ?`, u.ID).Scan(&raw)
	var list []dashWidget
	if raw != "" && json.Unmarshal([]byte(raw), &list) == nil {
		writeJSON(w, 200, map[string]any{"widgets": list})
		return
	}
	writeJSON(w, 200, map[string]any{"widgets": nil}) // the page's defaults
}

func (s *Server) handleDashboardSave(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Widgets []dashWidget `json:"widgets"`
		Reset   bool         `json:"reset"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	u := userFrom(r)
	if in.Reset {
		_, _ = s.db.Exec(`UPDATE users SET dashboard = '' WHERE id = ?`, u.ID)
		writeJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	if len(in.Widgets) > 40 {
		apiError(w, 400, "bad_request")
		return
	}
	seen := map[string]bool{}
	for _, x := range in.Widgets {
		if !widgetIDRe.MatchString(x.ID) || seen[x.ID] {
			apiError(w, 400, "bad_request")
			return
		}
		seen[x.ID] = true
	}
	if in.Widgets == nil {
		in.Widgets = []dashWidget{}
	}
	b, _ := json.Marshal(in.Widgets)
	if _, err := s.db.Exec(`UPDATE users SET dashboard = ? WHERE id = ?`, string(b), u.ID); err != nil {
		apiError(w, 500, "internal")
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}
