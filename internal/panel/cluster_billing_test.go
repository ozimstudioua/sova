package panel

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestClusterBillingProfile(t *testing.T) {
	s, _ := payServer(t)
	h := clusterNode(t, s)
	const key = "sova_cluster.test"
	b := s.billing()
	b.Message, b.PanelURL, b.From = "LOCAL_ACCOUNT", "https://local.example", "from@example.org"
	if err := s.setSetting(billingKey, b); err != nil {
		t.Fatal(err)
	}
	p := s.payOnline()
	p.Mono.On = false
	if err := s.setSetting(payOnlineKey, p); err != nil {
		t.Fatal(err)
	}
	raw := clusterCall(t, h, key, "cluster/billing", "", 200)
	var data struct{ Profile billingProfile }
	if err := json.Unmarshal([]byte(raw), &data); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"LOCAL_ACCOUNT", "live_good", "private", "mono-token", "client-secret", "client-id", "https://local.example", "from@example.org"} {
		if strings.Contains(raw, secret) {
			t.Fatal("leaked a private setting")
		}
	}
	if data.Profile != profileFor(s.billing(), false, 0, p) {
		t.Fatal(data.Profile)
	}
	submit := func(before billingProfile, x paymentSwitches, want int) string {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"before": before, "rules": billingRules{Enabled: true, Orders: true, RemindDays: 18, SuspendAfter: 10}, "methods": x})
		return clusterCall(t, h, key, "cluster/billing-profile", string(body), want)
	}
	clusterCall(t, h, "sova_api", "cluster/billing-profile", "{}", 403)
	clusterCall(t, h, key, "cluster/billing-profile", `{"methods":{"secret":"other"}}`, 400)
	submit(data.Profile, paymentSwitches{}, 400)
	if s.billing().RemindDays == 18 {
		t.Fatal("partial change")
	}
	submit(data.Profile, paymentSwitches{Mono: true}, 200)
	submit(data.Profile, paymentSwitches{Manual: true}, 409)
	b.Orders, b.RemindDays, b.SuspendAfter = true, 18, 10
	p.Mono.On, p.Manual, p.PayPal.On, p.LiqPay.On = true, false, false, false
	if s.billing() != b || s.payOnline() != p {
		t.Fatal("local fields lost")
	}
	p.Mono.On, p.Mono.Secret = false, "wrong-token"
	if err := s.setSetting(payOnlineKey, p); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(submit(profileFor(b, false, 0, p), paymentSwitches{Mono: true}, 409), "cluster_payment_keys") {
		t.Fatal("invalid keys accepted")
	}
	if s.payOnline().Mono.On {
		t.Fatal("invalid provider activated")
	}
	p.Mono.Secret = ""
	if err := s.setSetting(payOnlineKey, p); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(submit(profileFor(b, false, 0, p), paymentSwitches{Mono: true}, 409), "cluster_payment_incomplete") {
		t.Fatal("missing keys")
	}
}

