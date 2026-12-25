package panel

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestSiteAuditKeysAndAnalysis(t *testing.T) {
	s, _ := twoClients(t)
	pub, priv, _ := ed25519.GenerateKey(nil)
	key, dir := supportPublicKey, modulesDir
	supportPublicKey, modulesDir = base64.StdEncoding.EncodeToString(pub), t.TempDir()
	defer func() { supportPublicKey, modulesDir = key, dir }()
	grants := map[string]string{}
	for _, name := range []string{"siteaudit", "ai", "replay", "dbdoctor"} {
		grants[name] = "2099-01-01"
		folder := filepath.Join(modulesDir, name)
		if err := os.Mkdir(folder, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, "module.json"), []byte(`{"name":"`+name+`","version":"0.2.19","clients":true}`), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.setSetting(licenseKey, signLicense(priv, s.panelID(), grants)); err != nil {
		t.Fatal(err)
	}
	s.must(t, "UPDATE users SET siteaudit='on' WHERE id=7")
	account, err := scanUser(s.db.QueryRow("SELECT " + userCols + " FROM users WHERE id=7"))
	if err != nil {
		t.Fatal(err)
	}
	anna := *account
	anna.AI, anna.Replay, anna.SiteAudit, anna.DBDoctor = "off", "on", "on", "on"
	var analyzed atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Sova-User") != "7" || r.Header.Get("X-Sova-Since") == "" {
			t.Error("wrong identity")
		}
		body, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/export-key":
			if r.Header.Get("X-Sova-Internal") != "1" {
				t.Error("not internal")
			}
			io.WriteString(w, `{"provider":"openai","model":"gpt-5","key":"sk-test-1234567"}`)
		case "/config":
			if r.Method != "PUT" || !strings.Contains(string(body), "sk-test-1234567") {
				t.Error("wrong import")
			}
			io.WriteString(w, `{"provider":"openai","model":"gpt-5","keys":{"openai":true},"ready":true,"key":"sk-test-1234567"}`)
		case "/analyze":
			text := string(body)
			if r.Header.Get("X-Sova-Internal") != "1" || strings.Contains(text, "PRIVATE") || !strings.Contains(text, "[[P1]]") || !strings.Contains(text, `"Errors":1`) || !strings.Contains(text, "duplicate_title") {
				t.Error(text)
			}
			if analyzed.Add(1) == 2 {
				if _, err := s.db.Exec("UPDATE site_audits SET revision='new',analysis=NULL"); err != nil {
					t.Error(err)
				}
			}
			io.WriteString(w, `{"text":"Check [[P1]]","model":"gpt-5","key":"sk-test-1234567"}`)
		default:
			t.Error(r.URL.Path)
		}
	}))
	defer server.Close()
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", server.Listener.Addr().String())
	}}
	defer tr.CloseIdleConnections()
	for name := range grants {
		moduleTransports.Store(name, tr)
		defer moduleTransports.Delete(name)
	}
	module := "siteaudit"
	ask := func(h http.HandlerFunc, method, path, body string, want int, match string) {
		t.Helper()
		r := httptest.NewRequest(method, "/", strings.NewReader(body))
		r.SetPathValue("name", module)
		r.SetPathValue("path", path)
		r.SetPathValue("id", "1")
		w := httptest.NewRecorder()
		h(w, r.WithContext(context.WithValue(r.Context(), ctxUser, &anna)))
		if w.Code != want || strings.Contains(w.Body.String(), "sk-test") || !strings.Contains(w.Body.String(), match) {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
		}
	}
	borrow := s.borrowKey("siteaudit")
	ask(borrow, "GET", "", "", 200, `"available":false`)
	ask(borrow, "POST", "", "", 409, "not_found")
	anna.AI = "on"
	ask(borrow, "GET", "", "", 200, `"available":true`)
	ask(borrow, "POST", "", "", 200, `"ready":true`)
	ask(s.borrowKey("replay"), "POST", "", "", 200, `"ready":true`)
	for _, module = range []string{"dbdoctor", "siteaudit"} {
		for _, path := range []string{"report", "analyze", "users/7", "ui/../analyze"} {
			ask(s.handleModuleApp, "POST", path, "", 404, "not_found")
		}
		w := httptest.NewRecorder()
		r := httptest.NewRequest("PUT", "/", strings.NewReader(`{"key":"sk-test-1234567"}`))
		r.SetPathValue("name", module)
		r.SetPathValue("path", "config")
		if s.handleModuleApp(w, r.WithContext(context.WithValue(r.Context(), ctxUser, &anna))); w.Code != 200 {
			t.Fatalf("%s: one's own key is not saved: %d", module, w.Code)
		}
		anna.Impersonator = "admin"
		ask(s.handleModuleApp, "PUT", "config", "", 403, "forbidden")
		anna.Impersonator = ""
	}
	anna.Impersonator = "admin"
	ask(borrow, "GET", "", "", 200, `"available":false`)
	ask(s.handleAuditAnalyze, "POST", "", "", 403, "forbidden")
	anna.Impersonator = ""
	const report = `{"Pages":[{"Path":"/PRIVATE","Title":"PRIVATE"}],"Issues":[{"Code":"duplicate_title","Path":"/PRIVATE","Detail":"/PRIVATE-2","Source":"/PRIVATE-3"}],"Browser":{"Views":[{"Shot":"PRIVATE","Errors":["PRIVATE"]}]},"Previous":[{"Shot":"PRIVATE"}]}`
	s.must(t, `INSERT INTO site_audits (site_id,user_id,options,report,checked,revision) VALUES (1,7,'{}',?,1,'current')`, report)
	ask(s.handleAuditAnalyze, "POST", "", `{"Revision":"old"}`, 409, "audit_changed")
	ask(s.handleAuditAnalyze, "POST", "", `{"Revision":"current","Lang":"uk"}`, 200, "Check /PRIVATE")
	state, err := s.lastAudit(1, 7)
	if err != nil || state.Analysis == nil || state.Analysis.Text != "Check /PRIVATE" {
		t.Fatal(state, err)
	}
	ask(s.handleAuditAnalyze, "POST", "", `{"Revision":"current"}`, 409, "audit_changed")
	state, err = s.lastAudit(1, 7)
	if err != nil || state.Analysis != nil || analyzed.Load() != 2 {
		t.Fatal("stale result persisted")
	}
	s.must(t, "DELETE FROM users WHERE id=8")
	s.want(t, 1, "SELECT COUNT(*) FROM module_forget WHERE module='siteaudit' AND user_id=8")
}
