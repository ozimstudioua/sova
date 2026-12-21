package panel

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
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
		if name == "analytics" && r.URL.Query().Has("curve") {
			s.analyticsCurve(w, r, u, x)
			return
		}
		if name == "analytics" && r.URL.Query().Has("days") {
			s.analyticsDays(w, r, u, x)
			return
		}
		select {
		case reportSlots <- struct{}{}:
			defer func() { <-reportSlots }()
		case <-r.Context().Done():
			return
		}
		var sample struct {
			Domain string `json:"domain"`
			Start  int64  `json:"start"`
			End    int64  `json:"end"`
			Step   int64  `json:"step"`
			Meter  bool   `json:"meter"`

			Lines     []string `json:"lines"`
			Truncated bool     `json:"truncated"`
		}
		sample.Domain = x.Domain
		query := r.URL.Query()
		live := name == "analytics" && query.Get("live") == "1"
		if live {
			// The last half an hour, by the minute.
			sample.Step = 60
			sample.End = time.Now().Unix()/60*60 + 60
			sample.Start = sample.End - 30*60
			sample.Meter = query.Get("meter") == "1"
		} else if name == "analytics" && query.Has("start") {
			sample.Start, _ = strconv.ParseInt(query.Get("start"), 10, 64)
			sample.End, _ = strconv.ParseInt(query.Get("end"), 10, 64)
			sample.Step, _ = strconv.ParseInt(query.Get("step"), 10, 64)
			sample.Meter = query.Get("meter") == "1"
			now := time.Now().Unix()
			if sample.Start < now-63*86400 || sample.End > now+86400 || sample.Start >= sample.End || (sample.Step != 3600 && sample.Step != 86400) || sample.End-sample.Start > 62*sample.Step {
				apiError(w, 400, "bad_request")
				return
			}
		}
		log := agent.SiteLogParams{Domain: x.Domain, User: x.Owner, Log: "frontend.access", Report: true, History: name == "analytics" && !live}
		// A short period is read by its time, with the one before it to compare:
		// the tail of a busy log may not reach back a day.
		if length := sample.End - sample.Start; !live && sample.Start > 0 && length <= 2*86400+3600 {
			log.Start, log.Whole, log.End = sample.Start-length, sample.Start, sample.End
		}
		err := s.agent.CallTimeout(r.Context(), 2*time.Minute, "site.log", log, &sample)
		if err != nil {
			apiError(w, 502, agentCode(err))
			return
		}
		report, err := s.moduleReport(r.Context(), u, name, "/report", sample)
		if err != nil {
			apiError(w, 502, "module_down")
			return
		}
		s.writeReport(w, u, x, name, report)
	}
}

// moduleReport sends a module what it counts from and returns its answer. u is
// nil when the panel itself asks.
func (s *Server) moduleReport(ctx context.Context, u *User, name, path string, sample any) (json.RawMessage, error) {
	out, err := s.moduleAnswer(ctx, u, name, path, sample)
	if err == nil && !json.Valid(out) {
		err = errors.New("module: not JSON")
	}
	return out, err
}

func (s *Server) moduleAnswer(ctx context.Context, u *User, name, path string, sample any) ([]byte, error) {
	body, err := json.Marshal(sample)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, "POST", "http://module"+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	_, license := s.license()
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Sova-License", license)
	request.Header.Set("X-Sova-Panel", s.panelID())
	if u == nil {
		u = &User{Role: "admin"}
	}
	request.Header.Set("X-Sova-Role", u.Role)
	request.Header.Set("X-Sova-User", strconv.FormatInt(u.ID, 10))
	request.Header.Set("X-Sova-Since", strconv.FormatInt(u.CreatedAt, 10))
	resp, err := moduleTransport(name).RoundTrip(request)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("module: HTTP %d", resp.StatusCode)
	}
	most := int64(1 << 20)
	if name == "siteaudit" && path == "/report" {
		most = 8 << 20 // Includes the ephemeral browser snapshot.
	}
	out, err := io.ReadAll(io.LimitReader(resp.Body, most+1))
	if err == nil && int64(len(out)) > most {
		err = errors.New("module: the answer is too long")
	}
	return out, err
}

