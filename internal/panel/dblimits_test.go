package panel

import (
	"context"
	"encoding/json"
	"testing"

	"sova/internal/agent"
)

func TestPlanLimitsDatabases(t *testing.T) {
	s, f := clientWithAccess(t)
	s.must(t, `INSERT INTO databases (id, engine, name, user_id) VALUES (1, 'mysql', 'shop', 7), (2, 'pgsql', 'wiki', 7), (3, 'mysql', 'free', 8), (4, 'mysql', 'own', NULL)`)
	s.must(t, `INSERT INTO db_users (database_id, engine, name) VALUES (1, 'mysql', 'shop'), (2, 'pgsql', 'wiki'), (3, 'mysql', 'free'), (4, 'mysql', 'own')`)
	n, sec := 20, 30
	p := HostingPlan{Name: "Shell", DBConnections: &n, DBSeconds: &sec}
	if st, code, _ := s.checkPlan(&p, "1", false); st != 0 {
		t.Fatal(code)
	}
	s.must(t, `UPDATE hosting_plans SET db_connections = 20, db_seconds = 30 WHERE id = 1`)
	// A program that does not know the fields keeps them.
	old := HostingPlan{Name: "Shell"}
	if st, code, _ := s.checkPlan(&old, "1", false); st != 0 || *old.DBConnections != 20 || *old.DBSeconds != 30 {
		t.Fatal(code, old)
	}
	low := 2
	if st, _, _ := s.checkPlan(&HostingPlan{Name: "x", DBSeconds: &low}, "", false); st != 400 {
		t.Fatal("two seconds were taken")
	}
	s.applyQuotas(context.Background())
	l := f.all("db.limits")
	if len(l) == 0 {
		t.Fatal("the agent was not asked")
	}
	var in agent.DBLimitsParams
	_ = json.Unmarshal([]byte(l[len(l)-1]), &in)
	got := map[string][2]int{}
	for _, x := range in.Limits {
		got[x.Engine+":"+x.User] = [2]int{x.Connections, x.Seconds}
	}
	if len(got) != 4 || got["mysql:shop"] != [2]int{20, 30} || got["pgsql:wiki"] != [2]int{20, 30} || got["mysql:free"] != [2]int{} || got["mysql:own"] != [2]int{} {
		t.Fatal(got)
	}
}

// A shop plan has limits of its own, no higher than its reseller plan's.
func TestShopPlanOwnLimits(t *testing.T) {
	s := testServer(t, billingSeed()...)
	enableTestShop(t, s)
	s.must(t, "INSERT INTO billing_shops(id,reseller,title,capacity) VALUES (1,7,'Shop',5)")
	s.must(t, "INSERT INTO hosting_plans(id,name,reseller,cpu_percent,db_seconds) VALUES (40,'R',1,100,0)")
	s.must(t, "UPDATE billing_shops SET template=40")
	var id int64
	save := func(own map[string]int, ok bool) {
		t.Helper()
		_, err := s.saveShopPlan(1, id, HostingPlan{Name: "Mini", Price: 100, Own: own})
		if (err == nil) != ok {
			t.Fatal(own, err)
		}
		_ = s.db.QueryRow("SELECT id FROM hosting_plans WHERE shop=1").Scan(&id)
	}
	is := func(cpu, workers, seconds int) {
		t.Helper()
		var c, w, d int
		_ = s.db.QueryRow("SELECT cpu_percent,php_workers,db_seconds FROM hosting_plans WHERE id=?", id).Scan(&c, &w, &d)
		if c != cpu || w != workers || d != seconds {
			t.Fatal(c, w, d, "want", cpu, workers, seconds)
		}
	}
	// 400 PHP processes are above the server's default, which 0 stands for.
	save(map[string]int{"cpu_percent": 75, "php_workers": 400, "db_seconds": 30}, true)
	is(75, 0, 30)
	s.syncShopPlans()
	is(75, 0, 30)
	save(nil, true) // says nothing: kept
	is(75, 0, 30)
	save(map[string]int{"cpu_percent": 300, "php_workers": 5}, true)
	is(100, 5, 0)
	save(map[string]int{"sites": 5}, false)
	save(map[string]int{"db_seconds": 1}, false)
	s.must(t, "UPDATE hosting_plans SET cpu_percent=50 WHERE id=40")
	s.syncShopPlans()
	is(50, 5, 0)
	s.must(t, "UPDATE billing_shops SET template=NULL")
	save(map[string]int{"cpu_percent": 150}, true)
	is(150, 0, 0)
	save(map[string]int{"cpu_percent": 200}, true)
	is(200, 0, 0)
	if p := s.planByID(id); p == nil || p.Own["cpu_percent"] != 200 {
		t.Fatal(p)
	}
}
