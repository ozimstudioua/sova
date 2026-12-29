package panel

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"sova/internal/agent"
	"sova/internal/buildinfo"
	"sova/internal/update"
)

// Modules: additions to the panel, bought on the product site for one server.
//
// The site answers with a license, a list signed with the support-code key:
// which modules this panel has and the last day each may work on this license.
// It is asked once a day, and what is in place goes on for up to 30 days when
// the site does not answer. The agent installs a module's signed package; the
// panel passes an administrator's requests on to the module's own process.

const (
	licenseKey    = "modules_license"
	licensePrefix = "SOVAL1."
	licenseMax    = 8000
	agreedKey     = "modules_agreed"
)

type license struct {
	Panel   string            `json:"p"`
	Until   string            `json:"u"`
	Modules map[string]string `json:"m"` // name -> YYYY-MM-DD, the last day
}

func dayOver(d string, now time.Time) bool {
	t, err := time.Parse("2006-01-02", d)
	// A day more: the site counts days in Kyiv, the server in its own zone.
	return err != nil || !now.Before(t.Add(48*time.Hour))
}

// readLicense checks a license for this panel; ok is false for any other.
func readLicense(text, panel string) (license, bool) {
	var l license
	body, found := strings.CutPrefix(text, licensePrefix)
	payload, sig, found2 := strings.Cut(body, ".")
	if !found || !found2 || len(text) > licenseMax {
		return l, false
	}
	key, _ := base64.StdEncoding.DecodeString(supportPublicKey)
	rawSig, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil || len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, []byte(licensePrefix+payload), rawSig) {
		return l, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil || json.Unmarshal(raw, &l) != nil || l.Panel != panel {
		return license{}, false
	}
	return l, true
}

// license returns the one in place and its text.
func (s *Server) license() (license, string) {
	var text string
	if !s.getSetting(licenseKey, &text) || text == "" {
		return license{}, ""
	}
	l, ok := readLicense(text, s.panelID())
	if !ok {
		return license{}, ""
	}
	return l, text
}

func (l license) allows(name string, now time.Time) bool {
	if agent.LocalModule(name) {
		return true // the server owner's own, put in by root
	}
	d, ok := l.Modules[name]
	return ok && !dayOver(d, now)
}

var modulesDir = agent.ModulesDir

// installedModules reads what the agent has put in place.
func installedModules() map[string]agent.ModuleInfo {
	out := map[string]agent.ModuleInfo{}
	dirs, _ := os.ReadDir(modulesDir)
	for _, d := range dirs {
		if !d.IsDir() || !update.ValidModule(d.Name()) {
			continue
		}
		if m, err := agent.ReadModule(filepath.Join(modulesDir, d.Name())); err == nil && m.Name == d.Name() {
			out[m.Name] = m
		}
	}
	return out
}

type activeModule struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Clients bool   `json:"clients"` // this version can serve clients
	// Title is there for a local module only: the panel has no texts for it.
	Title map[string]string `json:"title,omitempty"`
}

func validModuleOverrides(values ...*string) bool {
	for _, v := range values {
		if v != nil && *v != "" && *v != "on" && *v != "off" {
			return false
		}
	}
	return true
}

// Only known client modules are assignable. An explicit grant or denial
// takes precedence over the plan.
func (s *Server) mayUse(u *User, m agent.ModuleInfo) bool {
	if u.IsAdmin() {
		return true
	}
	if m.Name == "billingpro" {
		return m.Clients && !u.Guest && s.shopID(u.ID) > 0
	}
	// Impersonation follows the client's grants except for private AI chats.
	if !m.Clients || (u.Guest && (m.Name == "cloudflare" || m.Name == "dbdoctor" || m.Name == "siteaudit" || m.Name == "antispam")) || (u.Impersonator != "" && m.Name == "ai") {
		return false
	}
	if m.Name == "docker" { // by the number of apps in the plan
		p := s.userPlan(u.ID)
		return p != nil && *p.DockerApps > 0
	}
	overrides := map[string]string{"ai": u.AI, "wordpress": u.WordPress, "analytics": u.Analytics, "speed": u.Speed, "diskanalyzer": u.DiskAnalyzer, "cloudflare": u.Cloudflare, "replay": u.Replay, "dbdoctor": u.DBDoctor, "siteaudit": u.SiteAudit, "antispam": u.Antispam}
	override, known := overrides[m.Name]
	if !known || override != "" {
		return override == "on"
	}
	// A reseller has the modules of the reseller plan as well as of their own.
	for _, p := range []*HostingPlan{s.userPlan(u.ID), s.resellerPlanOf(u.ID)} {
		if p == nil {
			continue
		}
		enabled := map[string]*bool{"ai": p.AI, "wordpress": p.WordPress, "analytics": p.Analytics, "speed": p.Speed, "diskanalyzer": p.DiskAnalyzer, "cloudflare": p.Cloudflare, "replay": p.Replay, "dbdoctor": p.DBDoctor, "siteaudit": p.SiteAudit, "antispam": p.Antispam}[m.Name]
		if enabled != nil && *enabled {
			return true
		}
	}
	return false
}

