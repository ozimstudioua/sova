package panel

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sova/internal/agent"
)

func signLicense(priv ed25519.PrivateKey, panel string, mods map[string]string) string {
	b, _ := json.Marshal(license{Panel: panel, Until: "2099-01-01", Modules: mods})
	head := licensePrefix + base64.RawURLEncoding.EncodeToString(b)
	return head + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(priv, []byte(head)))
}

func TestModules(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	_, other, _ := ed25519.GenerateKey(nil)
	wasKey, wasDir := supportPublicKey, modulesDir
	supportPublicKey, modulesDir = base64.StdEncoding.EncodeToString(pub), t.TempDir()
	defer func() { supportPublicKey, modulesDir = wasKey, wasDir }()
	modulesCache.at = time.Time{}

	s := testServer(t)
	id := s.panelID()
	day := func(n int) string { return time.Now().UTC().AddDate(0, 0, n).Format("2006-01-02") }
	good := signLicense(priv, id, map[string]string{"ai": day(5), "old": day(-3)})

	for _, bad := range []string{"", "junk", signLicense(other, id, map[string]string{"ai": day(5)}), signLicense(priv, "AAAA-AAAA-AAAA-AAAA", nil), strings.Replace(good, "SOVAL1", "SOVA1", 1)} {
		if _, ok := readLicense(bad, id); ok {
			t.Fatalf("accepted %q", bad)
		}
	}

	answer := siteModules{License: good, Catalog: []catalogModule{{Name: "ai", Version: "0.2.0"}}}
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("panel") != id {
			w.WriteHeader(400)
			return
		}
		_ = json.NewEncoder(w).Encode(answer)
	}))
	t.Setenv("SOVA_MODULES_URL", site.URL)
	if _, _, problem := s.askModules(context.Background(), 0); problem != "" {
		t.Fatal(problem)
	}
	l, _ := s.license()
	if !l.allows("ai", time.Now()) || l.allows("old", time.Now()) || l.allows("x", time.Now()) {
		t.Fatal("wrong modules", l)
	}

	// Installed and paid: active. Installed only: not.
	for _, n := range []string{"ai", "old"} {
		_ = os.MkdirAll(filepath.Join(modulesDir, n), 0o755)
		_ = os.WriteFile(filepath.Join(modulesDir, n, "module.json"), []byte(`{"name":"`+n+`","version":"0.1.0"}`), 0o644)
	}
	if a := s.activeModules(&User{Role: "admin"}); len(a) != 1 || a[0].Name != "ai" {
		t.Fatal("active", a)
	}

	// The menu counts the paid one only: "old" has no license.
	answer.Catalog = append(answer.Catalog, catalogModule{Name: "old", Version: "0.2.0"}, catalogModule{Name: "new", Version: "0.2.0"})
	s.askModules(context.Background(), 0)
	if n := s.moduleUpdates(); n != 1 {
		t.Fatal("updates", n)
	}

	// What has stopped and what soon will is an issue, titled as on the site.
	answer.Catalog = []catalogModule{{Name: "ai", Title: map[string]string{"uk": "SOVA AI"}, Version: "0.2.0"}}
	answer.Ends = map[string]string{"ai": day(5), "gone": day(1), "bad": "soon"}
	s.askModules(context.Background(), 0)
	if i := s.moduleIssues(); len(i) != 2 || i[0] != (Issue{"warning", "module_ends", "SOVA AI", day(5)}) || i[1] != (Issue{"warning", "module_off", "old", ""}) {
		t.Fatal("issues", i)
	}
	answer.Ends = nil // renewed
	s.askModules(context.Background(), 0)
	if i := s.moduleIssues(); len(i) != 1 || i[0].Code != "module_off" {
		t.Fatal("issues", i)
	}

	// An answer without a license (another address, an error) keeps the one in place.
	answer.License, answer.Moved = "", true
	s.askModules(context.Background(), 0)
	if l, _ := s.license(); !l.allows("ai", time.Now()) {
		t.Fatal("license lost")
	}
	// A private offer reaches the Modules page with its own label. A signed
	// empty response, unlike a failed check, revokes even the last preview.
	answer = siteModules{License: good, Catalog: []catalogModule{{Name: "ai", Preview: true}}}
	w := httptest.NewRecorder()
	s.writeModules(w, httptest.NewRequest("GET", "/api/modules", nil), 0)
	var page struct {
		Modules []struct {
			Name     string
			Licensed bool
			Preview  bool
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || len(page.Modules) != 2 || page.Modules[0].Name != "ai" || !page.Modules[0].Licensed || !page.Modules[0].Preview {
		t.Fatalf("preview on Modules page: %s", w.Body)
	}
	answer = siteModules{License: signLicense(priv, id, map[string]string{})}
	s.askModules(context.Background(), 0)
	if l, _ := s.license(); l.allows("ai", time.Now()) {
		t.Fatal("withdrawn preview still licensed")
	}
	answer = siteModules{License: good}
	s.askModules(context.Background(), 0)
	site.Close()
	if _, _, problem := s.askModules(context.Background(), 0); problem == "" {
		t.Fatal("no error from a site that is gone")
	}
	if l, _ := s.license(); !l.allows("ai", time.Now()) {
		t.Fatal("license lost with the site")
	}
}

// A module goes in only after its terms are agreed to, and again when they change.
func TestModuleTerms(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	wasKey, wasDir := supportPublicKey, modulesDir
	supportPublicKey, modulesDir = base64.StdEncoding.EncodeToString(pub), t.TempDir()
	defer func() { supportPublicKey, modulesDir = wasKey, wasDir }()
	s := testServer(t)
	_ = s.setSetting(licenseKey, signLicense(priv, s.panelID(), map[string]string{"ai": time.Now().AddDate(0, 0, 3).Format("2006-01-02")}))
	m := catalogModule{Name: "ai", Version: "0.2.0", Terms: &moduleTerms{Version: "1"}}
	site := func() {
		modulesCache.Lock()
		modulesCache.site, modulesCache.at, modulesCache.err = siteModules{Catalog: []catalogModule{m}}, time.Now(), ""
		modulesCache.Unlock()
	}
	defer func() { modulesCache.at = time.Time{} }()
	_, _ = s.db.Exec(`INSERT INTO users (id, login, role, password_hash) VALUES (7, 'boss', 'admin', 'x')`)
	ask := func(body string) int {
		r := httptest.NewRequest("POST", "/api/modules/ai", strings.NewReader(body))
		r.SetPathValue("name", "ai")
		r = r.WithContext(context.WithValue(r.Context(), ctxUser, &User{ID: 7, Login: "boss", Role: "admin"}))
		w := httptest.NewRecorder()
		s.handleModule(w, r)
		return w.Code
	}
	for _, step := range []struct {
		terms, body string
		want        int
	}{
		{"1", "", 409}, {"1", `{"terms":"0"}`, 409}, {"1", `{"terms":"1"}`, 202}, {"1", "", 202},
		{"2", "", 409}, {"2", `{"terms":"1"}`, 409}, {"2", `{"terms":"2"}`, 202},
	} {
		m.Terms = &moduleTerms{Version: step.terms}
		site()
		if got := ask(step.body); got != step.want {
			t.Fatalf("%+v: %d", step, got)
		}
	}
	if a := s.agreements()["ai"]; a.Version != "2" || a.Login != "boss" || a.At == 0 {
		t.Fatal(a)
	}
	m.Terms = nil // a site without terms asks for nothing
	site()
	if got := ask(""); got != 202 {
		t.Fatal(got)
	}
}

func TestModuleProxy(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	wasKey, wasDir := supportPublicKey, modulesDir
	supportPublicKey, modulesDir = base64.StdEncoding.EncodeToString(pub), t.TempDir()
	defer func() { supportPublicKey, modulesDir = wasKey, wasDir }()

	s := testServer(t)
	sock := filepath.Join(t.TempDir(), "m.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var got *http.Request
	status := 200
	mod := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		w.Header().Set("Set-Cookie", "sova_session=x")
		w.Header().Set("Content-Security-Policy", "script-src *")
		w.WriteHeader(status)
		_, _ = w.Write([]byte("hi"))
	})}
	go mod.Serve(ln)
	defer mod.Close()
	moduleTransports.Store("ai", &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}})
	defer moduleTransports.Delete("ai")

	ask := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/modules/ai/app/chat?x=1", strings.NewReader("{}"))
		r.Header.Set("Cookie", "sova_session=secret")
		r.Header.Set("Authorization", "Bearer sova_secret")
		r.SetPathValue("name", "ai")
		r.SetPathValue("path", "chat")
		r = r.WithContext(context.WithValue(r.Context(), ctxUser, &User{ID: 7, Role: "admin", CreatedAt: 99}))
		w := httptest.NewRecorder()
		s.handleModuleApp(w, r)
		return w
	}
	if w := ask(); w.Code != 402 || got != nil {
		t.Fatal("unpaid module answered", w.Code)
	}
	_ = s.setSetting(licenseKey, signLicense(priv, s.panelID(), map[string]string{"ai": time.Now().AddDate(0, 0, 3).Format("2006-01-02")}))
	if w := ask(); w.Code != 404 {
		t.Fatal("not installed", w.Code)
	}
	_ = os.MkdirAll(filepath.Join(modulesDir, "ai"), 0o755)
	_ = os.WriteFile(filepath.Join(modulesDir, "ai", "module.json"), []byte(`{"name":"ai","version":"0.1.0"}`), 0o644)
	w := ask()
	if w.Code != 200 || w.Body.String() != "hi" || w.Header().Get("Set-Cookie") != "" || w.Header().Get("Content-Security-Policy") != "" {
		t.Fatal(w.Code, w.Body, w.Header())
	}
	if got.URL.Path != "/chat" || got.Header.Get("Cookie") != "" || got.Header.Get("Authorization") != "" || got.Header.Get("X-Sova-User") != "7" || got.Header.Get("X-Sova-Role") != "admin" || got.Header.Get("X-Sova-Since") != "99" || got.Header.Get("X-Sova-License") == "" {
		t.Fatal("request", got.URL, got.Header)
	}

	// A module that keeps things of clients is told of deleted accounts, paid or
	// not, until it confirms; an account that stays because the deletion was
	// undone is not.
	_ = s.setSetting(licenseKey, "")
	s.must(t, `INSERT INTO users (id, login, role, password_hash, created_at) VALUES (12, 'a', 'user', 'x', 500), (13, 'b', 'user', 'x', 600)`)
	tx, _ := s.db.Begin()
	_, _ = tx.Exec(`DELETE FROM users WHERE id = 13`)
	_ = tx.Rollback()
	s.must(t, `DELETE FROM users WHERE id = 12`)
	left := func() (n int) {
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM module_forget WHERE module='ai'`).Scan(&n)
		return
	}
	got = nil
	if s.forgetInModules(context.Background()); got != nil || left() != 1 {
		t.Fatal("a module without clients was asked", left())
	}
	_ = os.WriteFile(filepath.Join(modulesDir, "ai", "module.json"), []byte(`{"name":"ai","version":"0.1.0","clients":true}`), 0o644)
	status = 500
	if s.forgetInModules(context.Background()); got == nil || left() != 1 {
		t.Fatal("not kept for another try", left())
	}
	status = 200
	if s.forgetInModules(context.Background()); left() != 0 || got.Method != "DELETE" || got.URL.String() != "/users/12?since=500" || got.Header.Get("X-Sova-Role") != "admin" {
		t.Fatal("not told of a deleted user", left(), got.Method, got.URL)
	}
}

// Clients get to SOVA AI by their plan or by name, never to a module that does
// not tell them apart, and nobody gets to it in their place.
func TestModuleClients(t *testing.T) {
	s := testServer(t)
	s.must(t, `INSERT INTO hosting_plans (id, name, ai) VALUES (1, 'with', 1), (2, 'without', 0)`)
	s.must(t, `INSERT INTO users (id, login, role, password_hash, plan_id, ai) VALUES (11, 'a', 'user', 'x', 1, ''), (12, 'b', 'user', 'x', 2, ''), (13, 'c', 'user', 'x', 1, 'off'), (14, 'd', 'user', 'x', NULL, 'on'), (15, 'e', 'user', 'x', NULL, '')`)
	ai := agent.ModuleInfo{Name: "ai", Clients: true}
	for id, want := range map[int64]bool{11: true, 12: false, 13: false, 14: true, 15: false} {
		u, err := scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE id = ?`, id))
		if err != nil {
			t.Fatal(err)
		}
		if got := s.mayUse(u, ai); got != want {
			t.Errorf("user %d: %v", id, got)
		}
		if s.mayUse(u, agent.ModuleInfo{Name: "ai"}) || s.mayUse(u, agent.ModuleInfo{Name: "other", Clients: true}) {
			t.Error("a module without clients is open to", id)
		}
		u.Impersonator = "boss"
		if s.mayUse(u, ai) {
			t.Error("an administrator gets in as", id)
		}
	}
	if !s.mayUse(&User{Role: "admin"}, agent.ModuleInfo{Name: "other"}) {
		t.Error("an administrator is kept out")
	}
}

