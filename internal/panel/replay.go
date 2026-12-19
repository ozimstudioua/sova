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
	"strings"
	"sync"
	"time"

	"sova/internal/agent"
	"sova/internal/update"
)

// SOVA Replay records visits of a site. The module keeps the recordings and
// asks the model; the panel checks whose site it is, has nginx add the
// recorder, and takes in what browsers send, since nginx cannot reach a
// module's socket.

// replayKey names a site to the module. Ids are given out again, so the time
// the site was made goes with it.
func replayKey(x *Site) string { return fmt.Sprintf("%d-%d", x.ID, x.CreatedAt) }

func (s *Server) replayFor(w http.ResponseWriter, r *http.Request) (*User, *Site, bool) {
	u := userFrom(r)
	if !s.moduleAllowed(u, "replay") {
		apiError(w, 403, "forbidden")
		return nil, nil, false
	}
	x, ok := s.siteFor(w, r)
	return u, x, ok
}

// replayCall asks the module something of the panel's own accord or for a user.
func (s *Server) replayCall(ctx context.Context, u *User, name, method, path string, in any, header http.Header) (int, []byte, error) {
	var body io.Reader
	switch v := in.(type) {
	case nil:
	case []byte:
		body = bytes.NewReader(v)
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return 0, nil, err
		}
		body = bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, "http://module"+path, body)
	if err != nil {
		return 0, nil, err
	}
	for k, v := range header {
		req.Header[k] = v
	}
	if u == nil {
		u = &User{Role: "admin"}
	}
	_, license := s.license()
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Sova-License", license)
	req.Header.Set("X-Sova-Panel", s.panelID())
	req.Header.Set("X-Sova-Role", u.Role)
	req.Header.Set("X-Sova-User", strconv.FormatInt(u.ID, 10))
	req.Header.Set("X-Sova-Since", strconv.FormatInt(u.CreatedAt, 10))
	resp, err := moduleTransport(name).RoundTrip(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	return resp.StatusCode, out, err
}

func (s *Server) handleReplay(w http.ResponseWriter, r *http.Request) {
	u, x, ok := s.replayFor(w, r)
	if !ok {
		return
	}
	code, out, err := s.replayCall(r.Context(), u, "replay", "GET", "/site/"+replayKey(x), nil, nil)
	if err != nil || code != 200 || !json.Valid(out) {
		apiError(w, 502, "module_down")
		return
	}
	writeJSON(w, 200, map[string]any{"enabled": x.Replay, "blocked": !s.replayRight(s.replayOwner(x)), "report": json.RawMessage(out)})
}

