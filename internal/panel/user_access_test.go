package panel

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"sova/internal/agent"
)

// "Send access" gives a new password and mails it; the old sessions end.
func TestUserSendAccess(t *testing.T) {
	s, f := twoClients(t)
	_ = s.setSetting(billingKey, BillingSettings{From: "panel@example.com"})
	s.must(t, "UPDATE users SET email = 'anna@example.com' WHERE id = 7")
	s.must(t, "INSERT INTO sessions (token_hash, user_id, expires_at) VALUES ('h', 7, unixepoch() + 3600)")
	var before string
	_ = s.db.QueryRow("SELECT password_hash FROM users WHERE id = 7").Scan(&before)
	send := func(id string) (int, string) {
		r := httptest.NewRequest("POST", "/", nil)
		r.SetPathValue("id", id)
		w := httptest.NewRecorder()
		s.handleUserSendAccess(w, r.WithContext(context.WithValue(r.Context(), ctxUser, tAdmin)))
		return w.Code, w.Body.String()
	}
	if code, _ := send("999"); code != 404 {
		t.Fatal("no such user", code)
	}
	code, out := send("7")
	if !s.canMail() {
		if code != 409 {
			t.Fatal(code, out)
		}
		s.want(t, 1, "SELECT count(*) FROM users WHERE id = 7 AND password_hash = ?", before)
		return
	}
	if code != 200 || !strings.Contains(out, `"mailed":true`) || strings.Contains(out, "password") {
		t.Fatal(code, out)
	}
	s.want(t, 0, "SELECT count(*) FROM users WHERE id = 7 AND password_hash = ?", before)
	s.want(t, 0, "SELECT count(*) FROM sessions WHERE user_id = 7")
	sent := f.all("mail.send")
	var p agent.MailSendParams
	_ = json.Unmarshal([]byte(sent[len(sent)-1]), &p)
	if p.To != "anna@example.com" {
		t.Fatal(p.To)
	}
	// Without an address there is nothing to send to, and nothing changes.
	s.must(t, "UPDATE users SET email = '' WHERE id = 7")
	if code, out := send("7"); code != 409 || !strings.Contains(out, "access_no_email") {
		t.Fatal(code, out)
	}
}

// An invoice for a client without a plan, or on a free one, says so.
func TestInvoiceNeedsPaidPlan(t *testing.T) {
	s, _ := twoClients(t)
	s.must(t, "UPDATE users SET plan_id = NULL, plan_next = NULL WHERE id = 7")
	issue := func() (int, string) {
		r := httptest.NewRequest("POST", "/", strings.NewReader(`{"months":12}`))
		r.SetPathValue("id", "7")
		w := httptest.NewRecorder()
		s.handleBillingInvoice(w, r.WithContext(context.WithValue(r.Context(), ctxUser, tAdmin)))
		return w.Code, w.Body.String()
	}
	if code, out := issue(); code != 409 || !strings.Contains(out, "billing_no_plan") {
		t.Fatal(code, out)
	}
	s.must(t, "INSERT INTO hosting_plans (id, name, price) VALUES (50, 'Free', 0)")
	s.must(t, "UPDATE users SET plan_id = 50 WHERE id = 7")
	if code, out := issue(); code != 409 || !strings.Contains(out, "billing_free_plan") {
		t.Fatal(code, out)
	}
}