func TestWatchOfficial(t *testing.T) {
	s := testServer(t)
	s.must(t, `INSERT INTO sysusers (id, name) VALUES (5, 'own')`)
	fresh, err := s.recordHits(5, []agent.FileHit{{Path: "www/a/wp-login.php", Kind: "php", Change: "modified", Official: "WordPress 7.2"}, {Path: "www/a/x.php", Kind: "php", Change: "new"}}, nil)
	if err != nil || len(fresh) != 1 || fresh[0].Path != "www/a/x.php" {
		t.Fatal(fresh, err)
	}
	var by string
	_ = s.db.QueryRow(`SELECT seen_by FROM file_events WHERE seen = 1`).Scan(&by)
	if by != "official:WordPress 7.2" {
		t.Fatal(by)
	}
}

// Modules follow the panel's automatic updates until either is chosen; from
// then on each keeps its own.
func TestModuleAutoUpdate(t *testing.T) {
	s := testServer(t, `INSERT INTO users (id, login, role, password_hash) VALUES (7, 'boss', 'admin', 'x')`)
	put := func(body string) UpdateSettings {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("PUT", "/", strings.NewReader(body))
		s.handleUpdateSettings(w, r.WithContext(context.WithValue(r.Context(), ctxUser, &User{ID: 7, Login: "boss", Role: "admin"})))
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body)
		}
		return s.updateSettings()
	}
	_ = s.setSetting("update", map[string]bool{"auto": true}) // as older versions saved it
	if !s.updateSettings().modules() {
		t.Error("an old setting no longer updates modules")
	}
	if st := put(`{"auto":false}`); st.Auto || !st.modules() {
		t.Errorf("the panel's switch moved the modules': %+v", st)
	}
	if st := put(`{"modules":false}`); st.Auto || st.modules() {
		t.Errorf("modules off: %+v", st)
	}
	if st := put(`{"auto":true}`); !st.Auto || st.modules() {
		t.Errorf("panel on: %+v", st)
	}
}
