package panel

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"sova/internal/agent"
)

func trashServer(t *testing.T) (*Server, *fakeAgent) {
	t.Helper()
	s := testServer(t,
		`INSERT INTO users (id, login, role, password_hash) VALUES (1, 'root', 'admin', 'x'), (7, 'anna', 'user', 'x'), (8, 'bohdan', 'user', 'x')`,
		`INSERT INTO sysusers (id, name, panel_user_id) VALUES (70, 'anna', 7), (80, 'bohdan', 8)`,
		`INSERT INTO sites (id, domain, sysuser_id, doc_root, status) VALUES (1, 'a.com', 70, 'a.com', 'active'), (2, 'b.com', 70, 'b.com', 'active'), (3, 'c.com', 80, 'c.com', 'active')`,
		`INSERT INTO databases (id, engine, name, user_id, site_id) VALUES (10, 'mysql', 'a_db', 7, 1), (11, 'mysql', 'anna_other', 7, NULL), (12, 'mysql', 'c_db', 8, 3)`,
		`INSERT INTO db_users (database_id, engine, name) VALUES (10, 'mysql', 'a_user'), (10, 'mysql', 'shared'), (11, 'mysql', 'shared')`,
	)
	s.wake = make(chan struct{}, 1)
	return s, withAgent(t, s)
}

func (s *Server) trashReq(u *User, method, path, body string) (int, map[string]any) {
	mux := http.NewServeMux()
	for p, h := range map[string]http.HandlerFunc{
		"DELETE /sites/{id}": s.handleSiteDelete, "DELETE /databases/{id}": s.handleDBDelete, "DELETE /users/{id}": s.handleUserDelete,
		"DELETE /sysusers/{id}": s.handleSysUserDelete, "POST /files/{owner}/op": s.handleFileOp,
		"GET /sites": s.handleSites, "GET /sites/{id}": s.handleSite, "GET /users/{id}/x": s.handleImpersonate,
		"GET /trash": s.handleTrash, "DELETE /trash": s.handleTrashEmpty, "DELETE /trash/{id}": s.handleTrashPurge, "POST /trash/{id}/restore": s.handleTrashRestore,
		"PUT /trash/settings": s.handleTrashSettings, "PATCH /users/{id}": s.handleUserUpdate,
	} {
		mux.HandleFunc(p, h)
	}
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxUser, u)))
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func (s *Server) runMain(t *testing.T) {
	t.Helper()
	for s.runNext(context.Background(), "main") {
	}
}

func (s *Server) want(t *testing.T, n int, q string, args ...any) {
	t.Helper()
	if got := s.num(t, q, args...); got != n {
		t.Fatalf("%s: %d, want %d", q, got, n)
	}
}

func TestSiteTrashAndBack(t *testing.T) {
	s, f := trashServer(t)
	if code, v := s.trashReq(tAnna, "DELETE", "/sites/1?files=1&db=12", ""); code != 404 {
		t.Fatal("another client's database", code, v)
	}
	if code, v := s.trashReq(tAnna, "DELETE", "/sites/1?files=1&db=10", ""); code != 202 || v["purge_at"].(float64) == 0 {
		t.Fatal(code, v)
	}
	// Hidden at once, before the server has done anything.
	if code, _ := s.trashReq(tAnna, "GET", "/sites/1", ""); code != 404 {
		t.Fatal("still there", code)
	}
	if s.takenCode("a.com") != "name_in_trash" || s.dbNamesFree("mysql", "a_db", "z") != "name_in_trash" || !s.nameTaken("a.com", 0) {
		t.Fatal("the names are free")
	}
	s.runMain(t)
	var p agent.SiteRemoveParams
	_ = json.Unmarshal([]byte(f.all("site.remove")[0]), &p)
	if !p.Keep || p.RemoveFiles || len(f.all("db.close")) != 1 || len(f.all("db.drop")) != 0 {
		t.Fatal("not only closed", p, f.calls)
	}
	s.want(t, 2, `SELECT COUNT(*) FROM trash WHERE state = 'in'`)

	// Nothing that waited sets it up again or shows it active.
	s.must(t, `UPDATE sites SET status = 'error' WHERE id = 1`)
	s.want(t, 1, `SELECT COUNT(*) FROM sites WHERE id = 1 AND status = 'deleting'`)
	id := int64(1)
	_, _ = s.enqueue("site.apply", &id, nil, "a.com", nil)
	s.runMain(t)
	if len(f.all("site.apply")) != 0 {
		t.Fatal("a site in the trash was applied")
	}

	if code, _ := s.trashReq(tBohd, "POST", "/trash/1/restore", ""); code != 404 {
		t.Fatal("another client restored it")
	}
	if code, v := s.trashReq(tAnna, "POST", "/trash/1/restore", ""); code != 202 {
		t.Fatal(code, v)
	}
	s.runMain(t)
	s.want(t, 0, `SELECT COUNT(*) FROM trash`)
	s.want(t, 1, `SELECT COUNT(*) FROM sites WHERE id = 1 AND status = 'active' AND trashed = 0`)
	s.want(t, 1, `SELECT COUNT(*) FROM databases WHERE id = 10 AND trashed = 0 AND site_id = 1`)
	if len(f.all("site.apply")) != 1 || len(f.all("db.open")) != 1 || len(f.all("db.drop")) != 0 {
		t.Fatal(f.calls)
	}
}