// handleReplaySave keeps the settings in the module and turns the recording of
// the site on or off.
func (s *Server) handleReplaySave(w http.ResponseWriter, r *http.Request) {
	u, x, ok := s.replayFor(w, r)
	if !ok {
		return
	}
	var in struct {
		Enabled    *bool    `json:"enabled"`
		MinSeconds *int     `json:"min_seconds"`
		Sample     int      `json:"sample"`
		Days       int      `json:"days"`
		MB         int      `json:"mb"`
		MaskText   bool     `json:"mask_text"`
		Goal       string   `json:"goal"`
		Success    string   `json:"success"`
		Exclude    []string `json:"exclude"`
		Include    []string `json:"include"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Enabled == nil || *in.Enabled && !x.Replay && (!x.Enabled || !agent.MeterSite(x.Mode)) {
		apiError(w, 400, "bad_request")
		return
	}
	on := *in.Enabled
	in.Enabled = nil
	// An administrator reaches a client's site whose plan has no recordings;
	// recording it would do nothing.
	if on && !x.Replay && !s.replayRight(s.replayOwner(x)) {
		apiError(w, 409, "replay_plan")
		return
	}
	settings := map[string]any{"sample": in.Sample, "days": in.Days, "mb": in.MB, "mask_text": in.MaskText, "goal": in.Goal, "success": in.Success, "exclude": in.Exclude, "include": in.Include}
	// Left out, the module keeps its own.
	if in.MinSeconds != nil {
		settings["min_seconds"] = *in.MinSeconds
	}
	code, _, err := s.replayCall(r.Context(), u, "replay", "PUT", "/site/"+replayKey(x)+"/settings", settings, nil)
	if err != nil || code != 200 {
		if code == 400 {
			apiError(w, 400, "bad_request")
		} else {
			apiError(w, 502, "module_down")
		}
		return
	}
	// The recorder reads the settings itself; nginx changes with the switch
	// or with a change of what is hidden.
	if on == x.Replay {
		writeJSON(w, 200, map[string]bool{"queued": false})
		return
	}
	err = s.changeAndQueue("site.apply", &x.ID, u, x.Domain, nil, func(tx *sql.Tx) error {
		res, err := tx.Exec("UPDATE sites SET replay=?,status='pending',updated_at=unixepoch() WHERE id=? AND status='active' AND sysuser_id=?", on, x.ID, x.OwnerID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return fmt.Errorf("site changed")
		}
		return nil
	})
	s.audit(r, u, "replay.record", x.Domain, err == nil, fmt.Sprintf("enabled=%t", on))
	if err != nil {
		apiError(w, 409, "cms_site_not_ready")
		return
	}
	writeJSON(w, 202, map[string]bool{"queued": true})
}

// The page that plays a recording shows another site's pictures, styles and
// fonts; nothing of it may run a script, and only the panel may frame it.
const playerCSP = "default-src 'none'; script-src 'self'; connect-src 'self'; style-src 'self' 'unsafe-inline' https:; " +
	"img-src 'self' data: https:; font-src data: https:; media-src https:; frame-src 'self'; frame-ancestors 'self'; base-uri 'none'; form-action 'none'"

// replaySite passes a request about one site to the module; fixed is the
// module's path when it is not named after the panel's.
func (s *Server) replaySite(fixed string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u, x, ok := s.replayFor(w, r)
		if !ok {
			return
		}
		path := fixed
		if path == "" {
			_, rest, _ := strings.Cut(r.URL.Path, "/replay/")
			if strings.Contains(rest, "..") {
				apiError(w, 404, "not_found")
				return
			}
			path = "/site/" + replayKey(x) + "/" + rest
		} else {
			w.Header().Set("Content-Security-Policy", playerCSP)
			w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		}
		// An analysis takes minutes.
		rc := http.NewResponseController(w)
		_ = rc.SetReadDeadline(time.Time{})
		_ = rc.SetWriteDeadline(time.Now().Add(20 * time.Minute))
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		_, license := s.license()
		s.proxyModule(w, r, u, "replay", path, license)
	}
}

// ---- what browsers of a recorded site ask

type replayTarget struct {
	key string // empty: not recorded
	at  time.Time
}

var replayTargets = struct {
	sync.Mutex
	m map[int64]replayTarget
}{m: map[int64]replayTarget{}}

var replaySlots = make(chan struct{}, 32)

// replayTarget is the module's name of a site that may be recorded now.
func (s *Server) replayTarget(id int64) string {
	replayTargets.Lock()
	t, ok := replayTargets.m[id]
	replayTargets.Unlock()
	if ok && time.Since(t.at) < 15*time.Second {
		return t.key
	}
	t = replayTarget{at: time.Now()}
	var created, owner int64
	err := s.db.QueryRow(`SELECT s.created_at, COALESCE(y.panel_user_id, 0) FROM sites s JOIN sysusers y ON y.id = s.sysuser_id
		WHERE s.id = ? AND s.replay = 1 AND s.enabled = 1`, id).Scan(&created, &owner)
	if err == nil && s.replayRight(owner) {
		t.key = replayKey(&Site{ID: id, CreatedAt: created})
	}
	replayTargets.Lock()
	// Only what nginx names gets here; still, keep the map small.
	if len(replayTargets.m) > 10000 {
		clear(replayTargets.m)
	}
	replayTargets.m[id] = t
	replayTargets.Unlock()
	return t.key
}

// replayOwner is the client a site belongs to, 0 for the administrators' own.
func (s *Server) replayOwner(x *Site) int64 {
	var owner int64
	if err := s.db.QueryRow(`SELECT COALESCE(panel_user_id, 0) FROM sysusers WHERE id = ?`, x.OwnerID).Scan(&owner); err != nil {
		return -1 // nobody: not recorded
	}
	return owner
}

// replayRight: the module works, and the owner of the site may still use it.
func (s *Server) replayRight(owner int64) bool {
	if owner == 0 { // the administrators' own
		return s.moduleAllowed(&User{Role: "admin"}, "replay")
	}
	u, err := scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE id = ? AND status = 'active'`, owner))
	return err == nil && s.moduleAllowed(u, "replay")
}

