package panel

import (
	"fmt"
	"testing"
)

func TestMoveShopClient(t *testing.T) {
	s := testServer(t, append(billingSeed(),
		`INSERT INTO users (id, login, role, password_hash) VALUES (9, 'faleev', 'user', 'x'), (10, 'glasgo', 'user', 'x')`)...)
	enableTestShop(t, s)
	if code, out := as(s.handlePro, payAdmin, "POST", `{"enabled":true,"capacity":1,"template":0}`, "action", "grant", "id", "7"); code != 200 {
		t.Fatal(code, out)
	}
	shop := s.shopID(7)
	if code, out := as(s.handlePro, payUser, "POST", `{"plan":{"name":"5 GB","price":18000,"sites":10,"disk_mb":5120}}`, "action", "plan", "id", "0"); code != 200 {
		t.Fatal(code, out)
	}
	var plan int64
	if err := s.db.QueryRow("SELECT id FROM hosting_plans WHERE shop=?", shop).Scan(&plan); err != nil {
		t.Fatal(err)
	}
	move := func(user int64, body string, want int) {
		t.Helper()
		if code, out := as(s.handlePro, payAdmin, "POST", body, "action", "move", "id", fmt.Sprint(user)); code != want {
			t.Fatal(user, body, code, out)
		}
	}
	// Only the administrator; never onto a plan of the server or of another shop.
	if code, _ := as(s.handlePro, payUser, "POST", fmt.Sprintf(`{"shop":%d,"plan":%d}`, shop, plan), "action", "move", "id", "9"); code == 200 {
		t.Fatal("a reseller moved a client")
	}
	move(9, fmt.Sprintf(`{"shop":%d,"plan":1}`, shop), 400)
	move(7, fmt.Sprintf(`{"shop":%d,"plan":%d}`, shop, plan), 409) // the reseller himself
	// Not billed by the server: moved without an invoice, and billed as before (not at all).
	move(9, fmt.Sprintf(`{"shop":%d,"plan":%d}`, shop, plan), 200)
	s.want(t, 1, "SELECT count(*) FROM users WHERE id=9 AND shop=? AND plan_id=? AND paid_until=0", shop, plan)
	s.want(t, 0, "SELECT count(*) FROM invoices WHERE user_id=9")
	move(9, fmt.Sprintf(`{"shop":%d,"plan":%d}`, shop, plan), 409) // already there
	// The shop has one place, and faleev holds it: glasgo does not fit.
	move(10, fmt.Sprintf(`{"shop":%d,"plan":%d}`, shop, plan), 409)
	// And back to the server, without a plan.
	move(9, `{"shop":0}`, 200)
	s.want(t, 1, "SELECT count(*) FROM users WHERE id=9 AND shop IS NULL AND plan_id IS NULL")
	move(10, fmt.Sprintf(`{"shop":%d,"plan":%d}`, shop, plan), 200)
}

func TestResellersOnly(t *testing.T) {
	s := testServer(t, billingSeed()...)
	b := BillingSettings{Enabled: true, ResellersOnly: true}
	// Without Billing Pro the switch means nothing.
	if s.resellersOnly(b) || s.ordersOpen(b, 1) {
		t.Fatal("resellers only without Billing Pro")
	}
	enableTestShop(t, s)
	if !s.resellersOnly(b) || s.ordersOpen(b, 0) || !s.ordersOpen(b, 1) {
		t.Fatal("own site open or shops closed")
	}
	b.ResellersOnly, b.Orders = false, true
	if !s.ordersOpen(b, 0) || !s.ordersOpen(b, 1) {
		t.Fatal("orders off")
	}
	b.Enabled = false
	if s.ordersOpen(b, 1) {
		t.Fatal("orders with billing off")
	}
	if err := s.setSetting(billingKey, BillingSettings{Enabled: true, ResellersOnly: true, Currency: "грн"}); err != nil {
		t.Fatal(err)
	}
	if code, _ := as(s.handlePortal, payUser, "GET", ""); code != 404 {
		t.Fatal("own billing site open", code)
	}
}

// A reseller deletes a plan nobody is on, and promo codes.
func TestShopRemovePlanAndPromo(t *testing.T) {
	s := testServer(t, billingSeed()...)
	enableTestShop(t, s)
	if code, out := as(s.handlePro, payAdmin, "POST", `{"enabled":true,"capacity":0,"template":0}`, "action", "grant", "id", "7"); code != 200 {
		t.Fatal(code, out)
	}
	shop := s.shopID(7)
	for _, name := range []string{"A", "B"} {
		if code, out := as(s.handlePro, payUser, "POST", `{"plan":{"name":"`+name+`","price":100,"sites":1}}`, "action", "plan", "id", "0"); code != 200 {
			t.Fatal(code, out)
		}
	}
	var a, b int64
	_ = s.db.QueryRow("SELECT id FROM hosting_plans WHERE shop=? AND name LIKE '%:A'", shop).Scan(&a)
	_ = s.db.QueryRow("SELECT id FROM hosting_plans WHERE shop=? AND name LIKE '%:B'", shop).Scan(&b)
	s.must(t, "INSERT INTO users (id, login, role, password_hash, shop, plan_id) VALUES (20, 'c', 'user', 'x', ?, ?)", shop, a)
	call := func(u *User, action string, id int64, body string, want int) {
		t.Helper()
		if code, out := as(s.handlePro, u, "POST", body, "action", action, "id", fmt.Sprint(id)); code != want {
			t.Fatal(action, id, code, out)
		}
	}
	call(payUser, "remove-plan", a, `{}`, 409)
	call(payOther, "remove-plan", b, `{}`, 403)
	call(payUser, "remove-plan", 1, `{}`, 404) // the server's own plan
	call(payUser, "remove-plan", b, `{}`, 200)
	s.want(t, 0, "SELECT count(*) FROM hosting_plans WHERE id=?", b)
	call(payUser, "promo", 0, `{"code":"WINTER","discount":10,"remaining":5}`, 200)
	call(payUser, "remove-promo", 0, `{"code":"WINTER"}`, 200)
	call(payUser, "remove-promo", 0, `{"code":"WINTER"}`, 404)
	s.want(t, 0, "SELECT count(*) FROM billing_promos")
}
