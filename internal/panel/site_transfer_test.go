package panel

import (
	"context"
	"fmt"
	"testing"
	"time"

	"sova/internal/agent"
)

func TestSiteTransfer(t *testing.T) {
	s := testServer(t,
		`INSERT INTO users (id, login, role, password_hash) VALUES (7, 'ozim', 'user', 'x')`,
		`INSERT INTO sysusers (id, name, panel_user_id) VALUES (3, 'ozim', 7)`,
		`INSERT INTO sites (id, domain, sysuser_id, doc_root, status) VALUES
 (1, 'studio.example', 3, 'studio.example', 'active'),
 (2, 'bill.studio.example', 3, 'bill.studio.example/public', 'active'),
 (3, 'other.example', 3, 'other.example', 'active'),
 (4, 'shared.studio.example', 3, 'other.example/shared', 'active')`,
		`INSERT INTO dns_zones (name, user_id) VALUES ('studio.example', 7), ('other.example', 7), ('old.studio.example', 7)`,
		`INSERT INTO mail_domains (name, user_id) VALUES ('studio.example', 7), ('old.studio.example', 7)`,
		`INSERT INTO databases (engine, name, user_id, site_id) VALUES ('mysql', 'bill', 7, 2), ('mysql', 'other', 7, 3)`,
		`INSERT INTO ftp_accounts (login, sysuser_id, dir, password_hash) VALUES ('a', 3, 'www/studio.example', 'x'), ('b', 3, 'www/other.example', 'x'), ('c', 3, '', 'x')`,
		`INSERT INTO cron_jobs (sysuser_id, schedule, command) VALUES (3, '* * * * *', 'php /var/www/ozim/data/www/bill.studio.example/cron.php'), (3, '* * * * *', 'php /var/www/ozim/data/www/other.example/cron.php')`,
	)
	post := func(site, body string, want int) {
		t.Helper()
		if code, out := as(s.handleSiteTransfer, payAdmin, "POST", body, "id", site); code != want {
			t.Fatal(site, body, code, out)
		}
	}
	post("1", `{"owner":"ozim","subdomains":true}`, 400)
	post("1", `{"owner":"no such","subdomains":true}`, 400)
	// shared.studio.example lives in the folder of other.example, which stays.
	post("1", `{"owner":"studio","subdomains":true}`, 409)
	s.must(t, "UPDATE sites SET doc_root='shared.studio.example' WHERE id=4")
	post("1", `{"owner":"studio","subdomains":true}`, 200)
	s.want(t, 1, "SELECT count(*) FROM sysusers WHERE name='studio' AND panel_user_id IS NULL")
	s.want(t, 3, "SELECT count(*) FROM sites WHERE sysuser_id=(SELECT id FROM sysusers WHERE name='studio') AND status='pending'")
	s.want(t, 1, "SELECT count(*) FROM sites WHERE id=3 AND sysuser_id=3")
	s.want(t, 3, "SELECT count(*) FROM tasks WHERE kind='site.transfer'")
	s.want(t, 1, "SELECT count(*) FROM tasks WHERE kind='site.transfer' AND site_id=2 AND params LIKE '%\"dir\":\"bill.studio.example\"%'")
	// The administrator's now; what belongs to other.example stays with ozim.
	s.want(t, 1, "SELECT count(*) FROM dns_zones WHERE user_id IS NULL AND name='studio.example'")
	s.want(t, 1, "SELECT count(*) FROM dns_zones WHERE user_id=7")
	s.want(t, 2, "SELECT count(*) FROM mail_domains WHERE user_id IS NULL")
	s.want(t, 1, "SELECT count(*) FROM dns_zones WHERE user_id IS NULL AND name='old.studio.example'")
	s.want(t, 1, "SELECT count(*) FROM databases WHERE user_id IS NULL AND name='bill'")
	s.want(t, 1, "SELECT count(*) FROM ftp_accounts WHERE sysuser_id=3 AND login='b'")
	s.want(t, 2, "SELECT count(*) FROM ftp_accounts WHERE sysuser_id=3")
	s.want(t, 1, "SELECT count(*) FROM cron_jobs WHERE command='php /var/www/studio/data/www/bill.studio.example/cron.php'")
	s.want(t, 1, "SELECT count(*) FROM cron_jobs WHERE sysuser_id=3")
	// Not while a site of the owner has a task.
	s.must(t, "INSERT INTO tasks (kind, site_id, login, target, params) VALUES ('site.apply', 3, 'x', 'other.example', '{}')")
	post("3", `{"owner":"studio"}`, 409)
}