func (s *Server) moduleAllowed(u *User, name string) bool {
	m, ok := installedModules()[name]
	if !ok || !s.mayUse(u, m) {
		return false
	}
	l, _ := s.license()
	return l.allows(name, time.Now())
}

// activeModules are installed, paid for and open to the user: their interface
// is loaded.
func (s *Server) activeModules(u *User) []activeModule {
	out := []activeModule{}
	inst := installedModules()
	if len(inst) == 0 {
		return out
	}
	l, _ := s.license()
	now := time.Now()
	for _, m := range inst {
		if l.allows(m.Name, now) && s.mayUse(u, m) {
			out = append(out, activeModule{m.Name, m.Version, m.Clients, m.Title})
		}
	}
	return out
}

// ---- the site ----

type catalogModule struct {
	Name      string            `json:"name"`
	Title     map[string]string `json:"title"`
	Summary   map[string]string `json:"summary"`
	Price     *int              `json:"price"`      // euros a month
	PriceOnce *int              `json:"price_once"` // euros, for good
	Preview   bool              `json:"preview,omitempty"`
	Version   string            `json:"version"` // of the package; "" when there is none yet
	Terms     *moduleTerms      `json:"terms,omitempty"`
}

// moduleTerms are what an administrator agrees to before a module is put in.
type moduleTerms struct {
	Version string                    `json:"version"`
	Text    map[string][]termsSection `json:"text"` // by language
}

type termsSection struct {
	Title string `json:"title"`
	Text  string `json:"text"`
}

// agreement: who agreed to which terms of a module, and when.
type agreement struct {
	Version string `json:"version"`
	Login   string `json:"login"`
	At      int64  `json:"at"`
}

func (s *Server) agreements() map[string]agreement {
	out := map[string]agreement{}
	s.getSetting(agreedKey, &out)
	return out
}

type siteModules struct {
	License string          `json:"license"`
	Moved   bool            `json:"moved"`
	Catalog []catalogModule `json:"catalog"`
	// Paid says until when each module is paid, "" for good: only to show.
	Paid map[string]string `json:"paid"`
	// Ends names the modules about to stop: the term is over or nearly so, or
	// a free module now has a price. The last day each still works.
	Ends map[string]string `json:"ends"`
}

// moduleNotes are kept from the site's last answer, so that the warning
// about a module that stops is there after a restart and without the site.
type moduleNotes struct {
	Titles map[string]string `json:"titles"`
	Ends   map[string]string `json:"ends"`
}

const notesKey = "modules_notes"

func (s *Server) moduleNotes() moduleNotes {
	var n moduleNotes
	s.getSetting(notesKey, &n)
	return n
}

func (s *Server) keepModuleNotes(site siteModules) {
	n := moduleNotes{Titles: map[string]string{}, Ends: map[string]string{}}
	for _, m := range site.Catalog {
		if t := m.Title["uk"]; t != "" {
			n.Titles[m.Name] = clip(t, 80)
		}
	}
	for name, d := range site.Ends {
		if _, err := time.Parse("2006-01-02", d); err == nil && update.ValidModule(name) {
			n.Ends[name] = d
		}
	}
	if err := s.setSetting(notesKey, n); err != nil {
		slog.Warn("modules notes", "err", err)
	}
}

