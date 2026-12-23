package panel

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"sova/internal/auth"
	"sova/internal/fsop"
)

// shareServer: olena (7) has a.com and b.com of one owner, other (8) c.com.
func shareServer(t *testing.T) (*Server, *fakeAgent, http.Handler) {
	s := testServer(t,
		`INSERT INTO users (id, login, role, password_hash) VALUES (1, 'root', 'admin', 'x'), (7, 'olena', 'user', 'x'), (8, 'other', 'user', 'x')`,
		`INSERT INTO sysusers (id, name, panel_user_id) VALUES (70, 'olena', 7), (80, 'other', 8)`,
		`INSERT INTO sites (id, domain, sysuser_id, doc_root, mode, status) VALUES (1, 'a.com', 70, 'a.com/public', 'php_fpm', 'active'),
			(2, 'b.com', 70, 'b.com', 'php_fpm', 'active'), (3, 'c.com', 80, 'c.com', 'php_fpm', 'active')`,
		`INSERT INTO databases (id, engine, name, user_id, site_id) VALUES (10, 'mysql', 'adb', 7, 1), (11, 'mysql', 'bdb', 7, 2), (12, 'mysql', 'free', 7, NULL)`,
		`INSERT INTO db_users (database_id, engine, name) VALUES (10, 'mysql', 'adb'), (11, 'mysql', 'bdb')`)
	s.inviteLimit = auth.NewLimiter(20, time.Hour)
	s.ipLimit, s.loginLimit = auth.NewLimiter(50, time.Hour), auth.NewLimiter(50, time.Hour)
	return s, withAgent(t, s), s.routes()
}

type browser struct {
	t        *testing.T
	h        http.Handler
	c, admin *http.Cookie
}