func TestClusterBillingProDelegation(t *testing.T) {
	s, _ := twoClients(t)
	h := clusterNode(t, s)
	const key = "sova_cluster.test"
	s.must(t, "INSERT INTO billing_shops(id,reseller,capacity,title) VALUES(42,8,5,'Shop')")
	s.must(t, "INSERT INTO hosting_plans(id,name,shop,price) VALUES(1,'42:Small',42,2500),(2,'Regular',NULL,4500)")
	const wholesale = `{"name":"Partners","reseller":true,"sites":5,"clients":50,"public":true}`
	const grant = `{"shop":42,"template":3,"capacity":50,"enabled":true}`
	const retail = `{"shop":42,"owner":8,"plan":{"name":"Small","sites":5,"price":3500,"public":true}}`
	clusterCall(t, h, key, "cluster/reseller-plans", wholesale, 403)
	clusterCall(t, h, key, "cluster/shop/8", grant, 403)
	if strings.Contains(clusterCall(t, h, key, "cluster/billing", "", 200), `"shops"`) {
		t.Fatal("unlicensed shops")
	}
	enableTestShop(t, s)
	clusterCall(t, h, key, "cluster/reseller-plans", wholesale, 200)
	s.want(t, 1, "SELECT count(*) FROM hosting_plans WHERE id=3 AND reseller=1 AND public=0 AND clients=50")
	clusterCall(t, h, key, "cluster/plans/3", `{"name":"Regular"}`, 403)
	clusterCall(t, h, key, "cluster/reseller-plans/2", wholesale, 403)
	clusterCall(t, h, key, "cluster/shop/7", `{"enabled":true}`, 403)
	clusterCall(t, h, key, "cluster/shop/7", grant, 404)
	clusterCall(t, h, key, "cluster/shop/8", grant, 200)
	s.want(t, 50, "SELECT capacity FROM billing_shops WHERE id=42")
	clusterCall(t, h, key, "cluster/shop-plan/1", retail, 403)
	merchant := PayOnline{Manual: true, Message: "BANK_DATA", Mono: payKeys{On: true, Secret: "SHOP_TOKEN"}}
	if err := s.setSetting(merchantKey(42), merchant); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{"shop": 42, "owner": 8, "before": profileFor(s.billing(), true, 42, merchant), "methods": paymentSwitches{Manual: true}})
	clusterCall(t, h, key, "cluster/billing-profile", string(body), 403)
	grantAccess := func(pay bool) {
		t.Helper()
		data, _ := json.Marshal(map[string]any{"shop": 42, "plans": true, "payments": pay})
		if code, msg := as(s.handlePro, payOther, "POST", string(data), "action", "delegation", "id", "42"); code != 200 {
			t.Fatal(code, msg)
		}
	}
	grantAccess(false)
	clusterCall(t, h, key, "cluster/billing-profile", string(body), 403)
	clusterCall(t, h, key, "cluster/shop-plan/1", strings.Replace(retail, `"sites":5`, `"sites":6`, 1), 400)
	clusterCall(t, h, key, "cluster/shop-plan/2", retail, 409)
	clusterCall(t, h, key, "cluster/shop-plan/1", retail, 200)
	s.want(t, 3500, "SELECT price FROM hosting_plans WHERE id=1")
	grantAccess(true)
	raw := clusterCall(t, h, key, "cluster/billing", "", 200)
	if strings.Contains(raw, "SHOP_TOKEN") || strings.Contains(raw, "BANK_DATA") || !strings.Contains(raw, `"name":"Small"`) || strings.Count(raw, `"profile"`) != 2 {
		t.Fatal(raw)
	}
	clusterCall(t, h, key, "cluster/billing-profile", string(body), 200)
	if s.merchant(42).Mono.On || s.merchant(42).Mono.Secret != "SHOP_TOKEN" {
		t.Fatal("shop methods")
	}
	s.must(t, "UPDATE billing_shops SET reseller=7 WHERE id=42")
	s.want(t, 0, "SELECT cluster_plans+cluster_payments FROM billing_shops WHERE id=42")
	clusterCall(t, h, key, "cluster/shop-plan/1", retail, 403)
}

func TestClusterPayMethodsWriteOnly(t *testing.T) {
	s, _ := payServer(t)
	h := clusterNode(t, s)
	const key = "sova_cluster.test"
	// Bank details and switches go in; nothing comes back out.
	clusterCall(t, h, key, "cluster/pay-methods", `{}`, 400)
	clusterCall(t, h, key, "cluster/pay-methods", `{"methods":{"bitcoin":{"on":true}}}`, 400)
	clusterCall(t, h, key, "cluster/pay-methods", `{"manual":true,"message":"  "}`, 409)
	clusterCall(t, h, key, "cluster/pay-methods", `{"manual":true,"message":"IBAN UA00 CLUSTER","methods":{"liqpay":{"on":false},"mono":{"on":false},"paypal":{"on":false}}}`, 200)
	if b, p := s.billing(), s.payOnline(); b.Message != "IBAN UA00 CLUSTER" || !p.Manual || p.LiqPay.On || p.Mono.On || p.PayPal.On || p.LiqPay.Secret == "" {
		t.Fatal("not applied, or keys dropped when turned off", b.Message, p)
	}
	clusterCall(t, h, key, "cluster/pay-methods", `{"manual":false}`, 400) // no way left to pay
	raw := clusterCall(t, h, key, "cluster/billing", "", 200)
	if strings.Contains(raw, "IBAN UA00 CLUSTER") || !strings.Contains(raw, `"payments":[`) {
		t.Fatal("bank details read back or payments missing", raw)
	}
}