// moduleIssues: installed modules that have stopped or will soon.
func (s *Server) moduleIssues() []Issue {
	inst := installedModules()
	if len(inst) == 0 {
		return nil
	}
	l, _ := s.license()
	notes, now := s.moduleNotes(), time.Now()
	var out []Issue
	for _, name := range slices.Sorted(maps.Keys(inst)) {
		title := notes.Titles[name]
		if title == "" {
			title = name
		}
		if !l.allows(name, now) {
			out = append(out, Issue{"warning", "module_off", title, ""})
		} else if d := notes.Ends[name]; d != "" {
			out = append(out, Issue{"warning", "module_ends", title, d})
		}
	}
	return out
}

var modulesCache struct {
	sync.Mutex
	site siteModules
	at   time.Time
	err  string
}

// modulesKnown is the site's last answer for those who must not wait for it.
var modulesKnown atomic.Pointer[siteModules]

// moduleUpdates counts the newer versions already known, as the Modules page
// shows them, without asking the site.
func (s *Server) moduleUpdates() int {
	site := modulesKnown.Load()
	if site == nil {
		return 0
	}
	inst, n := installedModules(), 0
	if len(inst) == 0 {
		return 0
	}
	l, _ := s.license()
	now := time.Now()
	for _, m := range site.Catalog {
		if v := inst[m.Name].Version; v != "" && l.allows(m.Name, now) && update.Newer(m.Version, v) {
			n++
		}
	}
	return n
}

// askModules brings the license and the catalogue from the site, at most once
// per maxAge.
func (s *Server) askModules(ctx context.Context, maxAge time.Duration) (siteModules, time.Time, string) {
	c := &modulesCache
	c.Lock()
	defer c.Unlock()
	if time.Since(c.at) < maxAge {
		return c.site, c.at, c.err
	}
	site, err := fetchModules(ctx, s.panelID())
	if err != nil && ctx.Err() != nil {
		return c.site, c.at, c.err // the page was closed: says nothing of the site
	}
	c.at, c.err = time.Now(), ""
	if err != nil {
		c.err = err.Error()
		return c.site, c.at, c.err
	}
	c.site = site
	modulesKnown.Store(&site)
	s.keepModuleNotes(site)
	if l, ok := readLicense(site.License, s.panelID()); ok {
		if _, was := s.license(); was != site.License {
			if err := s.setSetting(licenseKey, site.License); err != nil {
				c.err = err.Error()
			}
		}
		slog.Debug("modules license", "until", l.Until)
	}
	return c.site, c.at, c.err
}

func fetchModules(ctx context.Context, panel string) (siteModules, error) {
	var out siteModules
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", update.ModulesURL()+"/api/modules?panel="+url.QueryEscape(panel), nil)
	if err != nil {
		return out, err
	}
	req.Header.Set("User-Agent", "sova-panel")
	resp, err := update.ModuleHTTP.Do(req)
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return out, errors.New("HTTP " + strconv.Itoa(resp.StatusCode))
	}
	return out, json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out)
}

// modulesLoop renews the license once a day and, with automatic updates of
// modules on, updates them at night.
func (s *Server) modulesLoop(ctx context.Context) {
	t := time.NewTimer(3 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		t.Reset(time.Hour)
		inst := installedModules()
		maps.DeleteFunc(inst, func(name string, _ agent.ModuleInfo) bool { return agent.LocalModule(name) })
		if l, _ := s.license(); len(l.Modules) == 0 && len(inst) == 0 {
			continue // no modules: the site is not asked
		}
		if _, ok := inst["replay"]; ok {
			s.replayKeep(ctx)
		}
		if _, ok := inst["shield"]; ok {
			s.shieldKeep(ctx)
		}
		_, analytics := inst["analytics"]
		if _, replay := inst["replay"]; analytics || replay {
			s.updateGeo(ctx)
		}
		site, _, problem := s.askModules(ctx, 23*time.Hour)
		if h := nowLocal().Hour(); problem != "" || !s.updateSettings().modules() || h < 3 || h >= 6 || s.busyTasks() > 0 {
			continue
		}
		l, _ := s.license()
		agreed := s.agreements()
		for _, m := range site.Catalog {
			if _, yes := agreed[m.Name]; m.Terms != nil && !yes {
				continue // nobody has agreed to any terms yet: updated by hand, with them shown
			}
			if have, ok := inst[m.Name]; ok && l.allows(m.Name, time.Now()) && update.Newer(m.Version, have.Version) && !s.moduleTried(m.Name, m.Version) {
				_, _ = s.enqueue("module.install", nil, nil, m.Name, agent.ModuleParams{Name: m.Name, Panel: s.panelID(), Version: m.Version})
			}
		}
	}
}