func (b *browser) do(method, path, body string) (int, map[string]any) {
	b.t.Helper()
	r := httptest.NewRequest(method, "https://panel.example/api"+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Sova", "1")
	if b.c != nil {
		r.AddCookie(b.c)
	}
	if b.admin != nil && strings.HasPrefix(path, "/auth/") {
		r.AddCookie(b.admin)
	}
	w := httptest.NewRecorder()
	b.h.ServeHTTP(w, r)
	for _, c := range w.Result().Cookies() {
		if c.Name == cookieName {
			b.c = c
		} else if c.Name == adminCookie {
			b.admin = c
		}
	}
	out := map[string]any{}
	if json.Unmarshal(w.Body.Bytes(), &out) != nil {
		var l []any
		_ = json.Unmarshal(w.Body.Bytes(), &l)
		out["list"] = l
	}
	return w.Code, out
}

func (b *browser) want(code int, method, path, body string) map[string]any {
	b.t.Helper()
	c, v := b.do(method, path, body)
	if c != code {
		b.t.Errorf("%s %s: %d %v, want %d", method, path, c, v, code)
	}
	return v
}

func signedIn(t *testing.T, s *Server, h http.Handler, id int64) *browser {
	t.Helper()
	tok, hash := auth.NewToken()
	s.must(t, `INSERT INTO sessions (token_hash, user_id, expires_at) VALUES ('`+hash+`', `+num(id)+`, unixepoch() + 3600)`)
	return &browser{t: t, h: h, c: &http.Cookie{Name: cookieName, Value: tok}}
}

func num(n int64) string { b, _ := json.Marshal(n); return string(b) }

func TestShare(t *testing.T) {
	s, f, h := shareServer(t)
	olena, other := signedIn(t, s, h, 7), signedIn(t, s, h, 8)
	invite := func(body string) string {
		t.Helper()
		tok, _ := olena.want(201, "POST", "/sites/1/access", body)["token"].(string)
		return `{"token": "` + tok + `"`
	}
	other.want(404, "POST", "/sites/1/access", `{"files": true}`)
	tok := invite(`{"note": "dev", "files": true}`)

	guest := &browser{t: t, h: h}
	if v := guest.want(200, "POST", "/invite", tok+`}`); v["domain"] != "a.com" || v["login"] != "" {
		t.Error(v)
	}
	guest.want(404, "POST", "/invite", `{"token": "nope"}`)
	guest.want(404, "POST", "/invite", `{"token": ""}`)
	guest.want(400, "POST", "/invite/accept", tok+`, "login": "dev", "password": "short"}`)
	guest.want(409, "POST", "/invite/accept", tok+`, "login": "other", "password": "long-enough-word"}`)
	guest.want(401, "POST", "/invite/accept", tok+`, "mine": true}`)
	guest.want(200, "POST", "/invite/accept", tok+`, "login": "Dev", "password": "long-enough-word"}`)
	(&browser{t: t, h: h}).want(404, "POST", "/invite/accept", tok+`, "login": "dev2", "password": "long-enough-word"}`)

	// The guest sees this site and nothing else.
	if v := guest.want(200, "GET", "/sites?shared=1", ""); len(v["list"].([]any)) != 1 {
		t.Error(v)
	}
	if v := guest.want(200, "GET", "/sites", ""); len(v["list"].([]any)) != 0 {
		t.Error("a list to choose from has it", v)
	}
	guest.want(200, "GET", "/sites/1", "")
	guest.want(404, "GET", "/sites/2", "")
	guest.want(200, "GET", "/sites/1/log?kind=php.error", "")
	guest.want(404, "GET", "/sites/2/log?kind=php.error", "")
	guest.want(200, "GET", "/tasks?site_id=1", "")
	guest.want(404, "GET", "/tasks?site_id=2", "")
	for _, x := range [][2]string{{"PATCH", "/sites/1"}, {"DELETE", "/sites/1"}, {"POST", "/sites"}, {"GET", "/sites/1/access"}, {"POST", "/sites/1/access"}, {"PUT", "/sites/1/git"},
		{"GET", "/owners/olena/access"}, {"PUT", "/owners/olena/access"}, {"GET", "/trash"}, {"GET", "/system"}, {"POST", "/databases"}, {"DELETE", "/databases/10"}, {"GET", "/users"}, {"GET", "/search"}} {
		guest.want(403, x[0], x[1], `{}`)
	}

	// Files: only inside the site's folder, and the agent is told so.
	last := func() string { l := f.all("fs"); return l[len(l)-1] }
	guest.want(200, "GET", "/files/olena/list?path=www/a.com/public", "")
	if !strings.Contains(last(), `"within":"www/a.com"`) || !strings.Contains(last(), `"path":"public"`) {
		t.Error(last())
	}
	n := len(f.all("fs"))
	for _, p := range []string{"", ".", "www", "www/b.com", "www/a.com/../b.com", "www/a.com.evil", ".ssh", "/"} {
		guest.want(403, "GET", "/files/olena/list?path="+p, "")
		guest.want(403, "GET", "/files/olena/read?path="+p, "")
		guest.want(403, "GET", "/files/olena/download?path="+p, "")
		guest.want(403, "PUT", "/files/olena/write", `{"path": "`+p+`", "content": "x"}`)
	}
	for _, op := range []string{
		`{"op": "rename", "path": "www/a.com/x", "to": "www/b.com/x"}`, `{"op": "copy", "path": "www/b.com/x", "to": "www/a.com/x"}`,
		`{"op": "copy", "path": "www/a.com/x"}`, `{"op": "extract", "path": "www/a.com/x.zip"}`, `{"op": "extract", "path": "www/a.com/x.zip", "to": "www"}`,
		`{"op": "compress", "paths": ["www/a.com/x", "www/b.com"], "to": "www/a.com/z.zip"}`, `{"op": "compress", "paths": [], "to": "www/a.com/z.zip"}`,
		`{"op": "delete", "paths": ["www/a.com"]}`, `{"op": "delete", "paths": ["www/a.com/x", ".ssh"]}`, `{"op": "delete", "path": "www/a.com/x"}`,
		`{"op": "chmod", "paths": ["www/b.com"], "mode": "0777"}`, `{"op": "du"}`, `{"op": "mkdir", "path": "www/new"}`,
	} {
		guest.want(403, "POST", "/files/olena/op", op)
	}
	if len(f.all("fs")) != n || len(f.all("fs.write")) != 0 {
		t.Error("the agent was asked for what is closed")
	}
	guest.want(404, "GET", "/files/other/list?path=www/c.com", "")
	guest.want(200, "POST", "/files/olena/op", `{"op": "delete", "paths": ["www/a.com/x"], "forever": true}`)
	if !strings.Contains(last(), `"op":"trash"`) {
		t.Error("a guest deletes for good", last())
	}

	// Databases: not allowed yet, then allowed, only the site's.
	list := func() int { return len(guest.want(200, "GET", "/databases?shared=1", "")["databases"].([]any)) }
	if list() != 0 {
		t.Error("databases without the right")
	}
	guest.want(404, "GET", "/databases/10/import", "")
	id := num(int64(olena.want(200, "GET", "/sites/1/access", "")["people"].([]any)[0].(map[string]any)["id"].(float64)))
	other.want(404, "PATCH", "/sites/1/access/"+id, `{"files": true}`)
	other.want(404, "DELETE", "/sites/3/access/"+id, "")
	olena.want(200, "PATCH", "/sites/1/access/"+id, `{"databases": true}`)
	if list() != 1 {
		t.Error("no databases")
	}
	guest.want(200, "GET", "/databases/10/import", "")
	guest.want(404, "GET", "/databases/11/import", "")
	guest.want(404, "GET", "/databases/12/import", "")
	guest.want(404, "GET", "/files/olena/list?path=www/a.com", "") // files were taken back
	guest.want(403, "GET", "/sites/1/git", "")

	// A client who is switched off takes the guests along.
	s.must(t, `UPDATE users SET status = 'disabled' WHERE id = 7`)
	guest.want(404, "GET", "/sites/1", "")
	s.must(t, `UPDATE users SET status = 'active' WHERE id = 7`)
	olena.want(200, "DELETE", "/sites/1/access/"+id, "")
	guest.want(404, "GET", "/sites/1", "")

	// With an account one has already; the owner's own site refuses.
	tok = invite(`{}`)
	olena.want(409, "POST", "/invite/accept", tok+`, "mine": true}`)
	other.want(200, "POST", "/invite/accept", tok+`, "mine": true}`)
	other.want(200, "GET", "/sites/1", "")
	other.want(404, "PATCH", "/sites/1", `{"enabled": false}`)
	other.want(404, "GET", "/sites/1/access", "")
	other.want(404, "GET", "/sites/1/ssl", "")
	// The site goes to another client: those let in do not go with it.
	s.must(t, `UPDATE sysusers SET panel_user_id = 1 WHERE id = 70`)
	other.want(404, "GET", "/sites/1", "")

	// An old invitation is no invitation.
	s.must(t, `UPDATE sysusers SET panel_user_id = 7 WHERE id = 70`)
	tok = invite(`{}`)
	s.must(t, `UPDATE site_access SET expires_at = `+num(time.Now().Unix()-1))
	guest.want(404, "POST", "/invite", tok+`}`)
	// A guest who is given a plan or sites is a client.
	s.must(t, `UPDATE sysusers SET panel_user_id = (SELECT id FROM users WHERE login = 'dev') WHERE id = 80`)
	guest.want(200, "GET", "/trash", "")
}

// Every route a guest may call exists, and one that is added is closed.
func TestGuestRoutes(t *testing.T) {
	src, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, m := range regexp.MustCompile(`\bapi\("([^"]+)"`).FindAllStringSubmatch(string(src), -1) {
		have[m[1]] = true
	}
	for p := range guestRoutes {
		if !have[p] {
			t.Errorf("no such route: %s", p)
		}
	}
	if len(guestRoutes) != 34 {
		t.Errorf("%d routes are open to guests: is the new one meant to be?", len(guestRoutes))
	}
}

func TestSiteFolder(t *testing.T) {
	s, _, _ := shareServer(t)
	if d := s.siteFolder(1, "a.com/public"); d != "www/a.com" {
		t.Error(d)
	}
	s.must(t, `UPDATE sites SET doc_root = 'a.com/shop' WHERE id = 2`)
	if d := s.siteFolder(1, "a.com/public"); d != "www/a.com/public" {
		t.Error("another site is in that folder", d)
	}
	f := fileScope{roots: []string{"www/a", "www/b"}}
	if _, _, ok := f.op(fsop.Op{Op: "rename", Path: "www/a/x", To: "www/b/x"}); ok {
		t.Error("between two roots")
	}
}

func TestGuestImpersonationEnd(t *testing.T) {
	s := testServer(t, `INSERT INTO users(id,login,role,password_hash,guest) VALUES(1,'root','admin','x',0),(7,'guest','user','x',1)`)
	h := s.routes()
	b := signedIn(t, s, h, 1)
	original := b.c.Value
	b.want(200, "POST", "/users/7/impersonate", "")
	b.want(403, "GET", "/users", "")
	b.want(200, "POST", "/auth/impersonate/end", "")
	if b.c.Value != original {
		t.Fatal("admin session was not restored")
	}
	b.want(200, "GET", "/users", "")
	guest := signedIn(t, s, h, 7)
	guest.want(400, "POST", "/auth/impersonate/end", "")
	guest.want(403, "GET", "/users", "")
	b.want(200, "POST", "/users/7/impersonate", "")
	b.admin = nil
	if result := b.want(200, "POST", "/auth/impersonate/end", ""); result["signed_out"] != true {
		t.Fatal(result)
	}
	b.want(401, "GET", "/users", "")
}
