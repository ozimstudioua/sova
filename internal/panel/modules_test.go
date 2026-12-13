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
	if a := s.activeModules(); len(a) != 1 || a[0].Name != "ai" {
		t.Fatal("active", a)
	}

	// An answer without a license (another address, an error) keeps the one in place.
	answer.License, answer.Moved = "", true
	s.askModules(context.Background(), 0)
	if l, _ := s.license(); !l.allows("ai", time.Now()) {
		t.Fatal("license lost")
	}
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
	mod := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		w.Header().Set("Set-Cookie", "sova_session=x")
		w.Header().Set("Content-Security-Policy", "script-src *")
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
		r = r.WithContext(context.WithValue(r.Context(), ctxUser, &User{ID: 7, Role: "admin"}))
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
	if got.URL.Path != "/chat" || got.Header.Get("Cookie") != "" || got.Header.Get("Authorization") != "" || got.Header.Get("X-Sova-User") != "7" || got.Header.Get("X-Sova-License") == "" {
		t.Fatal("request", got.URL, got.Header)
	}
}
