package panel

import (
	"context"
	"io"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"sova/internal/auth"
)

func TestTokenRights(t *testing.T) {
	s := testServer(t, `INSERT INTO users (id, login, role, password_hash) VALUES (1, 'root', 'admin', 'x')`,
		`INSERT INTO sysusers (id, name) VALUES (1, 'shop')`,
		`INSERT INTO sites (id, domain, sysuser_id, doc_root) VALUES (5, 'a.test', 1, 'a.test')`,
		`INSERT INTO mail_domains (id, name) VALUES (1, 'a.test')`,
		`INSERT INTO mail_boxes (id, domain_id, local, password_hash, quota_mb, enabled, forward, keep_copy, note) VALUES (3, 1, 'info', 'old', 500, 1, 'x@b.test,y@b.test', 1, 'n')`,
		`INSERT INTO api_tokens (user_id, name, token_hash, prefix) VALUES (1, 'all', '`+auth.HashToken("sova_all")+`', 'p')`,
		`INSERT INTO api_tokens (user_id, name, token_hash, prefix, read_only) VALUES (1, 'read', '`+auth.HashToken("sova_read")+`', 'p', 1)`,
		`INSERT INTO api_tokens (user_id, name, token_hash, prefix, sections) VALUES (1, 'some', '`+auth.HashToken("sova_some")+`', 'p', 'clients sites')`,
		`INSERT INTO api_tokens (user_id, name, token_hash, prefix, sections, read_only) VALUES (1, 'mail', '`+auth.HashToken("sova_mail")+`', 'p', 'mail', 1)`,
		`INSERT INTO api_tokens (user_id, name, token_hash, prefix, sections) VALUES (1, 'post', '`+auth.HashToken("sova_post")+`', 'p', 'mail'), (1, 'clients', '`+auth.HashToken("sova_clients")+`', 'p', 'clients')`,
		`INSERT INTO tasks (kind, target) VALUES ('site.apply', 'T-site'), ('db.install', 'T-db'), ('dbimport.run', 'T-import'), ('virus.scan', 'T-virus')`)
	s.tokenLimit = auth.NewLimiter(20, time.Minute)
	h := s.routes()
	do := func(token, method, path, body string) (int, string) {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer sova_"+token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		b, _ := io.ReadAll(w.Result().Body)
		return w.Code, string(b)
	}
	for _, c := range []struct{ token, method, path, body, lacks string }{
		{"all", "GET", "/api/virus", "", ""},
		{"all", "DELETE", "/api/sites/9?db=1", "", ""},
		{"read", "GET", "/api/users", "", ""},
		{"read", "GET", "/api/virus", "", ""},
		{"read", "POST", "/api/users", "{}", "read_only"},
		{"read", "PATCH", "/api/sites/5", "{}", "read_only"},
		{"read", "DELETE", "/api/sites/5", "", "read_only"},
		{"some", "GET", "/api/sites", "", ""},
		{"some", "GET", "/api/tasks", "", ""},
		{"some", "GET", "/api/databases", "", "databases"},
		{"some", "GET", "/api/virus", "", "all"},
		{"some", "POST", "/api/docker/containers/x/exec", "{}", "all"},
		{"some", "DELETE", "/api/sites/9", "", ""},
		{"some", "DELETE", "/api/sites/5?db=1", "", "databases"},
		{"some", "DELETE", "/api/sites/5?zone=1", "", "dns"},
		{"some", "DELETE", "/api/sites/5?mail=1", "", "mail"},
		{"some", "DELETE", "/api/users/9?sites=1&files=1", "", ""},
		{"some", "DELETE", "/api/users/9?db=1", "", "databases"},
		{"some", "POST", "/api/sites", `{"domain":"b.test","dns":true}`, "dns"},
		{"some", "POST", "/api/sites/5/access", `{"databases":true}`, "databases"},
		{"mail", "GET", "/api/mail/domains/1", "", ""},
		{"mail", "PATCH", "/api/mail/boxes/3", "{}", "read_only"},
		{"mail", "GET", "/api/users", "", "clients"},
		{"post", "POST", "/api/mail/domains/1/dns", "", "dns"},
		{"post", "POST", "/api/mail/domains/1/cloudflare/dns", "{}", "dns"},
		{"post", "GET", "/api/mail/domains/1", "", ""},
		{"clients", "DELETE", "/api/sysusers/9?home=1", "", "sites"},
	} {
		code, out := do(c.token, c.method, c.path, c.body)
		refused := code == 403 && strings.Contains(out, "token_forbidden")
		if refused != (c.lacks != "") || refused && !strings.Contains(out, `"`+c.lacks+`"`) {
			t.Errorf("%s %s %s: %d %s", c.token, c.method, c.path, code, out)
		}
	}
	if _, out := do("some", "GET", "/api/tasks", ""); !strings.Contains(out, "T-site") || strings.Contains(out, "T-db") || strings.Contains(out, "T-import") || strings.Contains(out, "T-virus") {
		t.Error("tasks of a limited token:", out)
	}
	if _, out := do("read", "GET", "/api/tasks", ""); !strings.Contains(out, "T-virus") {
		t.Error("tasks of a token for all sections:", out)
	}
	// Never a way to more rights.
	if code, _ := do("all", "POST", "/api/tokens", `{"name":"x"}`); code != 403 {
		t.Error("a token made a token", code)
	}
	var on int
	if s.db.QueryRow(`SELECT enabled FROM mail_boxes WHERE id = 3`).Scan(&on); on != 1 {
		t.Error("a read only token changed a mailbox")
	}
}