// What the panel wrote stays its own after a restart.
func TestQuietSurvivesRestart(t *testing.T) {
	s := testServer(t)
	q := s.panelWriting("ozim", "www/studio.example", "move")
	s.quietEnded() // the panel stopped while writing, and began again
	list := s.quietFor("ozim")
	if len(list) != 1 || !list[0].done || list[0].by != "move" || !list[0].covers("www/studio.example/index.php", q.began.Unix()) {
		t.Fatal(list)
	}
	if len(s.quietFor("other")) != 0 {
		t.Fatal("another owner")
	}
	s.quietSettled("ozim", list, list[0].ended.Add(time.Second))
	if len(s.quietFor("ozim")) != 0 {
		t.Fatal("not settled")
	}
}

// A certificate left "being issued" by a task that failed silently is
// turned into an error to try again; one waiting for DNS records is not.
func TestStaleIssue(t *testing.T) {
	s := testServer(t,
		`INSERT INTO sysusers (id, name) VALUES (1, 'o')`,
		`INSERT INTO sites (id, domain, sysuser_id, doc_root) VALUES (1, 'a.example', 1, 'a'), (2, 'b.example', 1, 'b'), (3, 'c.example', 1, 'c')`,
		`INSERT INTO certificates (site_id, kind, challenge, names, status, dns_records, updated_at) VALUES
 (1, 'letsencrypt', 'http', '[]', 'pending', '[]', unixepoch() - 3600),
 (2, 'letsencrypt', 'dns', '[]', 'pending', '[{"name":"x"}]', unixepoch() - 3600),
 (3, 'letsencrypt', 'http', '[]', 'pending', '[]', unixepoch() - 3600)`,
		`INSERT INTO tasks (kind, site_id, login, target, params) VALUES ('ssl.issue', 3, 'x', 'c.example', '{}')`,
	)
	s.staleIssues()
	s.want(t, 1, "SELECT count(*) FROM certificates WHERE status = 'error'")
	s.want(t, 1, "SELECT count(*) FROM certificates WHERE site_id = 1 AND status = 'error'")
}

// The last part of a pass that began before the panel wrote keeps the
// mark: the next pass looks back to before the writing and would find the
// files written there as news.
func TestQuietKeptByPassInParts(t *testing.T) {
	now := time.Now().Unix()
	s := testServer(t, fmt.Sprintf(`INSERT INTO sysusers (id, name, files_scan_at, files_scan_next, files_scan_pass) VALUES (7, 'ozim', %d, 'www/m', %d)`, now-7200, now-3600))
	f := withAgent(t, s)
	f.data = map[string]any{"files.scan": map[string]*agent.FileScanResult{"ozim": {}}}
	q := s.panelWriting("ozim", "www/coolfacts.example", "move")
	s.panelWrote("ozim", q, true)
	s.must(t, "UPDATE watch_quiet SET began = ?, ended = ?", now-1900, now-1800) // in the middle of the pass
	o := watchOwner{id: 7, name: "ozim", since: now - 7200, next: "www/m", pass: now - 3600}
	s.scanOwner(context.Background(), s.watchSettings(), o)
	if len(s.quietFor("ozim")) != 1 {
		t.Fatal("the mark went with a pass that began before the writing")
	}
	s.want(t, int(now-3600), "SELECT files_scan_at FROM sysusers WHERE id = 7")
	// The next pass begins after the writing: it settles the mark.
	o = watchOwner{id: 7, name: "ozim", since: now - 3600}
	s.scanOwner(context.Background(), s.watchSettings(), o)
	if len(s.quietFor("ozim")) != 0 {
		t.Fatal("not settled by a pass begun after the writing")
	}
}

