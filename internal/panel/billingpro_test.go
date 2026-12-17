package panel

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sova/internal/auth"
)

func TestBillingPro(t *testing.T) {
	s := testServer(t, append(billingSeed(), "INSERT INTO users (id,login,role,password_hash) VALUES (8,'other','user','x')", "UPDATE hosting_plans SET sites=5 WHERE id=1")...)
	b := s.billing()
	b.Currency = "USD"
	b.Enabled = true
	b.Orders = true
	if err := s.setSetting(billingKey, b); err != nil {
		t.Fatal(err)
	}
	if code, _ := as(s.handlePro, payUser, "GET", ""); code != 403 {
		t.Fatal("missing license", code)
	}
	pub, priv, _ := ed25519.GenerateKey(nil)
	oldKey, oldDir := supportPublicKey, modulesDir
	supportPublicKey, modulesDir = base64.StdEncoding.EncodeToString(pub), t.TempDir()
	defer func() { supportPublicKey, modulesDir = oldKey, oldDir }()
	dir := filepath.Join(modulesDir, "billingpro")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "module.json"), []byte(`{"name":"billingpro","version":"0.1.0","clients":true}`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := s.setSetting(licenseKey, signLicense(priv, s.panelID(), map[string]string{"billingpro": "2099-01-01"})); err != nil {
		t.Fatal(err)
	}
	if code, _ := as(s.handlePro, payUser, "GET", ""); code != 403 {
		t.Fatal("ordinary user gained access")
	}
	call := func(u *User, action string, id int64, body string, want int) map[string]any {
		t.Helper()
		method := "POST"
		if action == "" {
			method = "GET"
		}
		code, out := as(s.handlePro, u, method, body, "action", action, "id", fmt.Sprint(id))
		if code != want {
			t.Fatalf("%s %s returned %d %v", u.Login, action, code, out)
		}
		return out
	}
	for _, u := range []*User{payUser, payOther} {
		call(payAdmin, "grant", u.ID, `{"enabled":true,"capacity":1,"template":1}`, 200)
		if s.shopID(u.ID) == 0 {
			t.Fatal("grant")
		}
		call(u, "plan", 0, `{"plan":{"name":"Start","price":3000,"public":true}}`, 400)
		call(u, "plan", 0, `{"plan":{"name":"Start","price":3000,"public":true,"sites":3,"ssh":"shell"}}`, 200)
		if plans := s.offers(s.shopID(u.ID)); len(plans) != 1 || plans[0].Name != "Start" || plans[0].SSH == "shell" {
			t.Fatal(plans)
		}
	}
	if len(s.publicPlans()) != 2 || call(payUser, "", 0, "", 200)["limits"] == nil {
		t.Fatal("catalogue")
	}
	limits := call(payUser, "", 0, "", 200)["limits"].(map[string]any)
	if len(limits) != 8 || limits["sites"] != float64(5) {
		t.Fatal(limits)
	}
	call(payUser, "site", 0, `{"domain":"billing.olena.example"}`, 201)
	call(payUser, "site", 0, `{"domain":"again.olena.example"}`, 409)
	var count int
	if err := s.db.QueryRow("SELECT count(*) FROM sites s JOIN billing_shops b ON s.id=b.site JOIN sysusers su ON su.id=s.sysuser_id WHERE s.mode='billing' AND su.panel_user_id=b.reseller AND b.reseller=7").Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
	if owner, err := s.portalShop("billing.olena.example"); err != nil || owner != s.shopID(7) {
		t.Fatal(owner, err)
	}
	s.want(t, 1, "SELECT count(*) FROM tasks WHERE kind='ssl.issue'")
	call(payUser, "post", 0, `{"kind":"news","title":"Hello","body":"Text","published":true}`, 200)
	call(payUser, "post", 0, `{"kind":"page","title":"Hidden","body":"Text"}`, 200)
	call(payOther, "remove", 1, "{}", 404)
	call(payUser, "promo", 0, `{"code":"welcome","discount":25,"remaining":1}`, 200)
	scoped := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			r.RemoteAddr = "192.0.2.69:443"
			r.Host = "billing.olena.example"
			r.URL.Path = "/api/billing/portal"
			if r.Method == "POST" {
				r.URL.Path += "/order"
			}
			s.portalHandler(h).ServeHTTP(w, r)
		}
	}
	t.Cleanup(func() { orderLimiter().Reset("192.0.2.69") })
	code, out := as(scoped(s.handlePortal), payUser, "GET", "")
	if code != 200 || len(out["posts"].([]any)) != 1 {
		t.Fatal(code, out)
	}
	order := func(plan int64, want int) {
		t.Helper()
		body := fmt.Sprintf(`{"plan_id":%d,"email":"test@host.example","login":"newclient","password":"example-password","name":"Client","promo":"Welcome"}`, plan)
		code, out := as(scoped(s.handlePortalOrder), payUser, "POST", body)
		if code != want {
			t.Fatal(code, out)
		}
	}
	order(1, 400)
	order(s.offers(s.shopID(8))[0].ID, 400)
	plan := s.offers(s.shopID(7))[0].ID
	order(plan, 200)
	order(plan, 400)
	call(payOther, "accept", 1, "{}", 404)
	call(payOther, "reject", 1, "{}", 404)
	b.Currency = "EUR"
	if err := s.setSetting(billingKey, b); err != nil {
		t.Fatal(err)
	}
	out = call(payUser, "accept", 1, "{}", 200)
	s.want(t, 1, "SELECT count(*) FROM invoices WHERE currency=? AND amount=2250", priceCurrency("USD"))
	if out["password"] != "" {
		t.Fatal("password disclosure")
	}
	var uid int64
	var hash string
	var amount int
	if err := s.db.QueryRow("SELECT u.id,u.password_hash,i.amount FROM users u JOIN invoices i ON i.user_id=u.id WHERE u.shop=(SELECT id FROM billing_shops WHERE reseller=7)").Scan(&uid, &hash, &amount); err != nil || amount != 2250 || !auth.CheckPassword(hash, "example-password") {
		t.Fatal(err, amount)
	}
	if code, _ := as(s.handleUserUpdate, payAdmin, "PATCH", `{"plan_id":1}`, "id", fmt.Sprint(uid)); code != 400 {
		t.Fatal("foreign admin assignment", code)
	}
	r := httptest.NewRequest("GET", "/", nil)
	for _, id := range []int64{0, s.shopID(7), s.shopID(8)} {
		if s.portalMember(r.WithContext(context.WithValue(r.Context(), shopContext{}, id)), uid) != (id == s.shopID(7)) {
			t.Fatal("wrong portal", id)
		}
	}
	if _, _, err := s.changePlan(uid, 1); err != errPlan {
		t.Fatal("foreign plan", err)
	}
	call(payOther, "access", uid, `{"enabled":false}`, 404)
	call(payOther, "invoice", uid, `{"months":1}`, 404)
	call(payUser, "invoice", uid, `{"months":2}`, 200)
	call(payUser, "access", uid, `{"enabled":false}`, 200)
	call(payUser, "access", uid, `{"enabled":true}`, 200)
	call(payUser, "brand", 0, `{"title":"Olena Host","color":"#4065ab","intro":"Welcome"}`, 200)
	code, out = as(scoped(s.handlePortal), payUser, "GET", "")
	if code != 200 || out["intro"] != "Welcome" {
		t.Fatal(code, out)
	}
	if code, out = as(scoped(s.handlePortal), payUser, "GET", ""); code != 200 || strings.Contains(fmt.Sprint(out), "pw_hash") {
		t.Fatal(code, out)
	}
	call(payAdmin, "grant", 7, `{"enabled":false,"capacity":1,"template":1}`, 200)
	call(payUser, "", 0, "", 403)
	if code, _ = as(scoped(s.handlePortal), payUser, "GET", ""); code != 404 {
		t.Fatal("disabled portal", code)
	}
	call(payAdmin, "grant", 7, `{"enabled":true,"capacity":1,"template":1}`, 200)
	if err := s.setSetting(licenseKey, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.portalShop("billing.olena.example"); err == nil {
		t.Fatal("unlicensed portal")
	}
}
