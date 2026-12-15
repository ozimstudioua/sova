package panel

import (
	"context"
	"testing"
	"time"

	"sova/internal/agent"
)

func TestTrafficOfPlan(t *testing.T) {
	s := testServer(t,
		`INSERT INTO hosting_plans (id, name, traffic_gb) VALUES (1, 'small', 1)`,
		`INSERT INTO users (id, login, role, password_hash, plan_id) VALUES (7, 'olena', 'user', 'x', 1)`,
		`INSERT INTO sysusers (id, name, panel_user_id) VALUES (70, 'olena', 7)`,
		`INSERT INTO sites (id, domain, sysuser_id, doc_root, mode, status) VALUES (5, 'a.com', 70, 'a.com', 'static', 'ok')`)
	f := withAgent(t, s)
	now := time.Now()
	today, before := now.Format(time.DateOnly), now.AddDate(0, 0, -now.Day()).Format(time.DateOnly)
	f.data = map[string]any{"traffic.read": []agent.SiteTraffic{{TrafficPos: agent.TrafficPos{ID: 5, Inode: 1<<63 + 5, Pos: 90},
		Days: map[string]*agent.TrafficSum{today: {Out: 450 << 20, In: 7, Hits: 3}, before: {Out: 5 << 30, In: 1, Hits: 1}}}}}
	told := func() (v string) {
		_ = s.db.QueryRow(`SELECT traffic_told FROM users WHERE id = 7`).Scan(&v)
		return
	}
	s.countTraffic(context.Background())
	s.tellTraffic(now)
	if u, err := s.usageErr(7); err != nil || u.Traffic != 450<<20 || told() != "" {
		t.Fatal(u, err, told())
	}
	s.countTraffic(context.Background())
	if l := f.all("traffic.read"); len(l) != 2 || l[1] != `[{"id":5,"inode":9223372036854775813,"pos":90}]` {
		t.Error(l)
	}
	s.tellTraffic(now)
	if told() != now.Format("2006-01")+":80" {
		t.Error(told())
	}
	s.countTraffic(context.Background())
	s.tellTraffic(now)
	if told() != now.Format("2006-01")+":100" {
		t.Error(told())
	}
	s.must(t, `DELETE FROM sites WHERE id = 5`) // deleting the site resets nothing
	if u := s.usage(7); u.Traffic != 3*450<<20 {
		t.Error(u)
	}
	s.must(t, `INSERT INTO sites (id, domain, sysuser_id, doc_root, mode, status) VALUES (5, 'b.com', 70, 'b.com', 'static', 'ok')`)
	if l, err := s.trafficBy(5, 10, "2000-01-01"); err != nil || len(l) != 0 {
		t.Error("a new site with an old one's history", l, err)
	}
	s.tellTraffic(now.AddDate(0, 1, 0))
	if told() != now.Format("2006-01")+":100" {
		t.Error("a new month begins with nothing", told())
	}
}

func TestTrafficChangesHands(t *testing.T) {
	s := testServer(t,
		`INSERT INTO users(id,login,role,password_hash) VALUES(7,'olena','user','x'),(8,'other','user','x')`,
		`INSERT INTO sysusers(id,name,panel_user_id) VALUES(70,'olena',7)`,
		`INSERT INTO sites(id,domain,sysuser_id,doc_root,mode,status) VALUES(5,'a.com',70,'a.com','static','ok')`)
	day := time.Now().Format(time.DateOnly)
	add := func(n int64) {
		if err := s.addTraffic(agent.SiteTraffic{TrafficPos: agent.TrafficPos{ID: 5}, Days: map[string]*agent.TrafficSum{day: {Out: n}}}); err != nil {
			t.Fatal(err)
		}
	}
	add(900)
	s.must(t, "UPDATE sysusers SET panel_user_id=8 WHERE id=70")
	add(100)
	if a, b := s.usage(7).Traffic, s.usage(8).Traffic; a != 900 || b != 100 {
		t.Fatal(a, b)
	}
	s.must(t, "UPDATE sysusers SET panel_user_id=7 WHERE id=70")
	add(20)
	if n := s.siteTraffic()[5]; n != 1020 {
		t.Fatal(n)
	}
	s.must(t, "DELETE FROM sites")
	if a, b := s.usage(7).Traffic, s.usage(8).Traffic; a != 920 || b != 100 {
		t.Fatal(a, b)
	}
}
