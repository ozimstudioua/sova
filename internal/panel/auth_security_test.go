package panel

import (
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"sova/internal/auth"
)

func TestIndependentLoginLimits(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.db.Close()
	h := s.routes()
	b := browser{t: t, h: h}
	b.want(400, "POST", "/invite", "{} {}")
	for range 20 {
		b.want(404, "POST", "/invite", "{}")
	}
	b.want(429, "POST", "/invite", "{}")
	for i := 0; i <= 20; i++ {
		r := httptest.NewRequest("GET", "/api/system", nil)
		r.Header.Set("Authorization", "Bearer sova_bad")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if (i < 20 && w.Code != 401) || (i == 20 && w.Code != 429) {
			t.Fatalf("attempt %d: %d", i, w.Code)
		}
	}
	b.want(401, "POST", "/auth/login", `{"login":"absent"}`)
	b.want(401, "POST", "/auth/login", `{"login":"`+strings.Repeat("a", 33)+`"}`)
	var n int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM audit WHERE action='login'").Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if limitKey("::ffff:192.0.2.1") != limitKey("192.0.2.1") {
		t.Fatal("mapped IPv4 address has a separate limit")
	}
}

func TestSessionRequiresCurrentCredentials(t *testing.T) {
	s := testServer(t, `INSERT INTO users(id,login,password_hash) VALUES (1,'anna','new')`)
	r := httptest.NewRequest("POST", "/", nil)
	w := httptest.NewRecorder()
	if err := s.newSession(w, r, 1, "old", false, ""); !errors.Is(err, errChanged) {
		t.Fatal(err)
	}
	s.must(t, "UPDATE users SET totp_enabled=1")
	if err := s.newSession(w, r, 1, "new", false, ""); !errors.Is(err, errChanged) {
		t.Fatal(err)
	}
	if len(w.Result().Cookies()) != 0 {
		t.Fatal("issued a stale session")
	}
	if err := s.newSession(httptest.NewRecorder(), r, 1, "new", true, ""); err != nil {
		t.Fatal(err)
	}
}

func TestTokenUsageThrottle(t *testing.T) {
	s := testServer(t, `INSERT INTO users(id,login,role,password_hash) VALUES(1,'anna','admin','x')`,
		`INSERT INTO api_tokens(user_id,name,token_hash,prefix) VALUES(1,'test','`+auth.HashToken("token")+`','p')`,
		`CREATE TABLE writes(ip TEXT)`, `CREATE TRIGGER log_usage AFTER UPDATE ON api_tokens BEGIN INSERT INTO writes VALUES(NEW.last_ip); END`)
	for _, ip := range []string{"192.0.2.1", "192.0.2.1", "192.0.2.2"} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = ip + ":1234"
		if _, err := s.lookupToken(r, "token"); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM writes").Scan(&n); err != nil || n != 2 {
		t.Fatal(n, err)
	}
}

func TestCompleteTOTPAtomic(t *testing.T) {
	s := testServer(t, `INSERT INTO users(id,login,password_hash,totp_enabled,totp_secret) VALUES(1,'anna','hash',1,'secret')`,
		`INSERT INTO sessions(token_hash,user_id,mfa_pending,expires_at) VALUES('pending',1,1,unixepoch()+60)`)
	r := httptest.NewRequest("POST", "/", nil)
	for _, tc := range []struct{ hash, secret string }{{"revoked", "secret"}, {"pending", "changed"}} {
		if err := s.completeTOTP(r, 1, tc.hash, "fresh", tc.secret, 42); !errors.Is(err, errChanged) {
			t.Fatal(err)
		}
	}
	if err := s.completeTOTP(r, 1, "pending", "fresh", "secret", 42); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM sessions WHERE token_hash='fresh' AND mfa_pending=0`).Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if err := s.completeTOTP(r, 1, "fresh", "again", "secret", 43); !errors.Is(err, errChanged) {
		t.Fatal(err)
	}
}
