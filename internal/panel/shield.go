package panel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"sova/internal/agent"
)

// SOVA Shield looks at a copy of what visitors ask of a site's scripts. nginx
// sends the copy here and does not wait for a verdict, the module judges it.
// Nothing on this way can stop or change the visitor's own request. A site may
// be set to block: then an address that has done enough is given to Fail2Ban,
// and it is the next requests that do not come through. For administrators only.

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
	var block bool
	if err := s.db.QueryRow(`SELECT shield_block FROM sites WHERE id = ?`, x.ID).Scan(&block); err != nil {
		apiError(w, 500, "internal")
		return
	}
	writeJSON(w, 200, map[string]any{"enabled": x.Shield, "block": x.Shield && block, "status": x.Status, "report": json.RawMessage(out)})
}

func (s *Server) handleShieldSave(w http.ResponseWriter, r *http.Request) {
	u, x, ok := s.shieldFor(w, r)
	if !ok {
		return
	}
	var in struct {
		Enabled *bool `json:"enabled"`
		Block   *bool `json:"block"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Block != nil && in.Enabled == nil {
		s.shieldBlock(w, r, u, x, *in.Block)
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
		res, err := tx.Exec("UPDATE sites SET shield=?,shield_block=0,status='pending',updated_at=unixepoch() WHERE id=? AND status='active'", on, x.ID)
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
	if !on {
		s.shieldGuard(r.Context())
	}
	forgetShieldTarget(x.ID)
	writeJSON(w, 202, map[string]bool{"queued": true})
}

// shieldBlock turns the blocking of a watched site on or off.
func (s *Server) shieldBlock(w http.ResponseWriter, r *http.Request, u *User, x *Site, on bool) {
	if on && !x.Shield {
		apiError(w, 400, "bad_request")
		return
	}
	var err error
	if on {
		// Fail2Ban first: a switch that is on while nobody blocks would lie.
		if err = s.agent.CallTimeout(r.Context(), 2*time.Minute, "shield.guard", map[string]bool{"on": true}, nil); err != nil {
			s.audit(r, u, "shield.block", x.Domain, false, "enabled=true")
			if strings.Contains(err.Error(), "f2b_off") {
				apiError(w, 409, "shield_f2b_off")
			} else {
				apiError(w, 502, "agent_error", err.Error())
			}
			return
		}
	}
	_, err = s.db.Exec(`UPDATE sites SET shield_block=? WHERE id=?`, on, x.ID)
	s.audit(r, u, "shield.block", x.Domain, err == nil, fmt.Sprintf("enabled=%t", on))
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	forgetShieldTarget(x.ID)
	if !on {
		s.shieldGuard(r.Context())
	}
	writeJSON(w, 200, map[string]bool{"queued": false})
}

// shieldGuard takes the jail away, and its bans with it, when no site blocks.
func (s *Server) shieldGuard(ctx context.Context) {
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM sites WHERE shield = 1 AND shield_block = 1`).Scan(&n); err != nil || n > 0 {
		return
	}
	if err := s.agent.CallTimeout(ctx, 2*time.Minute, "shield.guard", map[string]bool{"on": false}, nil); err != nil {
		s.log.Warn("shield: bans are not taken back", "err", err)
	}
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
	code, out, err := s.moduleCall(r.Context(), u, "shield", r.Method, path, nil, nil)
	s.audit(r, u, "shield.journal", x.Domain, err == nil && code == 200, r.Method+" "+clip(r.PathValue("item"), 40))
	switch {
	case err != nil:
		apiError(w, 502, "module_down")
	case code == 200:
		// A mistake is taken back whole: the address comes in again.
		var free struct {
			Free string `json:"free"`
		}
		if json.Unmarshal(out, &free) == nil && free.Free != "" {
			if err := s.agent.Call(r.Context(), "f2b.unban", map[string]string{"ip": free.Free}, nil); err != nil {
				s.log.Warn("shield: unban", "ip", free.Free, "err", err)
			} else {
				s.audit(r, u, "f2b.unban", free.Free, true, "")
			}
		}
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
	m       map[int64]shieldPlace
	skipped map[int64]int // requests let past unseen, told with the next one
}{m: map[int64]shieldPlace{}, skipped: map[int64]int{}}

type shieldPlace struct {
	replayTarget
	block bool
}

func forgetShieldTarget(id int64) {
	shieldTargets.Lock()
	delete(shieldTargets.m, id)
	shieldTargets.Unlock()
}

var shieldSlots = make(chan struct{}, 32)

// shieldTarget is the module's name of a site that is watched now, and whether
// the site blocks.
func (s *Server) shieldTarget(id int64) (string, bool) {
	shieldTargets.Lock()
	t, ok := shieldTargets.m[id]
	shieldTargets.Unlock()
	if ok && time.Since(t.at) < 15*time.Second {
		return t.key, t.block
	}
	t = shieldPlace{replayTarget: replayTarget{at: time.Now()}}
	var created int64
	err := s.db.QueryRow(`SELECT created_at, shield_block FROM sites WHERE id = ? AND shield = 1 AND enabled = 1`, id).Scan(&created, &t.block)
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
	return t.key, t.block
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
	Block   bool        `json:"block,omitempty"`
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
	key, block := s.shieldTarget(id)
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
	in := shieldRequest{Method: r.Method, URI: r.Header.Get("X-Sova-Uri"), Proto: r.Header.Get("X-Sova-Proto"), Host: r.Host, IP: clientIP(r), Block: block}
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
	agent := r.UserAgent()
	go func() {
		defer func() { <-shieldSlots }()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		code, out, err := s.moduleCall(ctx, nil, "shield", "POST", "/inspect/"+key, in, nil)
		if err != nil || code != 204 && code != 200 {
			skip(in.Skipped + 1)
			return
		}
		var v struct {
			Ban string `json:"ban"`
		}
		if block && code == 200 && json.Unmarshal(out, &v) == nil && v.Ban == in.IP {
			select {
			case shieldBans <- struct{}{}:
				go func() {
					defer func() { <-shieldBans }()
					s.shieldStop(key, in.IP, agent)
				}()
			default: // the module asks again in a minute
			}
		}
	}()
}

// ---- blocking

// shieldBans: bans under way. Fail2Ban takes them one by one anyway.
var shieldBans = make(chan struct{}, 4)

var shieldResolver interface {
	LookupAddr(ctx context.Context, addr string) ([]string, error)
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
} = net.DefaultResolver

var searchHosts = []string{".googlebot.com.", ".google.com.", ".search.msn.com.", ".applebot.apple.com.", ".duckduckgo.com.", ".crawl.yahoo.net.", ".petalsearch.com."}

var searchAgent = regexp.MustCompile(`(?i)google|bingbot|applebot|duckduckbot|slurp|petalbot`)

// searchEngine: the address belongs to a search engine, by its name and that
// name's address, as the engines themselves say to check. When DNS is silent,
// who calls itself one is believed: losing a site's place in search costs more
// than an attack looked at a minute longer.
func searchEngine(ctx context.Context, ip netip.Addr, agent string) bool {
	// The engines name themselves. For anyone else a slow DNS must not hold the
	// door open.
	wait := time.Second
	if searchAgent.MatchString(agent) {
		wait = 5 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	silent := func(err error) bool {
		var de *net.DNSError
		return err != nil && !(errors.As(err, &de) && de.IsNotFound) && searchAgent.MatchString(agent)
	}
	names, err := shieldResolver.LookupAddr(ctx, ip.String())
	if err != nil {
		return silent(err)
	}
	for _, n := range names {
		n = strings.ToLower(rooted(n))
		if !slices.ContainsFunc(searchHosts, func(h string) bool { return strings.HasSuffix(n, h) }) {
			continue
		}
		back, err := shieldResolver.LookupIPAddr(ctx, n)
		if silent(err) {
			return true
		}
		for _, b := range back {
			if a, ok := netip.AddrFromSlice(b.IP); ok && a.Unmap() == ip {
				return true
			}
		}
	}
	return false
}

// shieldSpared says why the panel does not have an address banned.
func (s *Server) shieldSpared(ctx context.Context, ip netip.Addr, agent string) string {
	if isCloudflare(ip.AsSlice()) {
		return "a proxy: nginx does not know the visitor's own address"
	}
	// Someone who works in the panel from there now.
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT ip FROM sessions WHERE mfa_pending = 0 AND expires_at > unixepoch()`)
	if err != nil {
		return "the sessions cannot be read"
	}
	defer rows.Close()
	for rows.Next() {
		var x string
		if err := rows.Scan(&x); err != nil {
			return "the sessions cannot be read"
		}
		if a, err := netip.ParseAddr(x); err == nil && a.Unmap() == ip {
			return "signed in to the panel"
		}
	}
	if rows.Err() != nil {
		return "the sessions cannot be read"
	}
	if searchEngine(ctx, ip, agent) {
		return "a search engine"
	}
	return ""
}

// shieldStop has the address banned and tells the module that it was.
func (s *Server) shieldStop(key, addr, agent string) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	ip, err := netip.ParseAddr(addr)
	if err != nil {
		return
	}
	ip = ip.Unmap()
	if why := s.shieldSpared(ctx, ip, agent); why != "" {
		s.log.Info("shield: not banned", "ip", addr, "why", why)
		return
	}
	if err := s.agent.CallTimeout(ctx, 35*time.Second, "shield.ban", map[string]string{"ip": ip.String()}, nil); err != nil {
		s.log.Warn("shield: not banned", "ip", addr, "err", err)
		return
	}
	s.log.Info("shield: banned", "ip", addr)
	if _, _, err := s.moduleCall(ctx, nil, "shield", "POST", "/site/"+key+"/banned", map[string]string{"ip": addr}, nil); err != nil {
		s.log.Warn("shield: the journal does not know of a ban", "ip", addr, "err", err)
	}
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
			_, err := tx.Exec(`UPDATE sites SET shield = 0, shield_block = 0, updated_at = unixepoch() WHERE id = ?`, id)
			return err
		})
		if err != nil {
			return err
		}
	}
	s.shieldGuard(context.Background())
	return nil
}