// handleReplayPublic answers nginx of a recorded site: GET the recorder, POST
// a part of a recording. Anybody may send both.
func (s *Server) handleReplayPublic(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	id, err := strconv.ParseInt(r.Header.Get("X-Sova-Replay"), 10, 64)
	if err != nil || r.Method != http.MethodGet && r.Method != http.MethodPost && r.Method != http.MethodHead {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	select {
	case replaySlots <- struct{}{}:
		defer func() { <-replaySlots }()
	default:
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	key := s.replayTarget(id)
	if r.Method != http.MethodPost {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		if key == "" {
			// A page from a cache asks on: an empty script, not to be kept, so
			// that recording starts as soon as it may.
			w.Header().Set("Cache-Control", "no-store")
			return
		}
		w.Header().Set("Cache-Control", "public, max-age=300")
		code, out, err := s.replayCall(r.Context(), nil, "replay", "GET", "/recorder/"+key, nil, nil)
		if err != nil || code != 200 {
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write(out)
		return
	}
	if key == "" {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return
	}
	code, _, err := s.replayCall(r.Context(), nil, "replay", "POST", "/ingest/"+key, body,
		http.Header{"X-Replay-Ip": {clientIP(r)}, "X-Replay-Ua": {r.UserAgent()}})
	if err != nil {
		code = http.StatusServiceUnavailable
	}
	w.WriteHeader(code)
}

// replayKeep names the sites there are, so that recordings of removed ones go
// and old ones are cleared even where nobody visits.
func (s *Server) replayKeep(ctx context.Context) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, created_at FROM sites`)
	if err != nil {
		return
	}
	defer rows.Close()
	keys := []string{}
	for rows.Next() {
		var x Site
		if rows.Scan(&x.ID, &x.CreatedAt) != nil {
			return
		}
		keys = append(keys, replayKey(&x))
	}
	if rows.Err() != nil {
		return
	}
	rows.Close()
	if _, _, err := s.replayCall(ctx, nil, "replay", "POST", "/keep", map[string]any{"sites": keys}, nil); err != nil {
		s.log.Warn("recordings of removed sites", "err", err)
	}
}

// handleReplayBorrow copies the person's own key of SOVA AI into SOVA Replay.
// The key goes from one module to the other and never to the browser.
func (s *Server) handleReplayBorrow(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	if !s.moduleAllowed(u, "replay") {
		apiError(w, 403, "forbidden")
		return
	}
	// Before 0.2.19 SOVA AI does not give its key away.
	ai, installed := installedModules()["ai"]
	available := installed && u.Impersonator == "" && s.moduleAllowed(u, "ai") && !update.Newer("0.2.19", ai.Version)
	var key struct {
		Provider string `json:"provider"`
		Model    string `json:"model"`
		Key      string `json:"key"`
	}
	if available {
		code, out, err := s.replayCall(r.Context(), u, "ai", "GET", "/export-key", nil, http.Header{"X-Sova-Internal": {"1"}})
		available = err == nil && code == 200 && json.Unmarshal(out, &key) == nil && key.Key != ""
	}
	if r.Method == http.MethodGet {
		writeJSON(w, 200, map[string]bool{"available": available})
		return
	}
	if !available {
		apiError(w, 409, "not_found")
		return
	}
	code, out, err := s.replayCall(r.Context(), u, "replay", "PUT", "/config", key, nil)
	s.audit(r, u, "replay.key", "ai", err == nil && code == 200, key.Provider)
	if err != nil || code != 200 || !json.Valid(out) {
		apiError(w, 502, "module_down")
		return
	}
	writeJSON(w, 200, json.RawMessage(out))
}
