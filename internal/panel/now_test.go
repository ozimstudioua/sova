package panel

import (
	"testing"
	"time"
)

func TestNow(t *testing.T) {
	s := testServer(t,
		`INSERT INTO users (id, login, password_hash, role) VALUES (1,'root','x','admin'),(7,'anna','x','user')`,
		`INSERT INTO sysusers (id, name, panel_user_id) VALUES (1,'anna',7),(2,'other',NULL)`,
		`INSERT INTO sites (id, sysuser_id, domain, doc_root, mode, status) VALUES (1,1,'a.ua','a.ua','static','active'),(2,2,'b.ua','b.ua','static','active')`,
		`INSERT INTO tasks (id, kind, site_id, user_id, login, target, params, status, started_at, finished_at) VALUES
			(1,'site.apply',1,1,'root','a.ua','{}','queued',NULL,NULL),
			(2,'module.install',NULL,1,'root','ai','{}','running',unixepoch(),NULL),
			(3,'site.apply',2,1,'root','b.ua','{}','failed',unixepoch()-30,unixepoch()-20),
			(4,'site.apply',1,7,'anna','a.ua','{}','done',unixepoch()-900,unixepoch()-800),
			(5,'site.apply',1,7,'anna','a.ua','{}','done',unixepoch()-9,unixepoch()-2)`)
	ids := func(u *User) (out []int) {
		code, d := callAs(s, u, s.handleNow, "GET", "/now", "/now", "")
		if code != 200 {
			t.Fatal(code)
		}
		for _, x := range d["items"].([]any) {
			out = append(out, int(x.(map[string]any)["id"].(float64)))
		}
		return
	}
	same := func(got, want []int) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%v, want %v", got, want)
		}
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("%v, want %v", got, want)
			}
		}
	}
	root, anna := &User{ID: 1, Login: "root", Role: "admin"}, &User{ID: 7, Login: "anna", Role: "user"}
	same(ids(root), []int{2, 1, 3, 5})
	same(ids(anna), []int{1, 5})
	// Images of another owner's site are not a client's news; a quick round is nobody's.
	s.webpNow.Store(&webpJob{site: 2, since: time.Now().Add(-time.Minute)})
	same(ids(root), []int{0, 2, 1, 3, 5})
	same(ids(anna), []int{1, 5})
	s.webpNow.Store(&webpJob{site: 1, since: time.Now()})
	same(ids(root), []int{2, 1, 3, 5})
}
