package panel

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"sova/internal/auth"
)

func TestTrustedDevice(t *testing.T) {
	hash, err := auth.HashPassword("correct-horse-1")
	if err != nil {
		t.Fatal(err)
	}
	reset := []string{
		`UPDATE users SET password_hash = password_hash || 'x' WHERE id = 1`,
		`UPDATE users SET totp_enabled = 0, totp_secret = '' WHERE id = 1`,
		`UPDATE users SET totp_secret = 'other' WHERE id = 1`,
		`UPDATE users SET status = 'disabled' WHERE id = 1`,
	}
	s, err := New(Config{DataDir: t.TempDir()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.db.Close()
	s.must(t, `INSERT INTO users(id,login,password_hash,totp_enabled,totp_secret) VALUES(1,'anna','`+hash+`',1,'secret'),(2,'boris','`+hash+`',1,'secret')`)
	h := s.routes()
	trust := func() *http.Cookie {
		t.Helper()
		s.must(t, `DELETE FROM sessions`)
		s.must(t, `INSERT INTO sessions(token_hash,user_id,expires_at) VALUES('fresh',1,unixepoch()+60)`)
		w := httptest.NewRecorder()
		if err := s.trustDevice(w, httptest.NewRequest("POST", "/", nil), 1, "fresh", "secret"); err != nil {
			t.Fatal(err)
		}
		return w.Result().Cookies()[0]
	}
	// login reports whether the code is asked for.
	login := func(name, password string, c *http.Cookie) (int, bool) {
		t.Helper()
		r := httptest.NewRequest("POST", "https://panel.example/api/auth/login", strings.NewReader(`{"login":"`+name+`","password":"`+password+`"}`))
		r.Header.Set("X-Sova", "1")
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(c)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code, strings.Contains(w.Body.String(), `"totp_required":true`)
	}

	c := trust()
	if code, asked := login("anna", "correct-horse-1", c); code != 200 || asked {
		t.Fatal("a trusted device was asked for a code", code)
	}
	if code, _ := login("anna", "wrong", c); code != 401 {
		t.Fatal("a trusted device got in without the password", code)
	}
	if code, asked := login("anna", "correct-horse-1", &http.Cookie{Name: c.Name, Value: "forged"}); code != 200 || !asked {
		t.Fatal("a forged cookie skipped the code", code)
	}
	if code, asked := login("boris", "correct-horse-1", &http.Cookie{Name: trustCookie(2), Value: c.Value}); code != 200 || !asked {
		t.Fatal("the trust of one account worked for another", code)
	}
	s.must(t, `UPDATE trusted_devices SET expires_at = unixepoch() - 1`)
	if code, asked := login("anna", "correct-horse-1", c); code != 200 || !asked {
		t.Fatal("an expired trust skipped the code", code)
	}

	count := func() (n int) {
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM trusted_devices`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return
	}
	for _, q := range reset {
		trust()
		s.must(t, q)
		if n := count(); n != 0 {
			t.Errorf("%s: %d devices still trusted", q, n)
		}
		s.must(t, `UPDATE users SET password_hash='`+hash+`', totp_enabled=1, totp_secret='secret', status='active' WHERE id=1`)
	}

	// A session or secret gone between the code and the trust leaves none.
	for _, a := range [][2]string{{"gone", "secret"}, {"fresh", "old"}} {
		if err := s.trustDevice(httptest.NewRecorder(), httptest.NewRequest("POST", "/", nil), 1, a[0], a[1]); err != errChanged {
			t.Error(a, err)
		}
	}

	c = trust()
	b := signedIn(t, s, h, 1)
	list := b.want(200, "GET", "/profile/devices", "")["list"].([]any)
	if len(list) != 1 {
		t.Fatal(list)
	}
	id := list[0].(map[string]any)["id"].(string)
	signedIn(t, s, h, 2).want(404, "DELETE", "/profile/devices/"+id, "")
	b.want(200, "DELETE", "/profile/devices/"+id, "")
	if code, asked := login("anna", "correct-horse-1", c); code != 200 || !asked {
		t.Fatal("a removed device skipped the code", code)
	}
}