// With the watch off no whole scan settles what the panel wrote: old
// finished marks and those of removed owners go anyway.
func TestQuietPruned(t *testing.T) {
	s := testServer(t, `INSERT INTO sysusers (id, name) VALUES (7, 'ozim')`)
	now := time.Now()
	old := s.panelWriting("ozim", "www/a", "files:ozim")
	s.panelWrote("ozim", old, true)
	s.must(t, "UPDATE watch_quiet SET began = ?, ended = ? WHERE id = ?", now.Add(-9*24*time.Hour).Unix(), now.Add(-8*24*time.Hour).Unix(), old.id)
	running := s.panelWriting("ozim", "www/b", "git") // a long deploy, not over yet
	s.must(t, "UPDATE watch_quiet SET began = ? WHERE id = ?", now.Add(-9*24*time.Hour).Unix(), running.id)
	fresh := s.panelWriting("ozim", "www/c", "files:ozim")
	s.panelWrote("ozim", fresh, true)
	s.panelWriting("gone", "www/d", "move")
	s.quietPrune(now)
	s.want(t, 2, "SELECT count(*) FROM watch_quiet")
	s.want(t, 0, "SELECT count(*) FROM watch_quiet WHERE owner = 'gone' OR path = 'www/a'")
}

// A folder whose name differs only by "_" or by case stays with its owner,
// with its FTP accounts, jobs and file watch finds.
func TestSiteTransferNeighbourFolders(t *testing.T) {
	s := testServer(t,
		`INSERT INTO sysusers (id, name) VALUES (3, 'ozim')`,
		`INSERT INTO sites (id, domain, sysuser_id, doc_root, status) VALUES
 (1, 'one.example', 3, 'my_site', 'active'),
 (2, 'two.example', 3, 'my-site', 'active'),
 (3, 'three.example', 3, 'shop', 'active'),
 (4, 'four.example', 3, 'Shop', 'active')`,
		`INSERT INTO ftp_accounts (login, sysuser_id, dir, password_hash) VALUES
 ('a', 3, 'www/my_site/up', 'x'), ('b', 3, 'www/my-site/up', 'x'), ('c', 3, 'www/shop/up', 'x'), ('d', 3, 'www/Shop/up', 'x')`,
		`INSERT INTO cron_jobs (sysuser_id, schedule, command) VALUES
 (3, '* * * * *', 'cd /var/www/ozim/data/www/my_site'), (3, '* * * * *', 'cd /var/www/ozim/data/www/my-site'),
 (3, '* * * * *', 'cd /var/www/ozim/data/www/shop'), (3, '* * * * *', 'cd /var/www/ozim/data/www/Shop')`,
		`INSERT INTO file_events (sysuser_id, path, kind, size, ctime) VALUES
 (3, 'www/my_site/a.php', 'php', 1, 1), (3, 'www/my-site/a.php', 'php', 1, 1), (3, 'www/shop/a.php', 'php', 1, 1), (3, 'www/Shop/a.php', 'php', 1, 1)`,
	)
	for _, site := range []string{"1", "3"} {
		if code, out := as(s.handleSiteTransfer, payAdmin, "POST", `{"owner":"studio"}`, "id", site); code != 200 {
			t.Fatal(site, code, out)
		}
	}
	s.want(t, 2, "SELECT count(*) FROM ftp_accounts WHERE sysuser_id=3 AND login IN ('b','d')")
	s.want(t, 2, "SELECT count(*) FROM cron_jobs WHERE sysuser_id=3 AND command IN ('cd /var/www/ozim/data/www/my-site','cd /var/www/ozim/data/www/Shop')")
	s.want(t, 2, "SELECT count(*) FROM cron_jobs WHERE sysuser_id!=3 AND command IN ('cd /var/www/studio/data/www/my_site','cd /var/www/studio/data/www/shop')")
	s.want(t, 2, "SELECT count(*) FROM file_events WHERE sysuser_id=3 AND path IN ('www/my-site/a.php','www/Shop/a.php')")
	s.want(t, 2, "SELECT count(*) FROM file_events WHERE sysuser_id!=3")
}
