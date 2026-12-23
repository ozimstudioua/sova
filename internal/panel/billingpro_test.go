package panel

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"sova/internal/agent"
	"sova/internal/auth"
)

func TestBillingPro(t *testing.T) {
	s := testServer(t, append(billingSeed(), "INSERT INTO users (id,login,role,password_hash) VALUES (8,'other','user','x')", "UPDATE hosting_plans SET sites=5 WHERE id=1")...)
	f := withMail(t, s)
	b := s.billing()
	b.Currency = "USD"
	b.Enabled = true
	b.Orders = true
	b.From = "billing@host.example"
	if err := s.setSetting(billingKey, b); err != nil {
		t.Fatal(err)
	}
	if code, _ := as(s.handlePro, payUser, "GET", ""); code != 403 {
		t.Fatal("missing license", code)
	}
	const signup = `{"role":"reseller","login":"partner","reseller":{"template":1,"capacity":15}}`
	if code, _ := as(s.handleUserCreate, payAdmin, "POST", signup); code != 403 {
		t.Fatal("unlicensed signup", code)
	}
	enableTestShop(t, s)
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
	s.must(t, "INSERT INTO users (id,login,role,password_hash) VALUES (1,'root','admin','x')")
	if code, _ := as(s.handleUserCreate, payAdmin, "POST", strings.Replace(signup, `template":1`, `template":99`, 1)); code != 400 {
		t.Fatal("bad template", code)
	}
	s.want(t, 0, "SELECT count(*) FROM users WHERE login='partner'")
	status, created := as(s.handleUserCreate, payAdmin, "POST", signup)
	if status != 201 || created["user"].(map[string]any)["role"] != "reseller" {
		t.Fatal(status, created)
	}
	partner := int64(created["user"].(map[string]any)["id"].(float64))
	roleInList := func(id int64) string {
		t.Helper()
		w := httptest.NewRecorder()
		s.handleUsers(w, httptest.NewRequest("GET", "/api/users", nil))
		var users []User
		if err := json.Unmarshal(w.Body.Bytes(), &users); err != nil {
			t.Fatal(err)
		}
		for _, u := range users {
			if u.ID == id {
				return u.Role
			}
		}
		return ""
	}
	if roleInList(partner) != "reseller" {
		t.Fatal("missing reseller role")
	}
	if code, _ := s.trashReq(payAdmin, "DELETE", fmt.Sprintf("/users/%d", partner), ""); code != 200 {
		t.Fatal(code)
	}
	if shops := call(payAdmin, "", 0, "", 200)["shops"].([]any); len(shops) != 0 {
		t.Fatal("trashed reseller", shops)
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
	if len(limits) != 18 || limits["sites"] != float64(5) || limits["dbdoctor"] != float64(0) || limits["siteaudit"] != float64(0) {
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
		// A visitor: nobody is signed in.
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "http://billing.olena.example/api/billing/portal/order", strings.NewReader(body))
		r.RemoteAddr = "192.0.2.69:443"
		s.portalHandler(http.HandlerFunc(s.handlePortalOrder)).ServeHTTP(w, r)
		if w.Code != want {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	order(1, 400)
	order(s.offers(s.shopID(8))[0].ID, 400)
	plan := s.offers(s.shopID(7))[0].ID
	order(plan, 200)
	// Nothing is made before the address is confirmed, and the promo code
	// is not spent yet.
	s.want(t, 0, "SELECT count(*) FROM users WHERE login='newclient'")
	s.want(t, 1, "SELECT count(*) FROM billing_promos WHERE remaining=1")
	order(plan, 200) // typed again: one registration waits, with a new letter
	s.want(t, 1, "SELECT count(*) FROM billing_orders WHERE status='unconfirmed'")
	token := confirmToken(t, f)
	confirm := func(token string, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "http://billing.olena.example/api/billing/portal/confirm", strings.NewReader(`{"token":"`+token+`"}`))
		r.RemoteAddr = "192.0.2.69:443"
		s.portalHandler(http.HandlerFunc(s.handleShopConfirm)).ServeHTTP(w, r)
		if w.Code != want {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	confirm(strings.Repeat("0", 48), 404)
	confirm(token, 200)
	confirm(token, 404) // once
	order(plan, 400)    // the promo code is spent now
	call(payOther, "accept", 1, "{}", 404)
	call(payOther, "reject", 1, "{}", 404)
	b.Currency = "EUR"
	if err := s.setSetting(billingKey, b); err != nil {
		t.Fatal(err)
	}
	// The account was made at registration: nothing is left to accept, and
	// hosting waits for the first payment.
	call(payUser, "accept", 1, "{}", 404)
	s.want(t, 1, "SELECT count(*) FROM invoices WHERE currency=? AND amount=2250", priceCurrency("USD"))
	s.want(t, 1, "SELECT count(*) FROM users WHERE login='newclient' AND billing_suspended=1")
	var uid int64
	var hash string
	var amount int
	if err := s.db.QueryRow("SELECT u.id,u.password_hash,i.amount FROM users u JOIN invoices i ON i.user_id=u.id WHERE u.shop=(SELECT id FROM billing_shops WHERE reseller=7)").Scan(&uid, &hash, &amount); err != nil || amount != 2250 || !auth.CheckPassword(hash, "example-password") {
		t.Fatal(err, amount)
	}
	if err := s.checkLimit(&User{ID: uid, Role: "user"}, "databases"); err != errUnpaid {
		t.Fatal("unpaid account creates", err)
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
	call(payUser, "brand", 0, `{"title":"Olena Host","color":"#4065ab","intro":"Welcome","logo":"data:image/png;base64,iVBORw0KGgo=","headline":"Hi","contacts":"a@b.example"}`, 200)
	// An older module sends no logo and texts: they stay.
	call(payUser, "brand", 0, `{"title":"Olena Host","color":"#4065ab","intro":"Welcome"}`, 200)
	s.want(t, 1, "SELECT count(*) FROM billing_shops WHERE logo!='' AND headline='Hi' AND contacts='a@b.example'")
	call(payUser, "brand", 0, `{"title":"Olena Host","color":"#4065ab","intro":"Welcome","logo":"bm90IGFuIGltYWdl"}`, 400)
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
	shop := s.shopID(7)
	if code, _ := s.trashReq(payAdmin, "DELETE", "/users/7", ""); code != 409 {
		t.Fatal("deleted with clients", code)
	}
	if code, _ := s.trashReq(payAdmin, "PATCH", "/users/7", `{"role":"user"}`); code != 409 {
		t.Fatal("demoted with clients", code)
	}
	call(payAdmin, "revoke", shop, `{"owner":7}`, 409)
	call(payAdmin, "transfer", shop, `{"owner":7,"target":8,"login":"other"}`, 409)
	s.must(t, "INSERT INTO users (id,login,role,password_hash) VALUES (25,'successor','user','x')")
	s.must(t, "INSERT INTO dns_zones(name,user_id) VALUES ('billing.olena.example',7),('olena.example',7)")
	s.must(t, "INSERT INTO sites(domain,sysuser_id,doc_root) SELECT 'private.example',sysuser_id,'private.example' FROM sites WHERE domain='billing.olena.example'")
	const transfer = `{"owner":7,"target":25,"login":"successor"}`
	call(payAdmin, "transfer", shop, transfer, 409)
	s.must(t, "UPDATE tasks SET status='done' WHERE site_id IS NOT NULL")
	call(payAdmin, "transfer", shop, transfer, 200)
	call(payAdmin, "transfer", shop, transfer, 409)
	if roleInList(7) != "user" || roleInList(25) != "reseller" || s.shopID(25) != shop {
		t.Fatal("ownership")
	}
	call(payUser, "", 0, "", 403)
	newOwner := &User{ID: 25, Role: "user", Login: "successor"}
	business := call(newOwner, "", 0, "", 200)
	if len(business["clients"].([]any)) != 1 || len(business["invoices"].([]any)) != 2 || len(business["posts"].([]any)) != 2 || len(business["promos"].([]any)) != 1 || len(business["plans"].([]any)) != 1 {
		t.Fatal("incomplete transfer")
	}
	s.want(t, 1, "SELECT count(*) FROM sites s JOIN sysusers su ON su.id=s.sysuser_id WHERE s.domain='billing.olena.example' AND su.panel_user_id=25")
	s.want(t, 1, "SELECT count(*) FROM sites s JOIN sysusers su ON su.id=s.sysuser_id WHERE s.domain='private.example' AND su.panel_user_id=7")
	s.want(t, 1, "SELECT count(*) FROM dns_zones WHERE name='billing.olena.example' AND user_id=25")
	s.want(t, 1, "SELECT count(*) FROM dns_zones WHERE name='olena.example' AND user_id=7")
	call(payAdmin, "domain", 0, `{"domain":"besthost.con.ua"}`, 200)
	call(payOther, "site", 0, `{"domain":"mail.besthost.con.ua"}`, 403)
	call(payOther, "site", 0, `{"domain":"x.1.besthost.con.ua"}`, 403)
	call(payOther, "site", 0, `{"domain":"1.besthost.con.ua"}`, 201)
	if s.domainFree(payOther, "2.besthost.con.ua") {
		t.Fatal("ordinary site bypass")
	}
	s.must(t, "INSERT INTO dns_zones(name,user_id) VALUES ('tridentcp.pp.ua',NULL),('occupied.example',7)")
	call(payAdmin, "domain", 0, fmt.Sprintf(`{"domain":"occupied.example","shop":%d}`, shop), 409)
	call(payAdmin, "domain", 0, fmt.Sprintf(`{"domain":"occupied.example","shop":%d,"release":"wrong"}`, shop), 409)
	call(payAdmin, "domain", 0, fmt.Sprintf(`{"domain":"occupied.example","shop":%d,"release":"%s"}`, shop, payUser.Login), 200)
	s.want(t, 1, "SELECT count(*) FROM dns_zones WHERE name='occupied.example' AND user_id IS NULL")
	call(payAdmin, "domain", 0, fmt.Sprintf(`{"domain":"tridentcp.pp.ua","shop":%d}`, shop), 200)
	tx, _ := s.db.Begin()
	allowed := storefrontFree(tx, newOwner, "tridentcp.pp.ua") && !storefrontFree(tx, payOther, "tridentcp.pp.ua")
	tx.Rollback()
	if !allowed {
		t.Fatal("exact domain assignment")
	}
	call(payOther, "customer", 0, fmt.Sprintf(`{"login":"manualuser","password":"strong-example","plan":%d}`, plan), 400)
	call(payOther, "customer", 0, fmt.Sprintf(`{"login":"manualuser","password":"strong-example","plan":%d}`, s.offers(s.shopID(8))[0].ID), 200)
	clients := s.billingClients("AND u.shop=?", s.shopID(8))
	if len(clients) != 1 {
		t.Fatal(clients)
	}
	cid := clients[0].ID
	call(newOwner, "change-plan", cid, fmt.Sprintf(`{"plan_id":%d}`, plan), 404)
	call(payOther, "change-plan", cid, fmt.Sprintf(`{"plan_id":%d}`, plan), 400)
	call(newOwner, "customer", cid, `{"name":"foreign"}`, 409)
	call(payOther, "customer", cid, `{"name":"Client","email":"test@example.com"}`, 200)
	inv := s.invoices("WHERE i.user_id=?", cid)[0]
	call(newOwner, "paid", inv.ID, "{}", 404)
	call(payOther, "paid", inv.ID, "{}", 200)
	call(newOwner, "delete-client", cid, "{}", 404)
	call(payOther, "delete-client", cid, "{}", 200)
	s.must(t, "DELETE FROM users WHERE login='manualuser'")
	call(payAdmin, "revoke", s.shopID(8), `{"owner":8}`, 200)
	if shops := call(payAdmin, "", 0, "", 200)["shops"].([]any); len(shops) != 1 {
		t.Fatal(shops)
	}
	// A former reseller is offered for a new appointment, not as a successor.
	choice := func(id int64) string {
		for _, x := range call(payAdmin, "", 0, "", 200)["users"].([]any) {
			if u := x.(map[string]any); u["id"] == float64(id) {
				return fmt.Sprint(u["available"], u["successor"])
			}
		}
		return "missing"
	}
	if got := choice(8); got != "1 0" {
		t.Fatal("former reseller", got)
	}
	former := s.shopID(8)
	call(payAdmin, "grant", 8, `{"enabled":true,"capacity":1,"template":1}`, 200)
	if got := choice(8); got != "0 0" || former != 0 || s.shopID(8) == 0 {
		t.Fatal("appointed again", got, former)
	}
	call(payAdmin, "revoke", s.shopID(8), `{"owner":8}`, 200)
	if code, _ := s.trashReq(payAdmin, "DELETE", "/users/7", ""); code != 200 {
		t.Fatal(code)
	}
	if id, err := s.portalShop("billing.olena.example"); err != nil || id != shop {
		t.Fatal(id, err)
	}
	if err := s.setSetting(licenseKey, ""); err != nil {
		t.Fatal(err)
	}
	if roleInList(25) != "user" || s.publicUser(newOwner).Role != "user" {
		t.Fatal("role without license")
	}
	if _, err := s.portalShop("billing.olena.example"); err == nil {
		t.Fatal("unlicensed portal")
	}
}

// A reseller needs no plan; a reseller plan is apart from client plans and
// cannot be deleted from under its resellers.
func TestResellerPlans(t *testing.T) {
	s := testServer(t, billingSeed()...)
	enableTestShop(t, s)
	if code, out := as(s.handlePro, payAdmin, "POST", `{"enabled":true,"capacity":0,"template":0}`, "action", "grant", "id", "7"); code != 200 {
		t.Fatal(code, out)
	}
	shop := s.shopID(7)
	s.want(t, 1, "SELECT count(*) FROM billing_shops WHERE reseller=7 AND template IS NULL AND capacity=100000")
	save := func(body string) {
		t.Helper()
		if code, out := as(s.handlePro, payUser, "POST", body, "action", "plan", "id", "0"); code != 200 {
			t.Fatal(code, out)
		}
	}
	save(`{"plan":{"name":"Free","price":100,"sites":500,"disk_mb":900000}}`)
	s.want(t, 1, "SELECT count(*) FROM hosting_plans WHERE shop=? AND ssh='sftp' AND ai=0 AND docker_apps=0 AND reseller=0", shop)
	if code, out := as(s.handleHostingPlanSave, payAdmin, "POST", `{"name":"Agency","reseller":true,"clients":25,"sites":2,"price":500,"public":true,"ssh":"shell"}`); code != 200 {
		t.Fatal(code, out)
	}
	plans := s.resellerPlans()
	if len(plans) != 1 || plans[0].Clients != 25 || plans[0].Price != 500 || plans[0].Public || len(s.hostingPlans()) != 2 {
		t.Fatal(plans)
	}
	id := plans[0].ID
	if code, out := as(s.handlePro, payAdmin, "POST", fmt.Sprintf(`{"enabled":true,"capacity":25,"template":%d,"shop":%d}`, id, shop), "action", "grant", "id", "7"); code != 200 {
		t.Fatal(code, out)
	}
	if code, out := as(s.handlePro, payUser, "POST", `{"plan":{"name":"Big","price":100,"sites":3}}`, "action", "plan", "id", "0"); code != 400 {
		t.Fatal("over the ceiling", code, out)
	}
	if code, out := as(s.handleHostingPlanDelete, payAdmin, "DELETE", "", "id", fmt.Sprint(id)); code != 409 {
		t.Fatal(code, out)
	}
	if _, err := s.db.Exec("DELETE FROM hosting_plans WHERE id=?", id); err == nil {
		t.Fatal("plan in use deleted")
	}
}

func enableTestShop(t *testing.T, s *Server) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	oldKey, oldDir := supportPublicKey, modulesDir
	supportPublicKey, modulesDir = base64.StdEncoding.EncodeToString(pub), t.TempDir()
	t.Cleanup(func() { supportPublicKey, modulesDir = oldKey, oldDir })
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

}

func TestShopPayments(t *testing.T) {
	s, f := payServer(t)
	enableTestShop(t, s)
	x := newBill(t, s)
	s.must(t, "INSERT INTO billing_shops(id,reseller,template,capacity,title) VALUES(42,8,1,5,'shop')")
	s.must(t, "UPDATE users SET shop=42 WHERE id=7")
	if code, _ := as(s.shopPayment(s.handlePayOnline), payUser, "GET", ""); code != 403 {
		t.Fatal(code)
	}
	set := s.shopPayment(s.handlePayOnlineSet)
	for name, body := range map[string]string{"instructions": `{"message":"My card {login}"}`, "mono": `{"on":true,"secret":"mono-token"}`} {
		if code, out := as(set, payOther, "PUT", body, "name", name); code != 200 || strings.Contains(fmt.Sprint(out), "mono-token") {
			t.Fatal(code, out)
		}
	}
	if s.merchant(42).PayPal.On || !s.payOnline().PayPal.On || s.payOnline().Message != "" {
		t.Fatal("merchant isolation")
	}
	if err := s.setSetting(payOnlineKey, PayOnline{Manual: true}); err != nil {
		t.Fatal(err)
	}
	if code, out := as(s.handleMyBilling, payUser, "GET", ""); code != 200 || !strings.HasPrefix(fmt.Sprint(out["message"]), "My card") {
		t.Fatal(code, out)
	}
	if code, out := as(s.handleInvoicePay, payUser, "POST", `{"provider":"mono"}`, "id", itoa(x.ID)); code != 200 {
		t.Fatal(code, out)
	}
	f.status = "success"
	p := s.onlinePayments("WHERE merchant=42")
	if len(p) != 1 || s.settleOnline(context.Background(), p[0].ID) != "paid" {
		t.Fatal(p)
	}
}
func TestShopHTML(t *testing.T) {
	if got := shopHTML(`<p onclick="alert(1)"><b>A</b><img src="x"><script>bad</script><a href="javascript:bad">B</a></p>`); got != "<p><b>A</b>B</p>" {
		t.Fatal(got)
	}
}

// withMail gives the test server a mail program: letters go to the fake agent.
func withMail(t *testing.T, s *Server) *fakeAgent {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "sendmail")
	if err := os.WriteFile(bin, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	old := sendmailPaths
	sendmailPaths = []string{bin}
	t.Cleanup(func() { sendmailPaths = old })
	return withAgent(t, s)
}

var confirmLink = regexp.MustCompile(`#confirm=([0-9a-f]{48})`)

// confirmToken is the token of the last registration letter.
func confirmToken(t *testing.T, f *fakeAgent) string {
	t.Helper()
	sent := f.all("mail.send")
	if len(sent) == 0 {
		t.Fatal("no letter")
	}
	var p agent.MailSendParams
	_ = json.Unmarshal([]byte(sent[len(sent)-1]), &p)
	text := strings.NewReplacer("=\r\n", "", "=3D", "=").Replace(string(p.Message))
	m := confirmLink.FindStringSubmatch(text)
	if m == nil {
		t.Fatal("no link in", text)
	}
	return m[1]
}