func TestTrashPurgedInTime(t *testing.T) {
	s, f := trashServer(t)
	s.trashReq(tAnna, "DELETE", "/sites/1?files=1&db=10", "")
	s.runMain(t)
	s.trashRound()
	s.want(t, 2, `SELECT COUNT(*) FROM trash WHERE state = 'in'`)
	s.must(t, `UPDATE trash SET purge_at = unixepoch() - 1`)
	f.set("site.remove", "nginx is broken", nil)
	s.trashRound()
	s.runMain(t)
	// The site failed: it stays with the reason; the database is gone.
	s.want(t, 1, `SELECT COUNT(*) FROM trash WHERE kind = 'site' AND state = 'purging' AND error = 'nginx is broken'`)
	s.want(t, 0, `SELECT COUNT(*) FROM databases WHERE id = 10`)
	var d agent.DBDropParams
	_ = json.Unmarshal([]byte(f.all("db.drop")[0]), &d)
	if len(d.Users) != 1 || d.Users[0] != "a_user" || len(d.Revoke) != 0 {
		t.Fatal("a user of another database was dropped", d)
	}
	if code, _ := s.trashReq(tAnna, "POST", "/trash/1/restore", ""); code != 409 {
		t.Fatal("restored while it goes", code)
	}
	s.trashRound() // too early for another try
	s.runMain(t)
	s.want(t, 1, `SELECT COUNT(*) FROM trash`)
	s.must(t, `UPDATE trash SET tried_at = 0, created_at = 0`)
	f.set("site.remove", "", nil)
	s.trashRound()
	s.runMain(t)
	s.want(t, 0, `SELECT COUNT(*) FROM trash`)
	s.want(t, 0, `SELECT COUNT(*) FROM sites WHERE id = 1`)
	var p agent.SiteRemoveParams
	all := f.all("site.remove")
	_ = json.Unmarshal([]byte(all[len(all)-1]), &p)
	if !p.RemoveFiles || p.Keep {
		t.Fatal(p)
	}
}

// A folder given to another site meanwhile is not deleted under it.
func TestPurgeKeepsSharedFolder(t *testing.T) {
	s, f := trashServer(t)
	s.trashReq(tAnna, "DELETE", "/sites/1?files=1", "")
	s.must(t, `UPDATE sites SET doc_root = 'a.com/public' WHERE id = 2`)
	s.trashReq(tAnna, "DELETE", "/trash/1", "")
	s.runMain(t)
	all := f.all("site.remove")
	if len(all) != 1 || strings.Contains(all[0], `"remove_files":true`) {
		t.Fatal(all)
	}
	s.want(t, 0, `SELECT COUNT(*) FROM sites WHERE id = 1`)
}

func TestUserTrash(t *testing.T) {
	s, f := trashServer(t)
	s.must(t, `INSERT INTO sessions (token_hash, user_id, expires_at) VALUES ('t', 7, unixepoch() + 1000)`)
	if code, v := s.trashReq(tAdmin, "DELETE", "/users/7?sites=1&files=1&db=1", ""); code != 200 {
		t.Fatal(code, v)
	}
	s.want(t, 0, `SELECT COUNT(*) FROM sessions`)
	s.want(t, 6, `SELECT COUNT(*) FROM trash`) // the user, two sites, two databases, the account
	s.want(t, 1, `SELECT COUNT(*) FROM users WHERE id = 7 AND status = 'disabled'`)
	// Not let in by the back door.
	if code, _ := s.trashReq(tAdmin, "PATCH", "/users/7", `{"status":"active"}`); code != 404 {
		t.Fatal("edited in the trash", code)
	}
	s.runMain(t)
	if code, v := s.trashReq(tAdmin, "POST", "/trash/1/restore", ""); code != 202 {
		t.Fatal(code, v)
	}
	s.runMain(t)
	s.want(t, 0, `SELECT COUNT(*) FROM trash`)
	s.want(t, 1, `SELECT COUNT(*) FROM users WHERE id = 7 AND status = 'active' AND trashed = 0`)
	s.want(t, 0, `SELECT (SELECT COUNT(*) FROM sites WHERE trashed) + (SELECT COUNT(*) FROM databases WHERE trashed) + (SELECT COUNT(*) FROM sysusers WHERE trashed)`)

	// For good: everything of theirs, in an order that works; nothing else.
	s.trashReq(tAdmin, "DELETE", "/users/7?sites=1&files=1&db=1", "")
	s.runMain(t)
	if code, _ := s.trashReq(tAdmin, "DELETE", "/trash", ""); code != 202 {
		t.Fatal(code)
	}
	s.runMain(t)
	s.want(t, 0, `SELECT COUNT(*) FROM trash`)
	s.want(t, 2, `SELECT COUNT(*) FROM users`)
	s.want(t, 1, `SELECT COUNT(*) FROM sites`)
	s.want(t, 1, `SELECT COUNT(*) FROM databases`)
	s.want(t, 1, `SELECT COUNT(*) FROM sysusers`)
	if l := f.all("sysuser.remove"); len(l) != 1 || !strings.Contains(l[0], `"remove_home":true`) {
		t.Fatal(l)
	}
}