// updateGeo keeps the country list of SOVA Analytics and SOVA Replay fresh; the agent does
// nothing while it has this month's.
func (s *Server) updateGeo(ctx context.Context) {
	if err := s.agent.CallTimeout(ctx, 6*time.Minute, "geo.update", nil, nil); err != nil {
		s.log.Warn("country list", "err", err)
	}
}

// moduleTried: this version failed lately; it is not tried every hour.
func (s *Server) moduleTried(name, version string) bool {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM tasks WHERE kind = 'module.install' AND target = ? AND status = 'failed'
		AND json_extract(params, '$.version') = ? AND created_at > unixepoch() - 7 * 86400`, name, version).Scan(&n)
	return n > 0
}

// ---- the Modules page ----

func (s *Server) handleModules(w http.ResponseWriter, r *http.Request) {
	s.writeModules(w, r, 10*time.Minute)
}
func (s *Server) handleModulesCheck(w http.ResponseWriter, r *http.Request) {
	s.writeModules(w, r, 3*time.Second)
}

func (s *Server) writeModules(w http.ResponseWriter, r *http.Request, maxAge time.Duration) {
	site, at, problem := s.askModules(r.Context(), maxAge)
	l, _ := s.license()
	now := time.Now()
	type row struct {
		catalogModule
		Installed string  `json:"installed"`
		Licensed  bool    `json:"licensed"`
		Paid      *string `json:"paid"` // until when; "" for good; null: not known
		Ends      string  `json:"ends"` // the last day it works, when that is near
		Update    bool    `json:"update"`
		Agreed    bool    `json:"agreed"` // to the terms as they are now
		Local     bool    `json:"local"`  // put in by root from the console
	}
	agreed := s.agreements()
	inst := installedModules()
	ends := s.moduleNotes().Ends
	list := []row{}
	add := func(m catalogModule) {
		x := row{catalogModule: m, Installed: inst[m.Name].Version, Licensed: l.allows(m.Name, now), Local: agent.LocalModule(m.Name)}
		if d, ok := site.Paid[m.Name]; ok {
			x.Paid = &d
		}
		if x.Licensed {
			x.Ends = ends[m.Name]
		}
		x.Agreed = m.Terms == nil || agreed[m.Name].Version == m.Terms.Version
		x.Update = x.Installed != "" && update.Newer(m.Version, x.Installed)
		list = append(list, x)
		delete(inst, m.Name)
	}
	for _, m := range site.Catalog {
		add(m)
	}
	// What is installed shows even when the site does not answer or no
	// longer sells it.
	for _, name := range slices.Sorted(maps.Keys(inst)) {
		add(catalogModule{Name: name, Title: inst[name].Title})
	}
	writeJSON(w, 200, map[string]any{
		"panel": s.panelID(), "modules": list, "moved": site.Moved, "checked_at": at.Unix(),
		"check_err": problem, "shop": update.ModulesURL() + "/account/modules",
		"auto": s.updateSettings().modules(),
	})
}

// handleModule installs or updates (POST) or removes (DELETE) a module in a task.
func (s *Server) handleModule(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	p := agent.ModuleParams{Name: r.PathValue("name"), Panel: s.panelID(), Remove: r.Method == http.MethodDelete}
	if !update.ValidModule(p.Name) || agent.LocalModule(p.Name) && !p.Remove {
		apiError(w, 404, "not_found")
		return
	}
	kind := "module.remove"
	if !p.Remove {
		var in struct {
			Terms string `json:"terms"` // the version agreed to just now
		}
		if r.ContentLength != 0 && !readJSON(w, r, &in) {
			return
		}
		var terms *moduleTerms
		kind = "module.install"
		site, _, problem := s.askModules(r.Context(), time.Minute)
		l, _ := s.license()
		if !l.allows(p.Name, time.Now()) {
			apiError(w, 402, "module_unpaid")
			return
		}
		for _, m := range site.Catalog {
			if m.Name == p.Name {
				p.Version, terms = m.Version, m.Terms
			}
		}
		if p.Version == "" {
			apiError(w, 502, "module_site", problem)
			return
		}
		if agreed := s.agreements(); terms != nil && agreed[p.Name].Version != terms.Version {
			if in.Terms != terms.Version {
				apiError(w, 409, "module_terms")
				return
			}
			agreed[p.Name] = agreement{terms.Version, u.Login, time.Now().Unix()}
			if err := s.setSetting(agreedKey, agreed); err != nil {
				apiError(w, 500, "internal")
				return
			}
			s.audit(r, u, "module.terms", p.Name, true, terms.Version)
		}
	}
	id, err := s.enqueue(kind, nil, u, p.Name, p)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, u, kind, p.Name, true, p.Version)
	writeJSON(w, 202, map[string]int64{"task_id": id})
}

func (s *Server) taskModule(ctx context.Context, kind, params string, logf func(string, ...any)) error {
	var p agent.ModuleParams
	if err := json.Unmarshal([]byte(params), &p); err != nil {
		return err
	}
	logf("%s %s %s", kind, p.Name, p.Version)
	if err := s.agent.CallTimeout(ctx, 15*time.Minute, "module", p, nil); err != nil {
		return err
	}
	s.forgetInModules(ctx)
	if kind == "module.install" && (p.Name == "analytics" || p.Name == "replay") {
		logf("getting the country list")
		s.updateGeo(ctx)
	}
	if kind == "module.remove" && p.Name == "shield" {
		if err := s.shieldOff(); err != nil {
			return err
		}
	}
	if p.Name == "antispam" {
		if err := s.antispamSync(ctx); err != nil {
			return err
		}
	}
	logf("done")
	return nil
}

// ---- requests to a module ----

var forgetMu sync.Mutex

// forgetInModules tells the modules which accounts were deleted, so that they
// erase what they keep of them. What is not confirmed stays in module_forget
// and is told again, from the janitor and after an install.
func (s *Server) forgetInModules(ctx context.Context) {
	forgetMu.Lock()
	defer forgetMu.Unlock()
	for _, m := range installedModules() {
		if !m.Clients && m.Name != "cluster" {
			continue // a version that keeps nothing of clients and does not know the request
		}
		for ctx.Err() == nil {
			var row, user, since int64
			err := s.db.QueryRow(`SELECT id, user_id, since FROM module_forget WHERE module = ? ORDER BY id LIMIT 1`, m.Name).Scan(&row, &user, &since)
			if errors.Is(err, sql.ErrNoRows) {
				break
			}
			if err == nil {
				err = tellModule(ctx, m.Name, user, since)
			}
			if err == nil {
				_, err = s.db.Exec(`DELETE FROM module_forget WHERE id = ?`, row)
			}
			if err != nil {
				s.log.Warn("module still keeps a deleted user", "module", m.Name, "user", user, "err", err)
				break
			}
		}
	}
}

func tellModule(ctx context.Context, name string, user, since int64) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "DELETE", fmt.Sprintf("http://module/users/%d?since=%d", user, since), nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Sova-User", "0")
	req.Header.Set("X-Sova-Role", "admin")
	resp, err := moduleTransport(name).RoundTrip(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		return errors.New(resp.Status)
	}
	return nil
}

func dialModule(name string) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", agent.ModuleSocket(name))
	}
}

var moduleTransports sync.Map // name -> *http.Transport

func moduleTransport(name string) *http.Transport {
	if t, ok := moduleTransports.Load(name); ok {
		return t.(*http.Transport)
	}
	t, _ := moduleTransports.LoadOrStore(name, &http.Transport{DialContext: dialModule(name), IdleConnTimeout: 30 * time.Second, DisableCompression: true})
	return t.(*http.Transport)
}

// handleModuleApp passes a request on to the module. It learns who asks and the
// license, and never sees the session.
func (s *Server) handleModuleApp(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !update.ValidModule(name) || (name == "analytics" || name == "speed" || name == "diskanalyzer" || name == "billingpro" || name == "shield" || name == "antispam") && r.Method != http.MethodGet && r.Method != http.MethodHead {
		apiError(w, 404, "not_found")
		return
	}
	l, text := s.license()
	if !l.allows(name, time.Now()) {
		apiError(w, 402, "module_unpaid")
		return
	}
	m, err := agent.ReadModule(filepath.Join(modulesDir, name))
	if err != nil {
		apiError(w, 404, "not_found")
		return
	}
	u := userFrom(r)
	if !s.mayUse(u, m) {
		apiError(w, 403, "forbidden")
		return
	}
	if (name == "shield" || name == "antispam") && (!strings.HasPrefix(r.PathValue("path"), "ui/") || strings.Contains(r.PathValue("path"), "..")) {
		apiError(w, 404, "not_found")
		return
	}
	// What is a site's goes through /api/sites/{id}/…, where the panel
	// checks whose the site is: here only the page and one's own key. A key is
	// not touched by an administrator signed in as its owner.
	if name == "replay" || name == "siteaudit" || name == "dbdoctor" {
		p := r.PathValue("path")
		own := p == "config" || p == "config/keys/anthropic" || p == "config/keys/openai" || p == "models"
		if strings.Contains(p, "..") || !own && !(strings.HasPrefix(p, "ui/") && r.Method == http.MethodGet) {
			apiError(w, 404, "not_found")
			return
		}
		if own && u.Impersonator != "" && (name != "replay" || r.Method != http.MethodGet) {
			apiError(w, 403, "forbidden")
			return
		}
	}
	s.proxyModule(w, r, u, name, "/"+r.PathValue("path"), text)
}

// proxyModule passes the request to the module's path, saying who asks.
func (s *Server) proxyModule(w http.ResponseWriter, r *http.Request, u *User, name, path, text string) {
	// An answer may be written for minutes as it is made.
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Time{})
	_ = rc.SetWriteDeadline(time.Now().Add(20 * time.Minute))
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	p := &httputil.ReverseProxy{
		Transport:     moduleTransport(name),
		FlushInterval: -1,
		ErrorLog:      slog.NewLogLogger(s.log.Handler(), slog.LevelDebug),
		Rewrite: func(pr *httputil.ProxyRequest) {
			h := http.Header{}
			for _, k := range []string{"Content-Type", "Accept"} {
				if v := pr.In.Header.Get(k); v != "" {
					h.Set(k, v)
				}
			}
			h.Set("X-Sova-User", strconv.FormatInt(u.ID, 10))
			h.Set("X-Sova-Role", u.Role)
			if !u.IsAdmin() && s.shopID(u.ID) > 0 && s.proEnabled() {
				h.Set("X-Sova-Reseller", "1")
			}
			// Ids are given out again after a user is deleted; this tells them apart.
			h.Set("X-Sova-Since", strconv.FormatInt(u.CreatedAt, 10))
			h.Set("X-Sova-Version", buildinfo.Version)
			h.Set("X-Sova-Panel", s.panelID())
			h.Set("X-Sova-License", text)
			// Which modules this server has: SOVA AI offers only their docs.
			mods := slices.Sorted(maps.Keys(installedModules()))
			h.Set("X-Sova-Modules", strings.Join(mods, ","))
			pr.Out.Header = h
			pr.Out.Host = "module"
			pr.Out.URL = &url.URL{Scheme: "http", Host: "module", Path: path, RawQuery: pr.In.URL.RawQuery}
		},
		ModifyResponse: func(resp *http.Response) error {
			if name == "cluster" && (r.Method == http.MethodPost || r.Method == http.MethodDelete) {
				// Keep the initiating administrator on record. Node operations
				// also have a separate entry on the affected panel.
				s.audit(r, u, "cluster.action", clip(path, 120), resp.StatusCode >= 200 && resp.StatusCode < 300, r.Method)
			}
			// The panel's own rules for the browser stay in force.
			h := http.Header{}
			for _, k := range []string{"Content-Type", "Content-Length"} {
				if v := resp.Header.Get(k); v != "" {
					h.Set(k, v)
				}
			}
			h.Set("X-Accel-Buffering", "no")
			resp.Header = h
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if r.Context().Err() == nil {
				s.log.Warn("module does not answer", "module", name, "err", err)
			}
			apiError(w, 502, "module_down")
		},
	}
	p.ServeHTTP(w, r)
}
