package panel

import (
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
)

// SOVA Shield looks at a copy of what visitors ask of a site's scripts. nginx
// sends the copy here and does not wait for a verdict, the module judges it.
// Nothing on this way can stop or change the visitor's own request. For
// administrators only.

const shieldBody = 32 << 10 // of a request's body; the module looks at no more

func (s *Server) shieldFor(w http.ResponseWriter, r *http.Request) (*User, *Site, bool) {
	u := userFrom(r)
	if !u.IsAdmin() || !s.moduleAllowed(u, "shield") {
		apiError(w, 403, "forbidden")
		return nil, nil, false
	}
	x, ok := s.siteFor(w, r)
	return u, x, ok
}

func (s *Server) handleShield(w http.ResponseWriter, r *http.Request) {
	u, x, ok := s.shieldFor(w, r)
	if !ok {
		return
	}
	code, out, err := s.moduleCall(r.Context(), u, "shield", "GET", "/site/"+replayKey(x), nil, nil)
	if err != nil || code != 200 || !json.Valid(out) {
		apiError(w, 502, "module_down")
		return
	}
	writeJSON(w, 200, map[string]any{"enabled": x.Shield, "status": x.Status, "report": json.RawMessage(out)})
}

func (s *Server) handleShieldSave(w http.ResponseWriter, r *http.Request) {
	u, x, ok := s.shieldFor(w, r)
	if !ok {
		return
	}
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Enabled == nil || *in.Enabled && (!x.Enabled || !agent.ShieldSite(x.Mode)) {
		apiError(w, 400, "bad_request")
		return
	}
	on := *in.Enabled
	if on == x.Shield {
		writeJSON(w, 200, map[string]bool{"queued": false})
		return
	}
	err := s.changeAndQueue("site.apply", &x.ID, u, x.Domain, nil, func(tx *sql.Tx) error {
		res, err := tx.Exec("UPDATE sites SET shield=?,status='pending',updated_at=unixepoch() WHERE id=? AND status='active'", on, x.ID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return fmt.Errorf("site changed")
		}
		return nil
	})
	s.audit(r, u, "shield.watch", x.Domain, err == nil, fmt.Sprintf("enabled=%t", on))
	if err != nil {
		apiError(w, 409, "cms_site_not_ready")
		return
	}
	writeJSON(w, 202, map[string]bool{"queued": true})
}

// shieldSite passes a change of one site's journal to the module.
func (s *Server) shieldSite(w http.ResponseWriter, r *http.Request) {
	u, x, ok := s.shieldFor(w, r)
	if !ok {
		return
	}
	path := "/site/" + replayKey(x)
	switch id := r.PathValue("item"); {
	case strings.ContainsAny(id, "/.%?#"):
		apiError(w, 404, "not_found")
		return
	case id == "":
		path += "/events"
	case r.Method == http.MethodPost:
		path += "/events/" + id + "/allow"
	default:
		path += "/excepts/" + id
	}
	code, _, err := s.moduleCall(r.Context(), u, "shield", r.Method, path, nil, nil)
	s.audit(r, u, "shield.journal", x.Domain, err == nil && code == 200, r.Method+" "+clip(r.PathValue("item"), 40))
	switch {
	case err != nil:
		apiError(w, 502, "module_down")
	case code == 200:
		writeJSON(w, 200, map[string]bool{"ok": true})
	case code == 404:
		apiError(w, 404, "not_found")
	default:
		apiError(w, 400, "bad_request")
	}
}

// ---- what nginx sends

var shieldTargets = struct {
	sync.Mutex
	m       map[int64]replayTarget
	skipped map[int64]int // requests let past unseen, told with the next one
}{m: map[int64]replayTarget{}, skipped: map[int64]int{}}

var shieldSlots = make(chan struct{}, 32)

