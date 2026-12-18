package panel

import "testing"

func TestResellerPays(t *testing.T) {
	s := testServer(t)
	for _, q := range billingSeed() {
		s.must(t, q)
	}
	enableTestShop(t, s)
	b := s.billing()
	b.Enabled, b.Currency, b.SuspendAfter = true, "USD", 0
	if err := s.setSetting(billingKey, b); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		"INSERT INTO hosting_plans(id,name,reseller,price,sites) VALUES (40,'R',1,50000,1)",
		"INSERT INTO billing_shops(id,reseller,title,template,capacity) VALUES (1,7,'Shop',40,5)",
	} {
		s.must(t, q)
	}
	s.must(t, "UPDATE users SET paid_until=0, plan_id=NULL WHERE id=7")
	s.syncResellerBills()
	s.syncResellerBills()
	s.want(t, 1, "SELECT count(*) FROM invoices WHERE user_id=7 AND amount=50000 AND status='unpaid'")
	if len(s.clientPlans(7)) != 0 {
		t.Fatal("a reseller picks their own price")
	}
	// Thirteen days overdue: nothing yet. Fifteen: switched off.
	s.must(t, "UPDATE users SET paid_until=unixepoch()-13*86400 WHERE id=7")
	s.billingRound()
	s.want(t, 1, "SELECT count(*) FROM users WHERE id=7 AND billing_suspended=0")
	s.must(t, "UPDATE users SET paid_until=unixepoch()-15*86400 WHERE id=7")
	s.billingRound()
	s.want(t, 1, "SELECT count(*) FROM users WHERE id=7 AND billing_suspended=1")
	inv := s.invoices("WHERE i.user_id = 7 AND i.status = 'unpaid' ORDER BY i.id DESC")
	if len(inv) == 0 {
		t.Fatal("no invoice")
	}
	if err := s.payInvoice(&inv[0], "root"); err != nil {
		t.Fatal(err)
	}
	// Paid: back on, and the reseller's plan never becomes their own limits.
	s.want(t, 1, "SELECT count(*) FROM users WHERE id=7 AND billing_suspended=0 AND plan_id IS NULL AND paid_until>unixepoch()")
	// A free plan stops the clock.
	s.must(t, "UPDATE hosting_plans SET price=0 WHERE id=40")
	s.syncResellerBills()
	s.want(t, 1, "SELECT count(*) FROM users WHERE id=7 AND paid_until=0")
}

// Only a client whose hosting works holds a place under the limit.
func TestShopSeats(t *testing.T) {
	s := testServer(t, billingSeed()...)
	enableTestShop(t, s)
	for _, q := range []string{
		"INSERT INTO billing_shops(id,reseller,title,capacity) VALUES (1,7,'Shop',1)",
		"INSERT INTO users(id,login,role,password_hash,shop,billing_suspended) VALUES (20,'a','user','x',1,1),(21,'b','user','x',1,1)",
	} {
		s.must(t, q)
	}
	if s.noSeat(20) || s.noSeat(21) {
		t.Fatal("waiting clients hold the place")
	}
	s.must(t, "UPDATE users SET billing_suspended=0, paid_until=unixepoch()+86400 WHERE id=20")
	if !s.noSeat(21) || s.noSeat(20) {
		t.Fatal("limit not applied at the first payment")
	}
}

// A plan given or changed later reaches the client plans made before it.
func TestShopPlansFollow(t *testing.T) {
	s := testServer(t, billingSeed()...)
	enableTestShop(t, s)
	for _, q := range []string{
		"INSERT INTO billing_shops(id,reseller,title,capacity) VALUES (1,7,'Shop',5)",
		"INSERT INTO hosting_plans(id,shop,name,price,sites) VALUES (50,1,'1:Mini',100,3)",
		"INSERT INTO hosting_plans(id,name,reseller,ai,wordpress,ssh,sites) VALUES (40,'R',1,1,1,'shell',1)",
		"UPDATE billing_shops SET template=40",
	} {
		s.must(t, q)
	}
	s.syncShopPlans()
	s.want(t, 1, "SELECT count(*) FROM hosting_plans WHERE id=50 AND ai=1 AND wordpress=1 AND ssh='shell' AND sites=3 AND price=100")
	if p := s.resellerPlanOf(7); p == nil || !*p.AI {
		t.Fatal("the reseller's own modules")
	}
	s.must(t, "UPDATE billing_shops SET template=NULL")
	s.syncShopPlans()
	s.want(t, 1, "SELECT count(*) FROM hosting_plans WHERE id=50 AND ai=0 AND wordpress=0 AND ssh='sftp' AND sites=3")
}

// A reseller leaves a module out of a plan and can give only what they have.
func TestShopPlanModules(t *testing.T) {
	s := testServer(t, billingSeed()...)
	enableTestShop(t, s)
	s.must(t, "INSERT INTO billing_shops(id,reseller,title,capacity) VALUES (1,7,'Shop',5)")
	s.must(t, "INSERT INTO hosting_plans(id,name,reseller,ai,wordpress) VALUES (40,'R',1,0,1)")
	s.must(t, "UPDATE billing_shops SET template=40")
	on, off := true, false
	save := func(id int64, p HostingPlan) {
		t.Helper()
		p.Name, p.Price = "Mini", 100
		if _, err := s.saveShopPlan(1, id, p); err != nil {
			t.Fatal(err)
		}
	}
	save(0, HostingPlan{WordPress: &off, AI: &on})
	s.want(t, 1, "SELECT count(*) FROM hosting_plans WHERE shop=1 AND wordpress=0 AND ai=0")
	var id int64
	_ = s.db.QueryRow("SELECT id FROM hosting_plans WHERE shop=1").Scan(&id)
	save(id, HostingPlan{}) // says nothing: stays off
	s.syncShopPlans()
	s.want(t, 1, "SELECT count(*) FROM hosting_plans WHERE shop=1 AND wordpress=0")
	save(id, HostingPlan{WordPress: &on})
	s.want(t, 1, "SELECT count(*) FROM hosting_plans WHERE shop=1 AND wordpress=1 AND modules_off=''")
}
