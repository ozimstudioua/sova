package panel

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"sova/internal/agent"
)

func callAs(s *Server, u *User, h http.HandlerFunc, method, pattern, path, body string) (int, map[string]any) {
	mux := http.NewServeMux()
	mux.HandleFunc(method+" "+pattern, h)
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxUser, u)))
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func accessOf(t *testing.T, s *Server, owner string) *ownerAccess {
	t.Helper()
	o, err := s.ownerAccess(owner)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func waitMode(t *testing.T, s *Server, owner, mode string) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if accessOf(t, s, owner).Mode == mode {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%s: mode %s, want %s", owner, accessOf(t, s, owner).Mode, mode)
}

func TestAccessLevels(t *testing.T) {
	s := testServer(t,
		`INSERT INTO users (id, login, password_hash, role) VALUES (1,'root','x','admin'),(7,'anna','x','user')`,
		`INSERT INTO hosting_plans (id, name) VALUES (1,'Start')`,
		`UPDATE users SET plan_id = 1 WHERE id = 7`)
	f := withAgent(t, s)
	access := func(u *User, body string) (int, map[string]any) {
		return callAs(s, u, s.handleAccessUpdate, "PUT", "/owners/{owner}/access", "/owners/anna/access", body)
	}

	// The first site makes the owner with SFTP and an FTP account.
	code, out := callAs(s, tAnna, s.handleSiteCreate, "POST", "/sites", "/sites", `{"domain":"anna.example","mode":"static"}`)
	a, _ := out["access"].(map[string]any)
	if code != 201 || a["login"] != "anna" || a["mode"] != "sftp" || len(a["password"].(string)) < 10 {
		t.Fatalf("create: %d %v", code, out)
	}
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM ftp_accounts WHERE login = 'anna' AND dir = 'www' AND enabled = 1`).Scan(&n)
	if n != 1 {
		t.Fatal("no FTP account")
	}
	if u := s.usage(7); u.FTP != 0 {
		t.Fatalf("the main FTP account took a place of the plan: %d", u.FTP)
	}
	s.applyAccess(context.Background(), false)
	if len(f.all("ssh.access")) != 0 {
		t.Fatal("touched an account that does not exist yet")
	}
	s.firstAccess(context.Background(), "anna", t.Logf)
	var p agent.SSHAccessParams
	_ = json.Unmarshal([]byte(f.all("ssh.access")[0]), &p)
	if o := accessOf(t, s, "anna"); o.Mode != "sftp" || !o.HasPass || o.Init != "" || p.Mode != "sftp" || !agent.ValidCryptHash(p.PasswordHash) || p.Password != "" {
		t.Fatalf("first access: %+v %+v", o, p.Mode)
	}
	s.firstAccess(context.Background(), "anna", t.Logf)
	if len(f.all("ssh.access")) != 1 {
		t.Fatal("first access given twice")
	}
	// A second site needs no new password.
	if _, out := callAs(s, tAnna, s.handleSiteCreate, "POST", "/sites", "/sites", `{"domain":"two.example","mode":"static"}`); out["access"] != nil || out["id"] == nil {
		t.Fatalf("second site: %v", out)
	}

	// A client cannot go past the plan; may take less, and it holds.
	if code, _ := access(tAnna, `{"mode":"shell"}`); code != 403 {
		t.Fatalf("shell by the client: %d", code)
	}
	plan := func(ssh string) {
		t.Helper()
		if code, out := callAs(s, tAdmin, s.handleHostingPlanSave, "PUT", "/plans/{id}", "/plans/1", `{"name":"Start","ssh":"`+ssh+`"}`); code != 200 {
			t.Fatalf("plan: %d %v", code, out)
		}
	}
	plan("shell")
	waitMode(t, s, "anna", "shell")
	plan("") // a program that does not know the field changes nothing
	if p := s.planByID(1); p.SSH != "shell" {
		t.Fatalf("plan lost its level: %q", p.SSH)
	}
	if code, out := access(tAnna, `{"mode":"sftp"}`); code != 200 {
		t.Fatalf("less by the client: %d %v", code, out)
	}
	s.applyAccess(context.Background(), false)
	waitMode(t, s, "anna", "sftp")
	if code, _ := access(tAnna, `{"mode":"shell"}`); code != 200 {
		t.Fatalf("back to what the plan allows: %d", code)
	}
	plan("none")
	waitMode(t, s, "anna", "none")
	if accessOf(t, s, "anna").HasPass {
		t.Fatal("a locked account still counts as having a password")
	}
	if code, _ := access(tAnna, `{"mode":"sftp","generate":true}`); code != 403 {
		t.Fatalf("past a plan without access: %d", code)
	}

	// The administrator decides for the client, over the plan.
	if code, out := callAs(s, tAdmin, s.handleUserUpdate, "PATCH", "/users/{id}", "/users/7", `{"ssh":"root"}`); code != 400 {
		t.Fatalf("nonsense level: %d %v", code, out)
	}
	if code, out := access(tAdmin, `{"mode":"shell","generate":true}`); code != 200 || out["password"] == nil {
		t.Fatalf("admin: %d %v", code, out)
	}
	s.applyAccess(context.Background(), false)
	if o := accessOf(t, s, "anna"); o.Mode != "shell" || o.ByUser != "shell" || !o.HasPass {
		t.Fatalf("admin's choice: %+v", o)
	}
	if code, _ := access(tAdmin, `{"mode":"sftp"}`); code != 200 {
		t.Fatal(code)
	}
	if code, _ := access(tAnna, `{"mode":"shell"}`); code != 403 {
		t.Fatalf("the client undid the administrator's limit: %d", code)
	}
	if code, _ := callAs(s, tAdmin, s.handleUserUpdate, "PATCH", "/users/{id}", "/users/7", `{"ssh":""}`); code != 200 {
		t.Fatal(code)
	}
	waitMode(t, s, "anna", "none")

	// A failed change on the server leaves the record as it was.
	f.mu.Lock()
	f.fail["ssh.access"] = "no"
	f.mu.Unlock()
	plan("sftp")
	s.applyAccess(context.Background(), false)
	if o := accessOf(t, s, "anna"); o.Mode != "none" {
		t.Fatalf("recorded what did not happen: %+v", o)
	}
}

// An account from before the panel: what the server has is shown, and only an
// administrator changes it.
func TestKeptAccess(t *testing.T) {
	s := testServer(t,
		`INSERT INTO users (id, login, password_hash, role) VALUES (1,'root','x','admin'),(7,'anna','x','user')`,
		`INSERT INTO sysusers (id, name, panel_user_id) VALUES (3,'old',7)`)
	f := withAgent(t, s)
	f.data = map[string]any{"ssh.kept": agent.KeptAccess{Shell: true, Password: true, Keys: []string{"ssh-ed25519 AAAA me"}}}
	was := keptOwner
	keptOwner = func(n string) bool { return n == "old" }
	defer func() { keptOwner = was }()
	root := &User{ID: 1, Login: "root", Role: "admin"}
	const route, path = "/owners/{owner}/access", "/owners/old/access"

	code, out := callAs(s, root, s.handleAccess, "GET", route, path, "")
	if code != 200 || out["kept"] != true || out["mode"] != "shell" || out["has_password"] != true || len(out["keys"].([]any)) != 1 {
		t.Fatal(code, out)
	}
	if code, out := callAs(s, tAnna, s.handleAccessUpdate, "PUT", route, path, `{"keys":[]}`); code != 409 {
		t.Fatal("a client changed it:", code, out)
	}
	if code, _ := callAs(s, root, s.handleAccessUpdate, "PUT", route, path, `{"password":"short"}`); code != 400 {
		t.Fatal("short password:", code)
	}
	code, out = callAs(s, root, s.handleAccessUpdate, "PUT", route, path, `{"generate":true,"keys":["ssh-ed25519 AAAA me"]}`)
	calls := f.all("ssh.kept")
	var p agent.KeptAccessParams
	_ = json.Unmarshal([]byte(calls[len(calls)-1]), &p)
	if code != 200 || len(out["password"].(string)) < 10 || !p.Set || p.Password != out["password"] || len(p.Keys) != 1 {
		t.Fatal(code, out, p)
	}
	if len(f.all("ssh.access")) != 0 || accessOf(t, s, "old").Mode != "none" {
		t.Fatal("the account itself was touched")
	}
	f.fail["ssh.kept"] = "invalid public key"
	if code, out := callAs(s, root, s.handleAccessUpdate, "PUT", route, path, `{"keys":["x"]}`); code != 400 {
		t.Fatal(code, out)
	}
}