func (s *Server) writeReport(w http.ResponseWriter, u *User, x *Site, name string, report json.RawMessage) {
	account := u.Login
	if u.IsAdmin() {
		account = ""
		_ = s.db.QueryRow("SELECT users.login FROM users JOIN sysusers ON users.id=sysusers.panel_user_id WHERE sysusers.id=?", x.OwnerID).Scan(&account)
	}
	out := map[string]any{"account": account, "report": report}
	if name == "speed" {
		out["webp"] = s.webpState(x)
		out["admin"] = u.IsAdmin()
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, out)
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
		TTL     *int  `json:"ttl"`
		All     *bool `json:"all"` // keep every public page, not only the first
		WebP    *bool `json:"webp"`
		OPcache *bool `json:"opcache"`
		Gzip    *bool `json:"gzip"`
		Days    *int  `json:"days"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Gzip == nil || in.Days == nil || !agent.ValidCacheDays(*in.Days) {
		apiError(w, 400, "bad_request")
		return
	}
	if in.TTL != nil {
		if !agent.ValidTTL(*in.TTL) || (*in.TTL > 0 && (x.Mode == "static" || x.AuthUser != "" || x.StagingOf != nil)) {
			apiError(w, 400, "bad_request")
			return
		}
		x.SpeedTTL = *in.TTL
	}
	if in.All != nil {
		x.SpeedAll = *in.All
	}
	if in.WebP != nil {
		x.SpeedWebP = *in.WebP
	}
	if in.OPcache != nil {
		if x.Mode == "static" {
			apiError(w, 400, "bad_request")
			return
		}
		if x.PHP.Ini == nil {
			x.PHP.Ini = map[string]string{}
		}
		if *in.OPcache {
			x.PHP.Ini["opcache.enable"] = "1"
		} else {
			x.PHP.Ini["opcache.enable"] = "0"
		}
	}
	php, _ := json.Marshal(x.PHP)
	u := userFrom(r)
	err := s.changeAndQueue("site.apply", &x.ID, u, x.Domain, nil, func(tx *sql.Tx) error {
		res, err := tx.Exec("UPDATE sites SET speed_gzip=?,speed_days=?,speed_ttl=?,speed_all=?,speed_webp=?,speed_epoch=lower(hex(randomblob(16))),php_extra=CASE WHEN ? THEN ? ELSE php_extra END,status='pending',updated_at=unixepoch() WHERE id=? AND status='active' AND sysuser_id=?", *in.Gzip, *in.Days, x.SpeedTTL, x.SpeedAll, x.SpeedWebP, in.OPcache != nil, string(php), x.ID, x.OwnerID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return fmt.Errorf("site changed")
		}
		return nil
	})
	s.audit(r, u, "speed.update", x.Domain, err == nil, fmt.Sprintf("gzip=%t days=%d ttl=%d all=%t webp=%t", *in.Gzip, *in.Days, x.SpeedTTL, x.SpeedAll, x.SpeedWebP))
	if err != nil {
		apiError(w, 409, "cms_site_not_ready")
		return
	}
	s.wakeWebP()
	writeJSON(w, 202, map[string]bool{"queued": true})
}

func (s *Server) handleSpeedTest(w http.ResponseWriter, r *http.Request) {
	x := s.speedSite(w, r)
	if x == nil {
		return
	}
	scheme := "http"
	if s.siteHTTPS(x) {
		scheme = "https"
	}
	req, err := http.NewRequestWithContext(r.Context(), "GET", scheme+"://"+x.Domain+"/", nil)
	if err != nil {
		apiError(w, 400, "bad_request")
		return
	}
	req.Header.Set("User-Agent", "SOVA-monitor/1")
	req.Header.Set("Accept-Encoding", "gzip")
	start := time.Now()
	resp, err := s.monitorClient().Do(req)
	ms := time.Since(start).Milliseconds()
	code := 0
	headers := http.Header{}
	var page *pageFacts
	if err == nil {
		code = resp.StatusCode
		headers = resp.Header
		if r.URL.Query().Get("page") == "1" && code == 200 {
			page = readPage(resp)
		}
		io.Copy(io.Discard, io.LimitReader(resp.Body, 2<<20))
		resp.Body.Close()
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, map[string]any{"page": page, "cache": headers.Get("X-Sova-Cache"), "control": headers.Get("Cache-Control"), "encoding": headers.Get("Content-Encoding"), "ms": ms, "code": code, "ok": err == nil && code >= 200 && code < 400})
}

func (s *Server) handleMeter(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	if !s.moduleAllowed(u, "analytics") {
		apiError(w, 403, "forbidden")
		return
	}
	x, ok := s.siteFor(w, r)
	if !ok {
		return
	}
	var in struct {
		Enabled *bool `json:"enabled"`
		Insert  *bool `json:"insert"` // nginx adds the tag itself; so unless told otherwise
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Enabled == nil || !x.Enabled || !agent.MeterSite(x.Mode) {
		apiError(w, 400, "bad_request")
		return
	}
	insert := *in.Enabled && (in.Insert == nil || *in.Insert)
	err := s.changeAndQueue("site.apply", &x.ID, u, x.Domain, nil, func(tx *sql.Tx) error {
		res, e := tx.Exec("UPDATE sites SET analytics_meter=?,analytics_insert=?,status='pending',updated_at=unixepoch() WHERE id=? AND status='active' AND sysuser_id=?", *in.Enabled, insert, x.ID, x.OwnerID)
		if e != nil {
			return e
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return fmt.Errorf("site changed")
		}
		return nil
	})
	s.audit(r, u, "analytics.meter", x.Domain, err == nil, fmt.Sprintf("enabled=%t insert=%t", *in.Enabled, insert))
	if err != nil {
		apiError(w, 409, "cms_site_not_ready")
		return
	}
	writeJSON(w, 202, map[string]bool{"queued": true})
}
