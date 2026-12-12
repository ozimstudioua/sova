package panel

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"strings"
	"testing"

	"sova/internal/agent"
	"sova/internal/auth"
)

func TestUserInfo(t *testing.T) {
	s, f := twoClients(t)
	call := func(u *User, h http.HandlerFunc, id, body string) (int, string) {
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		r.SetPathValue("id", id)
		w := httptest.NewRecorder()
		h(w, r.WithContext(context.WithValue(r.Context(), ctxUser, u)))
		return w.Code, w.Body.String()
	}
	code, out := call(tAdmin, s.handleUserUpdate, "7", `{"first_name":"  Анна ","last_name":"Коваль","phone":"+380 67 123-45-67","email":"anna@example.com"}`)
	if code != 200 || !strings.Contains(out, `"first_name":"Анна"`) || !strings.Contains(out, `"phone":"+380 67 123-45-67"`) {
		t.Fatal(code, out)
	}
	// A wrong value leaves everything as it was, and so does silence.
	for _, b := range []string{`{"first_name":"X","phone":"call me"}`, `{"first_name":"<b>"}`, `{"first_name":"X","email":"a@b, c@d"}`, `{"last_name":"a\u0007b"}`} {
		if code, out := call(tAdmin, s.handleUserUpdate, "7", b); code != 400 {
			t.Errorf("%s: %d %s", b, code, out)
		}
	}
	// The user edits their own details, and only those.
	if code, out := call(tAnna, s.handleProfileUpdate, "", `{"last_name":"Мельник"}`); code != 200 || !strings.Contains(out, `"first_name":"Анна"`) || !strings.Contains(out, `"last_name":"Мельник"`) {
		t.Fatal(code, out)
	}
	if code, _ := call(tAnna, s.handleProfileUpdate, "", `{"role":"admin"}`); code == 200 {
		var role string
		if _ = s.db.QueryRow(`SELECT role FROM users WHERE id = 7`).Scan(&role); role != "user" {
			t.Fatal("a user made themselves an administrator")
		}
	}
	if code, out := call(tAdmin, s.handleUserCreate, "", `{"login":"vira","role":"admin","first_name":"Віра"}`); code != 201 || !strings.Contains(out, `"first_name":"Віра"`) {
		t.Fatal(code, out)
	}

	// The reminder greets by name, and by login where there is none.
	b := s.billing()
	for id, want := range map[string]string{"7": "Добрий день, Анна Мельник!", "8": "Добрий день, bohdan!"} {
		if got := billingText(b, s.billingClients("AND u.id = ?", id)[0]); !strings.HasPrefix(got, want) {
			t.Errorf("%s: %.60s", id, got)
		}
	}
	// A message saved before names existed greets by name too.
	_ = s.setSetting(billingKey, BillingSettings{Message: "Добрий день, {login}!\nлогін {login}"})
	if got := billingText(s.billing(), s.billingClients("AND u.id = 7")[0]); got != "Добрий день, Анна Мельник!\nлогін anna" {
		t.Error(got)
	}

	// The name is in the To header; the address the letter goes to is bare.
	if err := s.sendLetter("", mailTo("Анна \"Мельник", "anna@example.com"), letter{Subject: "x", Title: "x"}); err != nil {
		t.Fatal(err)
	}
	var p agent.MailSendParams
	_ = json.Unmarshal([]byte(f.all("mail.send")[0]), &p)
	m, err := mail.ReadMessage(strings.NewReader(string(p.Message)))
	if err != nil {
		t.Fatal(err)
	}
	a, err := m.Header.AddressList("To")
	if err != nil || len(a) != 1 || a[0].Name != "Анна \"Мельник" || a[0].Address != "anna@example.com" || p.To != "anna@example.com" {
		t.Fatal(a, err, p.To)
	}
	if first, last := splitName("  Олена  Коваль-Гнатюк {x}\n"); first != "Олена" || last != "Коваль-Гнатюк x" {
		t.Error(first, last)
	}
}

// A new user gets their access by mail only when asked to.
func TestUserCreateMail(t *testing.T) {
	s, f := twoClients(t)
	_ = s.setSetting(billingKey, BillingSettings{From: "panel@example.com"})
	create := func(body string) string {
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		w := httptest.NewRecorder()
		s.handleUserCreate(w, r.WithContext(context.WithValue(r.Context(), ctxUser, tAdmin)))
		if w.Code != 201 {
			t.Fatal(w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	if out := create(`{"login":"quiet","role":"admin","email":"q@example.com"}`); strings.Contains(out, "mailed") || len(f.all("mail.send")) != 0 {
		t.Fatal("mail sent unasked", out)
	}
	out := create(`{"login":"vira","role":"admin","email":"v@example.com","password":"correct-horse-battery-9","send_access":true}`)
	if sendmailPath() == "" {
		if !strings.Contains(out, `"mailed":false`) {
			t.Fatal(out)
		}
		return
	}
	sent := f.all("mail.send")
	if !strings.Contains(out, `"mailed":true`) || len(sent) != 1 {
		t.Fatal(out, len(sent))
	}
	var p agent.MailSendParams
	_ = json.Unmarshal([]byte(sent[0]), &p)
	if p.To != "v@example.com" || !strings.Contains(string(p.Message), "correct-horse-battery-9") {
		t.Fatal(p.To, string(p.Message))
	}
}

// Signing in by cookie and by token read the whole user.
func TestSessionAndTokenUser(t *testing.T) {
	s := testServer(t,
		`INSERT INTO users (id, login, role, password_hash, first_name, phone) VALUES (1, 'root', 'admin', 'x', 'Олена', '+380671234567')`,
		`INSERT INTO sessions (token_hash, user_id, expires_at, last_seen_at) VALUES ('`+auth.HashToken("cookie")+`', 1, unixepoch() + 100, unixepoch())`,
		`INSERT INTO api_tokens (user_id, name, token_hash, prefix) VALUES (1, 'x', '`+auth.HashToken("token")+`', 'p')`)
	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(&http.Cookie{Name: cookieName, Value: "cookie"})
	u, _, pending, err := s.lookupSession(r)
	if err != nil || pending || u.Login != "root" || u.FirstName != "Олена" || u.Phone == "" {
		t.Fatal(u, pending, err)
	}
	u, err = s.lookupToken(httptest.NewRequest("GET", "/", nil), "token")
	if err != nil || !u.ViaToken || u.FirstName != "Олена" {
		t.Fatal(u, err)
	}
}