// shieldTarget is the module's name of a site that is watched now.
func (s *Server) shieldTarget(id int64) string {
	shieldTargets.Lock()
	t, ok := shieldTargets.m[id]
	shieldTargets.Unlock()
	if ok && time.Since(t.at) < 15*time.Second {
		return t.key
	}
	t = replayTarget{at: time.Now()}
	var created int64
	err := s.db.QueryRow(`SELECT created_at FROM sites WHERE id = ? AND shield = 1 AND enabled = 1`, id).Scan(&created)
	if err == nil && s.moduleAllowed(&User{Role: "admin"}, "shield") {
		t.key = replayKey(&Site{ID: id, CreatedAt: created})
	}
	shieldTargets.Lock()
	if len(shieldTargets.m) > 10000 {
		clear(shieldTargets.m)
		clear(shieldTargets.skipped)
	}
	shieldTargets.m[id] = t
	shieldTargets.Unlock()
	return t.key
}

type shieldRequest struct {
	Method  string      `json:"method"`
	URI     string      `json:"uri"`
	Proto   string      `json:"proto"`
	Host    string      `json:"host"`
	IP      string      `json:"ip"`
	Header  [][2]string `json:"header"`
	Body    []byte      `json:"body"`
	Cut     bool        `json:"cut"`
	Skipped int         `json:"skipped"`
}

// handleShieldCopy answers nginx at once, whatever the module does with the
// copy: a visitor's connection may wait for this answer. When too many are
// under way the copy is dropped and counted.
func (s *Server) handleShieldCopy(w http.ResponseWriter, r *http.Request) {
	defer w.WriteHeader(http.StatusNoContent)
	id, err := strconv.ParseInt(r.Header.Get("X-Sova-Shield"), 10, 64)
	if err != nil {
		return
	}
	key := s.shieldTarget(id)
	if key == "" {
		return
	}
	skip := func(n int) {
		shieldTargets.Lock()
		shieldTargets.skipped[id] += n
		shieldTargets.Unlock()
	}
	select {
	case shieldSlots <- struct{}{}:
	default:
		skip(1)
		return
	}
	in := shieldRequest{Method: r.Method, URI: r.Header.Get("X-Sova-Uri"), Proto: r.Header.Get("X-Sova-Proto"), Host: r.Host, IP: clientIP(r)}
	in.Body, err = io.ReadAll(io.LimitReader(r.Body, shieldBody+1))
	if err != nil {
		<-shieldSlots
		skip(1)
		return
	}
	if len(in.Body) > shieldBody {
		in.Body, in.Cut = in.Body[:shieldBody], true
	}
	for k, list := range r.Header {
		if k == "X-Real-Ip" || k == "Connection" || strings.HasPrefix(k, "X-Sova-") {
			continue // nginx's own
		}
		for _, v := range list {
			in.Header = append(in.Header, [2]string{k, v})
		}
	}
	shieldTargets.Lock()
	in.Skipped = shieldTargets.skipped[id]
	delete(shieldTargets.skipped, id)
	shieldTargets.Unlock()
	go func() {
		defer func() { <-shieldSlots }()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if code, _, err := s.moduleCall(ctx, nil, "shield", "POST", "/inspect/"+key, in, nil); err != nil || code != 204 {
			skip(in.Skipped + 1)
		}
	}()
}

// shieldKeep names the sites there are, so that the rest is forgotten.
func (s *Server) shieldKeep(ctx context.Context) {
	keys, err := s.siteKeys(ctx)
	if err == nil {
		_, _, err = s.moduleCall(ctx, nil, "shield", "POST", "/keep", map[string]any{"sites": keys}, nil)
	}
	if err != nil {
		s.log.Warn("journals of removed sites", "err", err)
	}
}

// shieldOff stops the copying on every site once the module is removed: there
// is no page left to turn it off on.
func (s *Server) shieldOff() error {
	rows, err := s.db.Query(`SELECT id, domain FROM sites WHERE shield = 1`)
	if err != nil {
		return err
	}
	defer rows.Close()
	sites := map[int64]string{}
	for rows.Next() {
		var id int64
		var domain string
		if err := rows.Scan(&id, &domain); err != nil {
			return err
		}
		sites[id] = domain
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	for id, domain := range sites {
		err := s.changeAndQueue("site.apply", &id, nil, domain, nil, func(tx *sql.Tx) error {
			_, err := tx.Exec(`UPDATE sites SET shield = 0, updated_at = unixepoch() WHERE id = ?`, id)
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}
