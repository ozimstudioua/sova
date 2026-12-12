package panel

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakePay stands in for the three payment systems and the bank's rates.
type fakePay struct {
	sync.Mutex
	status   string // what the provider says of every payment
	amount   int    // 0: as it was asked for
	asked    int
	currency string
	captures int
	calls    int
}

func (f *fakePay) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.Lock()
	defer f.Unlock()
	f.calls++
	raw, _ := io.ReadAll(r.Body)
	say := func(code int, v any) { w.WriteHeader(code); _ = json.NewEncoder(w).Encode(v) }
	sum := f.asked
	if f.amount != 0 {
		sum = f.amount
	}
	p := r.URL.Path
	switch {
	case p == "/nbu":
		say(200, []map[string]any{{"cc": "EUR", "rate": 50.0}, {"cc": "USD", "rate": 40.0}})
	case strings.HasPrefix(p, "/api/merchant/") && r.Header.Get("X-Token") != "mono-token":
		say(403, map[string]string{"errCode": "FORBIDDEN"})
	case p == "/api/merchant/details":
		say(200, map[string]string{"merchantId": "x"})
	case p == "/api/merchant/invoice/create":
		var in struct{ Amount, Ccy int }
		_ = json.Unmarshal(raw, &in)
		f.asked = in.Amount
		say(200, map[string]string{"invoiceId": "inv1", "pageUrl": "https://pay.example/inv1"})
	case p == "/api/merchant/invoice/status":
		say(200, map[string]any{"invoiceId": "inv1", "status": f.status, "amount": sum, "ccy": 980})
	case p == "/api/request":
		v, _ := base64.StdEncoding.DecodeString(formValue(string(raw), "data"))
		var in map[string]any
		_ = json.Unmarshal(v, &in)
		if in["public_key"] != "live_good" && in["public_key"] != "sandbox_good" {
			say(200, map[string]string{"status": "error", "err_code": "public_key_not_found"})
			return
		}
		say(200, map[string]any{"status": f.status, "amount": float64(sum) / 100, "currency": f.currency, "order_id": in["order_id"]})
	case p == "/v1/oauth2/token":
		if id, pw, _ := r.BasicAuth(); id != "client-id" || pw != "client-secret" {
			say(401, map[string]string{"error": "invalid_client"})
			return
		}
		say(200, map[string]string{"access_token": "t"})
	case p == "/v2/checkout/orders":
		var in struct {
			Units []struct {
				Amount struct {
					Currency string `json:"currency_code"`
					Value    string `json:"value"`
				} `json:"amount"`
			} `json:"purchase_units"`
		}
		_ = json.Unmarshal(raw, &in)
		f.currency = in.Units[0].Amount.Currency
		var v json.Number = json.Number(in.Units[0].Amount.Value)
		n, _ := v.Float64()
		f.asked = hundredths(n)
		say(200, map[string]any{"id": "PP1", "status": "PAYER_ACTION_REQUIRED", "links": []map[string]string{{"rel": "payer-action", "href": "https://paypal.example/PP1"}}})
	case p == "/v2/checkout/orders/PP1", p == "/v2/checkout/orders/PP1/capture":
		if strings.HasSuffix(p, "/capture") {
			f.captures++
			f.status = "COMPLETED"
		}
		out := map[string]any{"id": "PP1", "status": f.status}
		if f.status == "COMPLETED" {
			out["purchase_units"] = []any{map[string]any{"payments": map[string]any{"captures": []any{map[string]any{"status": "COMPLETED", "amount": map[string]string{"currency_code": f.currency, "value": decimal(sum)}}}}}}
		}
		say(200, out)
	default:
		say(404, map[string]string{"name": "NOT_FOUND"})
	}
}