// A password alone, as a program sends it, changes the password alone.
func TestMailBoxPartialUpdate(t *testing.T) {
	s := testServer(t, `INSERT INTO mail_domains (id, name) VALUES (1, 'a.test')`,
		`INSERT INTO mail_boxes (id, domain_id, local, password_hash, quota_mb, enabled, forward, keep_copy, auto_subject, auto_body, note) VALUES (3, 1, 'info', 'old', 500, 1, 'x@b.test,y@b.test', 1, 'S', 'B', 'n')`)
	patch := func(body string) string {
		r := httptest.NewRequest("PATCH", "/", strings.NewReader(body))
		r.SetPathValue("bid", "3")
		w := httptest.NewRecorder()
		s.handleMailBoxUpdate(w, r.WithContext(context.WithValue(r.Context(), ctxUser, &User{ID: 1, Role: "admin"})))
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body)
		}
		var row string
		if err := s.db.QueryRow(`SELECT quota_mb||'|'||enabled||'|'||forward||'|'||keep_copy||'|'||auto_subject||'|'||auto_body||'|'||note||'|'||(password_hash='old') FROM mail_boxes WHERE id=3`).Scan(&row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	for _, c := range [][2]string{
		{`{"password":"long-enough-1"}`, "500|1|x@b.test,y@b.test|1|S|B|n|0"},
		{`{"quota_mb":0,"enabled":false}`, "0|0|x@b.test,y@b.test|1|S|B|n|0"},
		{`{"forward":["z@b.test"]}`, "0|0|z@b.test|1|S|B|n|0"},
		{`{"forward":[],"auto_subject":"","auto_body":"","note":""}`, "0|0||1||||0"},
	} {
		if got := patch(c[0]); got != c[1] {
			t.Errorf("%s: %s, want %s", c[0], got, c[1])
		}
	}
}

// A section nobody can choose, or a first word no route has, is a typing error.
func TestTokenSectionsAreRoutes(t *testing.T) {
	src, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for first, section := range tokenSections {
		have[section] = true
		if !regexp.MustCompile(`"[A-Z]+ /api/` + first + `[/"]`).Match(src) {
			t.Error("no route starts with", first)
		}
	}
	for _, n := range tokenSectionNames {
		if !have[n] {
			t.Error("nothing is in", n)
		}
		delete(have, n)
	}
	if len(have) > 0 {
		t.Error("not offered:", have)
	}
}
