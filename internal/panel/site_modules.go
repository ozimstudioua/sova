package panel

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"sova/internal/agent"
)

// Limit simultaneous log samples across all dashboards to keep memory bounded.
var reportSlots = make(chan struct{}, 2)

// The module cannot choose a log or account. Only a bounded sample of the
// authorized site's access log goes to its local socket. Return aggregates.
func (s *Server) siteReport(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u := userFrom(r)
		if !s.moduleAllowed(u, name) {
			apiError(w, 403, "forbidden")
			return
		}
		x, ok := s.siteFor(w, r)
		if !ok {
			return
		}
		select {
		case reportSlots <- struct{}{}:
			defer func() { <-reportSlots }()
		case <-r.Context().Done():
			return
		}
		var sample struct {
			Lines     []string `json:"lines"`
			Truncated bool     `json:"truncated"`
		}
		err := s.agent.Call(r.Context(), "site.log", agent.SiteLogParams{Domain: x.Domain, User: x.Owner, Log: "frontend.access", Report: true}, &sample)
		if err != nil {
			apiError(w, 502, agentCode(err))
			return
		}
		body, err := json.Marshal(sample)
		if err != nil {
			apiError(w, 500, "internal")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		request, err := http.NewRequestWithContext(ctx, "POST", "http://module/report", bytes.NewReader(body))
		if err != nil {
			apiError(w, 500, "internal")
			return
		}
		_, license := s.license()
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Sova-License", license)
		request.Header.Set("X-Sova-Panel", s.panelID())
		request.Header.Set("X-Sova-Role", u.Role)
		request.Header.Set("X-Sova-User", strconv.FormatInt(u.ID, 10))
		request.Header.Set("X-Sova-Since", strconv.FormatInt(u.CreatedAt, 10))
		resp, err := moduleTransport(name).RoundTrip(request)
		if err != nil {
			apiError(w, 502, "module_down")
			return
		}
		defer resp.Body.Close()
		var report json.RawMessage
		if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&report) != nil {
			apiError(w, 502, "module_down")
			return
		}
		account := u.Login
		if u.IsAdmin() {
			account = ""
			_ = s.db.QueryRow("SELECT users.login FROM users JOIN sysusers ON users.id=sysusers.panel_user_id WHERE sysusers.id=?", x.OwnerID).Scan(&account)
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, 200, map[string]any{"account": account, "report": report})
	}
}

func (s *Server) speedSite(w http.ResponseWriter, r *http.Request) *Site {
	if !s.moduleAllowed(userFrom(r), "speed") {
		apiError(w, 403, "forbidden")
		return nil
	}
	x, ok := s.siteFor(w, r)
	if !ok {
		return nil
	}
	if !x.Enabled || x.Status != "active" || (x.Mode != "php_fpm" && x.Mode != "static" && x.Mode != "apache") {
		apiError(w, 409, "cms_site_not_ready")
		return nil
	}
	return x
}

func (s *Server) handleSpeed(w http.ResponseWriter, r *http.Request) {
	x := s.speedSite(w, r)
	if x == nil {
		return
	}
	var in struct {
		Gzip *bool `json:"gzip"`
		Days *int  `json:"days"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Gzip == nil || in.Days == nil || !agent.ValidCacheDays(*in.Days) {
		apiError(w, 400, "bad_request")
		return
	}
	u := userFrom(r)
	err := s.changeAndQueue("site.apply", &x.ID, u, x.Domain, nil, func(tx *sql.Tx) error {
		res, err := tx.Exec("UPDATE sites SET speed_gzip=?,speed_days=?,status='pending',updated_at=unixepoch() WHERE id=? AND status='active' AND sysuser_id=?", *in.Gzip, *in.Days, x.ID, x.OwnerID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return fmt.Errorf("site changed")
		}
		return nil
	})
	s.audit(r, u, "speed.update", x.Domain, err == nil, fmt.Sprintf("gzip=%t days=%d", *in.Gzip, *in.Days))
	if err != nil {
		apiError(w, 409, "cms_site_not_ready")
		return
	}
	writeJSON(w, 202, map[string]bool{"queued": true})
}

func (s *Server) handleSpeedTest(w http.ResponseWriter, r *http.Request) {
	x := s.speedSite(w, r)
	if x == nil {
		return
	}
	code, ms, err := checkSite(r.Context(), s.monitorClient(), monitorTarget{id: x.ID, domain: x.Domain, https: s.siteHTTPS(x)})
	writeJSON(w, 200, map[string]any{"ms": ms, "code": code, "ok": err == nil && code >= 200 && code < 400})
}
