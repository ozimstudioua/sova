package panel

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"sova/internal/auth"
)

func TestSystemReboot(t *testing.T) {
	s := testServer(t, `INSERT INTO users(id, login, role, password_hash) VALUES(1,'root','admin','x'),(2,'olena','user','x')`,
		`INSERT INTO api_tokens(user_id,name,token_hash,prefix) VALUES(1,'test','`+auth.HashToken("sova_test")+`','p')`)
	s.tokenLimit = auth.NewLimiter(20, 15*time.Minute)
	f := withAgent(t, s)
	h := s.routes()
	admin := signedIn(t, s, h, 1)
	client := signedIn(t, s, h, 2)
	const path = "/system/reboot"
	const yes = `{"confirm":true}`
	(&browser{t: t, h: h}).want(401, "POST", path, yes)
	client.want(403, "POST", path, yes)
	for _, body := range []string{"{}", `{"confirm":false}`, `{"confirm":true,"unit":"custom"}`, yes + " {}"} {
		admin.want(400, "POST", path, body)
	}
	for _, bearer := range []bool{false, true} {
		r := httptest.NewRequest("POST", "/api"+path, strings.NewReader(yes))
		if bearer {
			r.Header.Set("Authorization", "Bearer sova_test")
		} else {
			r.AddCookie(admin.c)
		} // no X-Sova header
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 403 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	s.must(t, `INSERT INTO tasks(kind,status) VALUES('backup.run','running')`)
	admin.want(409, "POST", path, yes)
	if len(f.all("system.reboot")) != 0 {
		t.Fatal("a refused request reached the agent")
	}
	s.must(t, `UPDATE tasks SET status='done'`)
	res := admin.want(202, "POST", path, yes)
	if res["boot"] != bootMarker() {
		t.Fatal(res)
	}
	if calls := f.all("system.reboot"); len(calls) != 1 || calls[0] != yes {
		t.Fatal(calls)
	}
	f.mu.Lock()
	f.fail["system.reboot"] = "rejected"
	f.mu.Unlock()
	admin.want(502, "POST", path, yes)
	var total, success int
	if err := s.db.QueryRow(`SELECT COUNT(*), SUM(ok) FROM audit WHERE user_id=1 AND action='system.reboot'`).Scan(&total, &success); err != nil || total != 2 || success != 1 {
		t.Fatal(total, success, err)
	}
}
