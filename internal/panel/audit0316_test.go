package panel

import (
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"sova/internal/agent"
	"sova/internal/store"
)

func testServer(t *testing.T, seed ...string) *Server {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	s := &Server{db: db, log: slog.New(slog.NewTextHandler(io.Discard, nil)), agent: &agent.Client{Socket: filepath.Join(t.TempDir(), "none.sock")}}
	for _, q := range seed {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	return s
}

func billingSeed() []string {
	return []string{
		`INSERT INTO hosting_plans (id, name, price, public) VALUES (1, 'small', 10000, 1), (2, 'big', 30000, 1)`,
		`INSERT INTO users (id, login, role, password_hash, plan_id, paid_until) VALUES (7, 'olena', 'user', 'x', 1, unixepoch() + 20*86400)`,
	}
}

func (s *Server) testUser(t *testing.T) (plan int64, next, until int64) {
	t.Helper()
	if err := s.db.QueryRow(`SELECT plan_id, COALESCE(plan_next, 0), paid_until FROM users WHERE id = 7`).Scan(&plan, &next, &until); err != nil {
		t.Fatal(err)
	}
	return
}

// A renewal billed before an upgrade was paid never brings the old plan back.
func TestUpgradeOutlivesOldRenewal(t *testing.T) {
	for _, claimed := range []bool{false, true} {
		s := testServer(t, billingSeed()...)
		_, _, until := s.testUser(t)
		if _, err := s.renewInvoice(7, until); err != nil {
			t.Fatal(err)
		}
		if claimed {
			if _, err := s.db.Exec(`UPDATE invoices SET status = 'claimed'`); err != nil {
				t.Fatal(err)
			}
		}
		x, what, err := s.changePlan(7, 2)
		if err != nil || what != "change" {
			t.Fatal(what, err)
		}
		if err := s.payInvoice(x, "admin"); err != nil {
			t.Fatal(err)
		}
		open := s.openInvoices(7, "renew")
		if len(open) != 1 {
			t.Fatalf("open renewals: %+v", open)
		}
		if !claimed && (*open[0].PlanID != 2 || open[0].Amount != 30000) {
			t.Fatalf("the next period is billed for plan %d, %d", *open[0].PlanID, open[0].Amount)
		}
		if err := s.payInvoice(&open[0], "admin"); err != nil {
			t.Fatal(err)
		}
		if plan, _, now := s.testUser(t); plan != 2 || now <= until {
			t.Fatalf("claimed %v: plan %d, paid until %d (was %d)", claimed, plan, now, until)
		}
	}
}

// A cheaper plan waits for the next period, and starts when that is paid.
func TestDowngradeAtRenewal(t *testing.T) {
	s := testServer(t, append(billingSeed(), `UPDATE users SET plan_id = 2 WHERE id = 7`)...)
	_, _, until := s.testUser(t)
	if _, err := s.renewInvoice(7, until); err != nil {
		t.Fatal(err)
	}
	if _, what, err := s.changePlan(7, 1); err != nil || what != "next" {
		t.Fatal(what, err)
	}
	open := s.openInvoices(7, "renew")
	if len(open) != 1 || *open[0].PlanID != 1 || open[0].Amount != 10000 {
		t.Fatalf("renewal: %+v", open)
	}
	if err := s.payInvoice(&open[0], "admin"); err != nil {
		t.Fatal(err)
	}
	if plan, next, _ := s.testUser(t); plan != 1 || next != 0 {
		t.Fatalf("plan %d, next %d", plan, next)
	}
}

// When the replacement cannot be written, nothing of the change is.
func TestPlanChangeWhole(t *testing.T) {
	s := testServer(t, append(billingSeed(), `UPDATE users SET plan_id = 2 WHERE id = 7`)...)
	_, _, until := s.testUser(t)
	if _, err := s.renewInvoice(7, until); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER no_more BEFORE INSERT ON invoices BEGIN SELECT RAISE(ABORT, 'disk'); END`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.changePlan(7, 1); err == nil {
		t.Fatal("a failed change was reported as done")
	}
	_, next, _ := s.testUser(t)
	if open := s.openInvoices(7, "renew"); next != 0 || len(open) != 1 || *open[0].PlanID != 2 {
		t.Fatalf("next %d, open %+v", next, open)
	}
}

// A payment by hand and a confirmed invoice at once: both periods count.
func TestExtendAndConfirmAtOnce(t *testing.T) {
	s := testServer(t, billingSeed()...)
	_, _, until := s.testUser(t)
	if _, err := s.db.Exec(`INSERT INTO invoices (id, number, user_id, plan_id, kind, months, amount) VALUES (1, 'x-1', 7, 1, 'new', 1, 1)`); err != nil {
		t.Fatal(err)
	}
	x, err := s.invoice(1)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	wg.Add(2)
	go func() { defer wg.Done(); errs <- s.payInvoice(x, "a") }()
	go func() { defer wg.Done(); _, _, err := s.extendPaid(7, 1, 1, "", "b"); errs <- err }()
	wg.Wait()
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if _, _, now := s.testUser(t); now < unixLocal(until).AddDate(0, 2, -4).Unix() {
		t.Fatalf("paid until %v, from %v: a month is lost", unixLocal(now), unixLocal(until))
	}
}

// A site made later under the same name and id is not the one that was moved.
func TestMigBoundGeneration(t *testing.T) {
	s := testServer(t, `INSERT INTO sysusers (id, name) VALUES (1, 'o')`)
	add := func(created int64) {
		if _, err := s.db.Exec(`INSERT INTO sites (domain, sysuser_id, doc_root, created_at) VALUES ('a.test', 1, 'a.test', ?)`, created); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().Unix()
	fin := now - 100
	add(now - 200)
	legacy := MigItem{Kind: "site", Key: "a.test"}
	if !s.migBound(&legacy, &fin) || legacy.TargetGen == "" {
		t.Fatal("the moved site was not found")
	}
	if _, err := s.db.Exec(`DELETE FROM sites`); err != nil {
		t.Fatal(err)
	}
	add(now)
	id, gen := s.migTarget("site", "a.test", 0)
	if id != legacy.TargetID || gen == legacy.TargetGen {
		t.Fatalf("want the same id and another gen: %d %d", id, legacy.TargetID)
	}
	old := MigItem{Kind: "site", Key: "a.test", TargetID: id}
	if s.migBound(&old, &fin) {
		t.Fatal("a later site with the same id was taken for the moved one")
	}
}

// The panel answers only for what changed while it wrote.
func TestQuietOnlyWhileWriting(t *testing.T) {
	s := testServer(t, `INSERT INTO sysusers (id, name) VALUES (1, 'o')`)
	now := time.Now()
	q := &quietDir{path: "www/a", by: "cms:joomla", began: now.Add(-time.Minute), done: true, ended: now.Add(-30 * time.Second)}
	hit := func(p string, ago int) agent.FileHit {
		return agent.FileHit{Path: p, Kind: "php", Change: "new", Time: now.Unix() - int64(ago)}
	}
	if _, err := s.recordHits(1, []agent.FileHit{hit("www/a/x.php", 300)}, nil); err != nil {
		t.Fatal(err)
	}
	fresh, err := s.recordHits(1, []agent.FileHit{hit("www/a/x.php", 45), hit("www/a/late.php", 5), hit("www/ab/y.php", 45)}, []*quietDir{q})
	if err != nil || len(fresh) != 2 {
		t.Fatalf("news: %+v, %v", fresh, err)
	}
	var unseen int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM file_events WHERE path = 'www/a/x.php' AND seen = 0`).Scan(&unseen)
	if unseen != 1 {
		t.Fatalf("the earlier change of the file was reviewed by the panel (%d left)", unseen)
	}
}

// Not knowing whether a database user is shared never reads as "not shared".
func TestDropParamsNeedAnAnswer(t *testing.T) {
	s := testServer(t)
	s.db.Close()
	if p, err := s.dbDropParams("mysql", "d", 1, []string{"u"}); err == nil || len(p.Users) != 0 {
		t.Fatalf("%+v, %v", p, err)
	}
}