// Without the boxes ticked the sites and databases stay and work.
func TestUserAloneLeavesTheRest(t *testing.T) {
	s, f := trashServer(t)
	s.trashReq(tAdmin, "DELETE", "/users/7", "")
	s.runMain(t)
	s.trashReq(tAdmin, "DELETE", "/trash/1", "")
	s.runMain(t)
	s.want(t, 2, `SELECT COUNT(*) FROM sites WHERE sysuser_id = 70 AND trashed = 0`)
	s.want(t, 2, `SELECT COUNT(*) FROM databases WHERE user_id IS NULL AND trashed = 0`)
	if len(f.all("site.remove"))+len(f.all("db.drop"))+len(f.all("sysuser.remove")) != 0 {
		t.Fatal(f.calls)
	}
	if code, v := s.trashReq(tAdmin, "DELETE", "/users/1", ""); code != 400 {
		t.Fatal("deleted themselves", v)
	}
}

func TestTrashOff(t *testing.T) {
	s, f := trashServer(t)
	if code, _ := s.trashReq(tAdmin, "PUT", "/trash/settings", `{"hours":0}`); code != 200 {
		t.Fatal(code)
	}
	if _, v := s.trashReq(tAnna, "DELETE", "/databases/10", ""); v["purge_at"].(float64) != 0 {
		t.Fatal(v)
	}
	s.runMain(t)
	s.want(t, 0, `SELECT COUNT(*) FROM trash`)
	s.want(t, 0, `SELECT COUNT(*) FROM databases WHERE id = 10`)
	s.trashReq(tAnna, "POST", "/files/anna/op", `{"op":"delete","paths":["www/x"]}`)
	if l := f.all("fs"); len(l) != 1 || !strings.Contains(l[0], `"delete"`) {
		t.Fatal(l)
	}
}

func TestFilesTrash(t *testing.T) {
	s, f := trashServer(t)
	if code, v := s.trashReq(tAnna, "POST", "/files/anna/op", `{"op":"delete","paths":["www/x","www/y"]}`); code != 200 || v["purge_at"] == nil {
		t.Fatal(code, v)
	}
	s.want(t, 1, `SELECT COUNT(*) FROM trash WHERE kind = 'files' AND name = 'www/x +1'`)
	// Refused by the file system: nothing to keep a record of.
	f.set("fs", "permission denied", nil)
	if code, _ := s.trashReq(tAnna, "POST", "/files/anna/op", `{"op":"delete","paths":["www/z"]}`); code != 403 {
		t.Fatal(code)
	}
	s.want(t, 1, `SELECT COUNT(*) FROM trash`)
	f.set("fs", "", nil)
	if code, _ := s.trashReq(tAnna, "POST", "/trash/1/restore", ""); code != 202 {
		t.Fatal(code)
	}
	s.want(t, 0, `SELECT COUNT(*) FROM trash`)
	s.trashReq(tAnna, "POST", "/files/anna/op", `{"op":"delete","paths":["www/x"],"forever":true}`)
	s.want(t, 0, `SELECT COUNT(*) FROM trash`)
}

// What an administrator deleted is not the client's to bring back.
func TestClientDoesNotSeeAdminsTrash(t *testing.T) {
	s, _ := trashServer(t)
	s.trashReq(tAdmin, "DELETE", "/sites/1", "")
	if _, v := s.trashReq(tAnna, "GET", "/trash", ""); len(v["items"].([]any)) != 0 {
		t.Fatal(v)
	}
	if code, _ := s.trashReq(tAnna, "POST", "/trash/1/restore", ""); code != 404 {
		t.Fatal(code)
	}
}

// A site made while the old one was in the trash counts to the plan.
func TestRestoreKeepsToThePlan(t *testing.T) {
	s, _ := trashServer(t)
	s.must(t, `INSERT INTO hosting_plans (id, name, sites) VALUES (1, 'small', 1)`)
	s.must(t, `UPDATE users SET plan_id = 1 WHERE id = 7`)
	s.trashReq(tAnna, "DELETE", "/sites/1", "") // b.com is left: the one site of the plan
	if code, v := s.trashReq(tAnna, "POST", "/trash/1/restore", ""); code != 403 {
		t.Fatal(code, v)
	}
	if code, v := s.trashReq(tAdmin, "POST", "/trash/1/restore", ""); code != 202 {
		t.Fatal(code, v)
	}
}
