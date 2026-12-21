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
	"sync/atomic"
	"testing"
	"time"
)

func TestShield(t *testing.T) {
	s, _ := twoClients(t)
	pub, priv, _ := ed25519.GenerateKey(nil)
	key, dir := supportPublicKey, modulesDir
	supportPublicKey, modulesDir = base64.StdEncoding.EncodeToString(pub), t.TempDir()
	defer func() {
		supportPublicKey, modulesDir = key, dir
		clear(shieldTargets.m)
		clear(shieldTargets.skipped)
	}()
	folder := filepath.Join(modulesDir, "shield")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "module.json"), []byte(`{"name":"shield","version":"0.1.0"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.setSetting(licenseKey, signLicense(priv, s.panelID(), map[string]string{"shield": "2099-01-01"})); err != nil {
		t.Fatal(err)
	}
	type call struct {
		path string
		in   shieldRequest
	}
	calls := make(chan call, 100)
	var fail atomic.Bool
	module := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := call{path: r.Method + " " + r.URL.Path}
		_ = json.NewDecoder(r.Body).Decode(&c.in)
		calls <- c
		if fail.Load() {
			w.WriteHeader(500)
		} else if strings.HasPrefix(r.URL.Path, "/inspect/") {
			w.WriteHeader(204)
		} else {
			_, _ = w.Write([]byte(`{"days":[]}`))
		}
	}))
	defer module.Close()
	moduleTransports.Store("shield", &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return net.Dial("tcp", module.Listener.Addr().String())
	}})
	defer moduleTransports.Delete("shield")
	next := func() call {
		t.Helper()
		select {
		case c := <-calls:
			return c
		case <-time.After(5 * time.Second):
			t.Fatal("the module was not asked")
			return call{}
		}
	}
	s.must(t, "UPDATE sites SET status='active',enabled=1,mode='php_fpm',created_at=5")

	admin, anna := &User{ID: 1, Role: "admin"}, &User{ID: 7, Role: "user"}
	ask := func(h http.HandlerFunc, u *User, method, item, body string, want int) string {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, "/", strings.NewReader(body))
		r.SetPathValue("id", "1")
		r.SetPathValue("item", item)
		h(w, r.WithContext(context.WithValue(r.Context(), ctxUser, u)))
		if w.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %s", method, item, w.Code, want, w.Body)
		}
		return w.Body.String()
	}
	// The owner of the site is not let in, the module is the administrator's.
	ask(s.handleShield, anna, "GET", "", "", 403)
	ask(s.handleShieldSave, anna, "PUT", "", `{"enabled":true}`, 403)
	ask(s.shieldSite, anna, "DELETE", "", "", 403)

	copied := func(site string, r *http.Request) {
		t.Helper()
		r.Header.Set("X-Real-IP", "203.0.113.9")
		r.Header.Set("X-Sova-Site", "shield")
		r.Header.Set("X-Sova-Shield", site)
		r.Header.Set("X-Sova-Uri", "/a?b=1%27")
		r.Header.Set("X-Sova-Proto", "HTTP/2.0")
		w := httptest.NewRecorder()
		no := http.NotFoundHandler()
		viaNginx(no, no, no, http.HandlerFunc(s.handleShieldCopy)).ServeHTTP(w, r)
		if w.Code != 204 {
			t.Fatal(w.Code)
		}
	}
	// Not on yet: nothing goes to the module.
	copied("1", httptest.NewRequest("GET", "/shield", nil))
	copied("x", httptest.NewRequest("GET", "/shield", nil))
	if len(calls) != 0 {
		t.Fatal("a site that is not watched is looked at")
	}
	ask(s.handleShieldSave, admin, "PUT", "", `{}`, 400)
	ask(s.handleShieldSave, admin, "PUT", "", `{"enabled":true}`, 202)
	spec, err := s.siteSpec(1)
	if err != nil || !spec.Shield {
		t.Fatal(spec, err)
	}
	clear(shieldTargets.m)

	r := httptest.NewRequest("POST", "http://anna.com/shield", strings.NewReader(strings.Repeat("a", shieldBody+10)))
	r.Header.Set("Cookie", "a=b")
	r.Header.Set("X-Forwarded-For", "1.1.1.1")
	copied("1", r)
	c := next()
	if c.path != "POST /inspect/1-5" || c.in.Method != "POST" || c.in.URI != "/a?b=1%27" || c.in.Proto != "HTTP/2.0" || c.in.Host != "anna.com" ||
		c.in.IP != "203.0.113.9" || len(c.in.Body) != shieldBody || !c.in.Cut {
		t.Fatalf("%+v", c)
	}
	got := map[string]string{}
	for _, h := range c.in.Header {
		got[h[0]] = h[1]
	}
	if len(got) != 2 || got["Cookie"] != "a=b" || got["X-Forwarded-For"] != "1.1.1.1" {
		t.Fatal(got)
	}

	// A module that fails, or too much at once: the visitor's side is answered
	// all the same, and the next copy says how many were missed.
	fail.Store(true)
	copied("1", httptest.NewRequest("GET", "/shield", nil))
	next()
	for i := 0; len(shieldSlots) > 0 && i < 500; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if len(shieldSlots) > 0 {
		t.Fatal("a slot is not given back")
	}
	fail.Store(false)
	for range cap(shieldSlots) {
		shieldSlots <- struct{}{}
	}
	copied("1", httptest.NewRequest("GET", "/shield", nil))
	for range cap(shieldSlots) {
		<-shieldSlots
	}
	copied("1", httptest.NewRequest("GET", "/shield", nil))
	if c = next(); c.in.Skipped != 2 {
		t.Fatalf("%+v", c)
	}

	s.must(t, "UPDATE sites SET status='active'")
	if out := ask(s.handleShield, admin, "GET", "", "", 200); !strings.Contains(out, `"enabled":true`) || !strings.Contains(out, `"days":[]`) {
		t.Fatal(out)
	}
	next()
	ask(s.shieldSite, admin, "POST", "../x", "", 404)
	ask(s.shieldSite, admin, "POST", "ABC", "", 200)
	if c = next(); c.path != "POST /site/1-5/events/ABC/allow" {
		t.Fatal(c.path)
	}
	ask(s.shieldSite, admin, "DELETE", "ABC", "", 200)
	if c = next(); c.path != "DELETE /site/1-5/excepts/ABC" {
		t.Fatal(c.path)
	}
	ask(s.shieldSite, admin, "DELETE", "", "", 200)
	if c = next(); c.path != "DELETE /site/1-5/events" {
		t.Fatal(c.path)
	}
	// Only the page is reached past the site check.
	for path, want := range map[string]int{"site/1-5": 404, "ui/../site/1-5": 404, "inspect/1-5": 404, "ui/main.js": 200} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/", nil)
		r.SetPathValue("name", "shield")
		r.SetPathValue("path", path)
		s.handleModuleApp(w, r.WithContext(context.WithValue(r.Context(), ctxUser, admin)))
		if w.Code != want {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
	s.must(t, "UPDATE sites SET mode='static',shield=0 WHERE id=1")
	ask(s.handleShieldSave, admin, "PUT", "", `{"enabled":true}`, 400)

	// Without the module nothing is copied any more. A site in the trash keeps
	// its place: its task finds nothing to do.
	s.must(t, "DELETE FROM tasks")
	s.must(t, "UPDATE sites SET shield=1 WHERE id=2")
	if err := s.taskModule(context.Background(), "module.remove", `{"name":"shield","remove":true}`, t.Logf); err != nil {
		t.Fatal(err)
	}
	var on, queued int
	_ = s.db.QueryRow("SELECT (SELECT COUNT(*) FROM sites WHERE shield=1), (SELECT COUNT(*) FROM tasks WHERE kind='site.apply' AND site_id=2)").Scan(&on, &queued)
	if on != 0 || queued != 1 {
		t.Fatal(on, queued)
	}
}