func formValue(body, key string) string {
	r := httptest.NewRequest("POST", "/", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return r.FormValue(key)
}

func payServer(t *testing.T) (*Server, *fakePay) {
	t.Helper()
	f := &fakePay{currency: "UAH"}
	srv := httptest.NewServer(f)
	was := []string{liqpayBase, monoBase, paypalBase, paypalSandboxBase, nbuURL}
	liqpayBase, monoBase, paypalBase, paypalSandboxBase, nbuURL = srv.URL, srv.URL, srv.URL, srv.URL, srv.URL+"/nbu"
	nbu.rates, nbu.next = nil, time.Time{}
	t.Cleanup(func() {
		srv.Close()
		liqpayBase, monoBase, paypalBase, paypalSandboxBase, nbuURL = was[0], was[1], was[2], was[3], was[4]
		nbu.rates, nbu.next = nil, time.Time{}
	})
	s := testServer(t, append(billingSeed(), `INSERT INTO users (id, login, role, password_hash) VALUES (1, 'root', 'admin', 'x'), (8, 'other', 'user', 'x')`)...)
	b := s.billing()
	b.Enabled, b.Currency = true, "грн"
	if err := s.setSetting("billing", b); err != nil {
		t.Fatal(err)
	}
	if err := s.setSetting(payOnlineKey, PayOnline{Manual: true, LiqPay: payKeys{On: true, ID: "live_good", Secret: "private"}, Mono: payKeys{On: true, Secret: "mono-token"}, PayPal: payKeys{On: true, ID: "client-id", Secret: "client-secret"}}); err != nil {
		t.Fatal(err)
	}
	return s, f
}

// as calls a handler as a user.
func as(h http.HandlerFunc, u *User, method, body string, path ...string) (int, map[string]any) {
	r := httptest.NewRequest(method, "https://panel.example/x", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(path); i += 2 {
		r.SetPathValue(path[i], path[i+1])
	}
	w := httptest.NewRecorder()
	h(w, r.WithContext(context.WithValue(r.Context(), ctxUser, u)))
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

var (
	payAdmin = &User{ID: 1, Login: "root", Role: "admin"}
	payUser  = &User{ID: 7, Login: "olena", Role: "user"}
	payOther = &User{ID: 8, Login: "other", Role: "user"}
)

func newBill(t *testing.T, s *Server) *Invoice {
	t.Helper()
	_, _, until := s.testUser(t)
	x, err := s.renewInvoice(7, until)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

func invoiceStatus(t *testing.T, s *Server, id int64) string {
	t.Helper()
	x, err := s.invoice(id)
	if err != nil {
		t.Fatal(err)
	}
	return x.Status
}

// Each provider: nothing is recorded until it says the money is there, and
// then once.
func TestPayOnlineProviders(t *testing.T) {
	for _, c := range []struct {
		provider, wait, paid string
		amount               int
		currency             string
	}{
		{"liqpay", "processing", "success", 10000, "UAH"},
		{"liqpay", "wait_accept", "wait_compensation", 10000, "UAH"},
		{"mono", "processing", "success", 10000, "UAH"},
		{"paypal", "PAYER_ACTION_REQUIRED", "APPROVED", 200, "EUR"},
	} {
		s, f := payServer(t)
		x := newBill(t, s)
		_, _, before := s.testUser(t)
		f.asked = x.Amount
		code, out := as(s.handleInvoicePay, payUser, "POST", `{"provider":"`+c.provider+`"}`, "id", itoa(x.ID))
		if code != 200 || out["url"] == "" {
			t.Fatal(c.provider, code, out)
		}
		p := s.onlinePayments(`WHERE invoice_id = ?`, x.ID)
		if len(p) != 1 || p[0].Amount != c.amount || p[0].Currency != c.currency {
			t.Fatal(c.provider, p)
		}
		// Pressed twice: the same payment.
		if _, again := as(s.handleInvoicePay, payUser, "POST", `{"provider":"`+c.provider+`"}`, "id", itoa(x.ID)); again["url"] != out["url"] || len(s.onlinePayments(``)) != 1 {
			t.Fatal(c.provider, "a second payment", again)
		}
		f.status = c.wait
		if _, r := as(s.handlePayCheck, payUser, "POST", `{}`, "id", itoa(p[0].ID)); r["status"] != "created" || invoiceStatus(t, s, x.ID) != "unpaid" {
			t.Fatal(c.provider, "paid too early", r)
		}
		f.status = c.paid
		if code, _ := as(s.handlePayCheck, payOther, "POST", `{}`, "id", itoa(p[0].ID)); code != 404 {
			t.Fatal("another client's payment", code)
		}
		var wg sync.WaitGroup
		for i := 0; i < 5; i++ {
			wg.Add(1)
			go func() { defer wg.Done(); s.settleOnline(context.Background(), p[0].ID) }()
		}
		wg.Wait()
		s.settleOnline(context.Background(), p[0].ID)
		_, _, after := s.testUser(t)
		if invoiceStatus(t, s, x.ID) != "paid" || len(s.payments(7, 9)) != 1 {
			t.Fatal(c.provider, "not paid once", s.payments(7, 9))
		}
		if d := (after - before) / 86400; d < 27 || d > 32 {
			t.Fatal(c.provider, "extended by", d)
		}
		if c.provider == "paypal" && f.captures != 1 {
			t.Fatal("captures", f.captures)
		}
		if code, _ := as(s.handleInvoicePay, payUser, "POST", `{"provider":"`+c.provider+`"}`, "id", itoa(x.ID)); code != 409 {
			t.Fatal("a paid invoice can be paid again", code)
		}
	}
}

// Another sum, or an invoice closed meanwhile: a person decides.
func TestPayOnlineReview(t *testing.T) {
	s, f := payServer(t)
	x := newBill(t, s)
	as(s.handleInvoicePay, payUser, "POST", `{"provider":"mono"}`, "id", itoa(x.ID))
	p := s.onlinePayments(``)[0]
	f.status, f.amount = "success", 100
	if st := s.settleOnline(context.Background(), p.ID); st != "review" || invoiceStatus(t, s, x.ID) != "unpaid" {
		t.Fatal("short payment", st)
	}

	s, f = payServer(t)
	x = newBill(t, s)
	as(s.handleInvoicePay, payUser, "POST", `{"provider":"mono"}`, "id", itoa(x.ID))
	p = s.onlinePayments(``)[0]
	f.status = "success"
	if err := s.payInvoice(x, "root"); err != nil {
		t.Fatal(err)
	}
	if st := s.settleOnline(context.Background(), p.ID); st != "review" || len(s.payments(7, 9)) != 1 {
		t.Fatal("paid twice", st)
	}
	_, out := as(s.handlePayOnline, payAdmin, "GET", "")
	if len(out["review"].([]any)) != 1 {
		t.Fatal(out)
	}
	if code, _ := as(s.handlePayReviewed, payAdmin, "POST", "", "id", itoa(p.ID)); code != 200 {
		t.Fatal(code)
	}

	// PayPal approved after the invoice was closed: the money is not taken.
	s, f = payServer(t)
	x = newBill(t, s)
	as(s.handleInvoicePay, payUser, "POST", `{"provider":"paypal"}`, "id", itoa(x.ID))
	_ = s.payInvoice(x, "root")
	f.status = "APPROVED"
	s.settleOnline(context.Background(), s.onlinePayments(``)[0].ID)
	if f.captures != 0 {
		t.Fatal("money taken for a closed invoice")
	}
}

// The hook is only a reason to ask; a lie in it changes nothing.
func TestPayOnlineHook(t *testing.T) {
	s, f := payServer(t)
	x := newBill(t, s)
	as(s.handleInvoicePay, payUser, "POST", `{"provider":"liqpay"}`, "id", itoa(x.ID))
	p := s.onlinePayments(``)[0]
	f.status = "processing"
	hook := func(key string) int {
		r := httptest.NewRequest("POST", "/hooks/pay/"+key, strings.NewReader(`data=success&signature=x`))
		r.SetPathValue("key", key)
		w := httptest.NewRecorder()
		s.handlePayHook(w, r)
		return w.Code
	}
	if hook("nope") != 404 || hook(p.Key) != 200 {
		t.Fatal("hook")
	}
	time.Sleep(200 * time.Millisecond)
	if invoiceStatus(t, s, x.ID) != "unpaid" {
		t.Fatal("believed the hook")
	}
	f.Lock()
	f.status, f.asked = "success", x.Amount
	f.Unlock()
	_, _ = s.db.Exec(`UPDATE online_payments SET checked_at = 0`)
	hook(p.Key)
	for i := 0; i < 50 && invoiceStatus(t, s, x.ID) != "paid"; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if invoiceStatus(t, s, x.ID) != "paid" {
		t.Fatal("the hook did not lead to a check")
	}
}

// The loop finds the money when nobody called.
func TestPayOnlineRound(t *testing.T) {
	s, f := payServer(t)
	x := newBill(t, s)
	as(s.handleInvoicePay, payUser, "POST", `{"provider":"mono"}`, "id", itoa(x.ID))
	f.status = "success"
	s.onlineRound(context.Background())
	if invoiceStatus(t, s, x.ID) != "paid" {
		t.Fatal("not found by the loop")
	}
}

func TestPayOnlineSettings(t *testing.T) {
	s, _ := payServer(t)
	if code, out := as(s.handlePayOnlineSet, payAdmin, "PUT", `{"on":true,"secret":"wrong-token"}`, "name", "mono"); code != 400 {
		t.Fatal("wrong keys accepted", out)
	}
	code, out := as(s.handlePayOnlineSet, payAdmin, "PUT", `{"on":false,"secret":"`+secretMask+`"}`, "name", "mono")
	raw, _ := json.Marshal(out)
	if code != 200 || strings.Contains(string(raw), "mono-token") || strings.Contains(string(raw), "client-secret") || strings.Contains(string(raw), "private") {
		t.Fatal("secrets shown", code, string(raw))
	}
	if p := s.payOnline(); p.Mono.On || p.Mono.Secret != "mono-token" {
		t.Fatal("switched off must keep the keys", p.Mono)
	}
	for _, n := range []string{"liqpay", "paypal"} {
		as(s.handlePayOnlineSet, payAdmin, "PUT", `{"on":false}`, "name", n)
	}
	if code, _ := as(s.handlePayOnlineSet, payAdmin, "PUT", `{"on":false}`, "name", "manual"); code != 400 {
		t.Fatal("no way to pay left")
	}
	x := newBill(t, s)
	if code, _ := as(s.handleInvoicePay, payUser, "POST", `{"provider":"mono"}`, "id", itoa(x.ID)); code != 409 {
		t.Fatal("a method that is off works", code)
	}
}

func TestLiqpaySign(t *testing.T) {
	// The example in LiqPay's documentation is checked by its hash alone:
	// the signature covers exactly the data that is sent.
	d, sig := liqpaySign(payKeys{ID: "sandbox_x", Secret: "y"}, map[string]any{"action": "pay"})
	raw, err := base64.StdEncoding.DecodeString(d)
	if err != nil || !strings.Contains(string(raw), `"version":7`) || len(sig) != 44 {
		t.Fatal(string(raw), sig)
	}
}

// Every provider is asked for the right sum in the right currency, whatever
// the invoice is in, also after the administrator changes the currency.
func TestPayOnlineCurrencies(t *testing.T) {
	for _, c := range []struct {
		price, provider string
		amount          int
		currency        string
	}{
		{"грн", "liqpay", 10000, "UAH"}, {"$", "liqpay", 10000, "USD"}, {"€", "liqpay", 10000, "EUR"},
		{"грн", "mono", 10000, "UAH"}, {"$", "mono", 400000, "UAH"}, {"€", "mono", 500000, "UAH"},
		{"грн", "paypal", 200, "EUR"}, {"$", "paypal", 10000, "USD"}, {"€", "paypal", 10000, "EUR"},
	} {
		s, f := payServer(t)
		b := s.billing()
		b.Currency = c.price
		_ = s.setSetting("billing", b)
		x := newBill(t, s)
		// Changed after the invoice was made: the invoice keeps its own.
		b.Currency = map[string]string{"грн": "€", "$": "грн", "€": "$"}[c.price]
		_ = s.setSetting("billing", b)
		_, out := as(s.handleInvoicePay, payUser, "POST", `{"provider":"`+c.provider+`"}`, "id", itoa(x.ID))
		p := s.onlinePayments(``)
		if len(p) != 1 || p[0].Amount != c.amount || p[0].Currency != c.currency {
			t.Fatal(c, p, out)
		}
		if c.provider == "liqpay" {
			u, _ := url.Parse(out["url"].(string))
			raw, _ := base64.StdEncoding.DecodeString(u.Query().Get("data"))
			if !strings.Contains(string(raw), `"amount":100.00,"currency":"`+c.currency+`"`) {
				t.Fatal(c, string(raw))
			}
		}
		if c.provider != "liqpay" && f.asked != c.amount {
			t.Fatal(c, "asked for", f.asked)
		}
		f.status, f.currency, f.asked = map[string]string{"liqpay": "success", "mono": "success", "paypal": "APPROVED"}[c.provider], c.currency, c.amount
		if st := s.settleOnline(context.Background(), p[0].ID); st != "paid" {
			t.Fatal(c, st)
		}
		if l := s.payments(7, 5); len(l) != 1 || l[0].Currency != c.price || l[0].Amount != 10000 {
			t.Fatal(c, l)
		}
	}
}

func TestBillingCurrency(t *testing.T) {
	s, _ := payServer(t)
	set := func(v string) int {
		b := s.billing()
		b.Currency = v
		raw, _ := json.Marshal(b)
		code, _ := as(s.handleBillingSettings, payAdmin, "PUT", string(raw))
		return code
	}
	for v, want := range map[string]string{"USD": "$", "€": "€", "UAH": "грн", "грн.": "грн"} {
		if set(v) != 200 || s.billing().Currency != want {
			t.Fatal(v, s.billing().Currency)
		}
	}
	if set("PLN") != 400 || set("") != 400 {
		t.Fatal("a currency the list does not have")
	}
	// Typed by hand in an older version: the other settings can be saved.
	b := s.billing()
	b.Currency = "PLN"
	_ = s.setSetting("billing", b)
	if set("PLN") != 200 {
		t.Fatal("an older currency is lost")
	}
}
