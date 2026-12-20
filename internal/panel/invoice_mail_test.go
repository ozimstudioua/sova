package panel

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/mail"
	"strings"
	"testing"

	"sova/internal/agent"
)

func TestInvoiceEmailMerchantAndRetry(t *testing.T) {
	s := testServer(t, append(billingSeed(),
		"INSERT INTO users(id,login,role,password_hash,email) VALUES(1,'root','admin','x',''),(8,'partner','user','x','merchant@example.org'),(9,'another','user','x','')",
		"INSERT INTO billing_shops(id,reseller,title,capacity) VALUES(42,8,'Partner Store',10),(43,9,'Other',10)",
		"INSERT INTO hosting_plans(id,shop,name,price) VALUES(3,42,'42:Start',7500)",
		"UPDATE users SET shop=42,email='olena@example.org',plan_id=3 WHERE id=7",
	)...)
	f := withMail(t, s)
	enableTestShop(t, s)
	if err := s.setSetting(billingKey, BillingSettings{Enabled: true, From: "billing@example.org", Currency: "UAH", Message: "HOST_BANK", PanelURL: "https://panel.example.org"}); err != nil {
		t.Fatal(err)
	}
	set := func(m PayOnline) {
		t.Helper()
		if err := s.setSetting(merchantKey(42), m); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.setSetting(payOnlineKey, PayOnline{Manual: true, PayPal: payKeys{On: true, ID: "host", Secret: "host-secret"}}); err != nil {
		t.Fatal(err)
	}
	shopMethods := PayOnline{Manual: true, Message: "SHOP_BANK {login} {plan} {price}", LiqPay: payKeys{On: true, ID: "partner", Secret: "merchant-secret"}, Mono: payKeys{On: true, Secret: "merchant-token"}}
	set(shopMethods)
	code, out := as(s.handleBillingInvoice, payAdmin, "POST", `{"months":3,"shop":42,"send_email":true}`, "id", "7")
	if code != 200 || out["mail_status"] != "queued" || out["amount"] != float64(22500) {
		t.Fatal(code, out)
	}
	number := out["number"].(string)
	id := fmt.Sprint(out["id"])
	last := func(want int) string {
		t.Helper()
		sent := f.all("mail.send")
		if len(sent) != want {
			t.Fatalf("got %d mail submissions, want %d", len(sent), want)
		}
		var p agent.MailSendParams
		if err := json.Unmarshal([]byte(sent[want-1]), &p); err != nil || p.To != "olena@example.org" || p.Sender != "billing@example.org" {
			t.Fatal("incorrect recipient or sender", err)
		}
		m, err := mail.ReadMessage(bytes.NewReader(p.Message))
		if err != nil {
			t.Fatal(err)
		}
		decoded := parts(t, m.Header.Get("Content-Type"), m.Body)
		msg := string(decoded["text/plain"]) + "\n" + string(decoded["text/html"])
		for _, bad := range []string{"HOST_BANK", "PayPal", "merchant-secret", "merchant-token", "host-secret"} {
			if strings.Contains(msg, bad) {
				t.Fatal("wrong merchant or secret in mail")
			}
		}
		return msg
	}
	msg := last(1)
	for _, part := range []string{number, "SHOP_BANK olena Start 75", "225", "Partner Store", "https://panel.example.org/payment?invoice=" + number, "LiqPay", "monopay"} {
		if !strings.Contains(msg, part) {
			t.Fatalf("missing %q", part)
		}
	}
	body := fmt.Sprintf(`{"number":%q,"shop":42}`, number)
	if code, _ := as(s.handlePro, &User{ID: 9, Role: "user"}, "POST", body, "action", "send-invoice", "id", id); code != 404 {
		t.Fatal("foreign access", code)
	}
	if code, _ := as(s.handleBillingInvoice, payAdmin, "POST", `{"months":1,"shop":0,"send_email":true}`, "id", "7"); code != 409 {
		t.Fatal("stale merchant", code)
	}
	if code, _ := as(s.handleInvoiceSend, payAdmin, "POST", `{"number":"stale","shop":42}`, "id", id); code != 409 {
		t.Fatal("stale invoice", code)
	}
	s.must(t, "UPDATE hosting_plans SET price=49000 WHERE id=3")
	if code, out := as(s.handlePro, payOther, "POST", body, "action", "send-invoice", "id", id); code != 200 || out["mail_status"] != "queued" {
		t.Fatal(code, out)
	}
	if !strings.Contains(last(2), "SHOP_BANK olena Start 75") {
		t.Fatal("recalculated invoice")
	}
	shopMethods.Manual = false
	set(shopMethods)
	s.must(t, "INSERT INTO sysusers(id,name,panel_user_id) VALUES(1,'shop',8)")
	s.must(t, "INSERT INTO sites(id,domain,sysuser_id,doc_root,mode,enabled) VALUES(1,'shop.example.org',1,'billing','billing',1)")
	s.must(t, "UPDATE billing_shops SET site=1 WHERE id=42")
	retry := func(want string) {
		t.Helper()
		code, out := as(s.handleInvoiceSend, payAdmin, "POST", body, "id", id)
		if code != 200 || out["mail_status"] != want {
			t.Fatal(code, out)
		}
		s.want(t, 1, "SELECT count(*) FROM invoices WHERE number=? AND status='unpaid' AND mail_status=? AND mail_at>0", number, want)
	}
	retry("queued")
	online := last(3)
	if strings.Contains(online, "SHOP_BANK") || !strings.Contains(online, "LiqPay") || !strings.Contains(online, "https://shop.example.org/?invoice="+number+"#account") {
		t.Fatal("online only payment options or shop link")
	}
	s.want(t, 0, "SELECT count(*) FROM online_payments")
	s.must(t, "UPDATE billing_shops SET enabled=0 WHERE id=42")
	retry("unavailable")
	s.must(t, "UPDATE billing_shops SET enabled=1 WHERE id=42")
	s.must(t, "UPDATE users SET email='' WHERE id=7")
	retry("no_email")
	s.must(t, "UPDATE users SET email='olena@example.org' WHERE id=7")
	f.mu.Lock()
	f.fail["mail.send"] = "rejected"
	f.mu.Unlock()
	retry("failed")
	last(4)
	s.want(t, 1, "SELECT COUNT(*) FROM invoices")
	s.want(t, 1, "SELECT COUNT(*) FROM audit WHERE action='billing.invoice_mail' AND target=? AND details='failed' AND ok=0", number)
	for _, st := range []string{"claimed", "cancelled", "paid"} {
		s.must(t, "UPDATE invoices SET status='"+st+"'")
		if code, _ := as(s.handleInvoiceSend, payAdmin, "POST", body, "id", id); code != 409 {
			t.Fatal("closed invoice", st, code)
		}
	}
	last(4)
}

func TestClusterInvoiceEmail(t *testing.T) {
	s, _ := twoClients(t)
	f := withMail(t, s)
	h := clusterNode(t, s)
	if err := s.setSetting(billingKey, BillingSettings{Enabled: true, Currency: "EUR", Message: "SERVER_BANK {login}"}); err != nil {
		t.Fatal(err)
	}
	s.must(t, "INSERT INTO hosting_plans(id,name,price) VALUES(1,'Pro',1200)")
	s.must(t, "UPDATE users SET email='anna@example.org',plan_id=1 WHERE id=7")
	const key = "sova_cluster.test"
	raw := clusterCall(t, h, key, "cluster/invoice/7", `{"months":1,"send_email":false}`, 200)
	if len(f.all("mail.send")) != 0 {
		t.Fatal("requested invoice only")
	}
	var x Invoice
	if json.Unmarshal([]byte(raw), &x) != nil || x.Number == "" {
		t.Fatal(raw)
	}
	body := fmt.Sprintf(`{"number":%q,"shop":0}`, x.Number)
	endpoint := fmt.Sprintf("cluster/send-invoice/%d", x.ID)
	clusterCall(t, h, "sova_api", endpoint, body, 403)
	raw = clusterCall(t, h, key, endpoint, body, 200)
	if !strings.Contains(raw, `"mail_status":"queued"`) || len(f.all("mail.send")) != 1 {
		t.Fatal(raw)
	}
	var p agent.MailSendParams
	if json.Unmarshal([]byte(f.all("mail.send")[0]), &p) != nil || !strings.Contains(string(p.Message), "SERVER_BANK anna") {
		t.Fatal("direct merchant")
	}
	f.mu.Lock()
	f.fail["mail.send"] = "rejected"
	f.mu.Unlock()
	raw = clusterCall(t, h, key, "cluster/invoice/7", `{"months":2,"send_email":true}`, 200)
	if !strings.Contains(raw, `"mail_status":"failed"`) {
		t.Fatal(raw)
	}
	s.want(t, 1, "SELECT count(*) FROM invoices WHERE status='unpaid' AND amount=2400 AND mail_status='failed'")
}
