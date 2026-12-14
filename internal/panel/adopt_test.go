package panel

import (
	"context"
	"strings"
	"testing"
	"time"
)

// The way back leaves alone what got the id of a deleted record.
func TestAdoptedRows(t *testing.T) {
	s, f := twoClients(t)
	a := &adopted{Sites: []int64{1, 2, 99}, saved: time.Now().Unix() + 5}
	for _, id := range []int64{1, 2} {
		if err := a.mark(s.db, "sites", id); err != nil {
			t.Fatal(err)
		}
	}
	old := &adopted{saved: a.saved} // written before there were marks
	s.must(t, "DELETE FROM sites WHERE id = 2")
	s.must(t, "INSERT INTO sites (id, domain, sysuser_id, doc_root, created_at) VALUES (2, 'after.example', 2, 'after.example', unixepoch() + 60)")
	for _, x := range []*adopted{a, old} {
		rows, err := x.rows(s.db, "sites", a.Sites)
		if err != nil || len(rows) != 1 || rows[0].id != 1 {
			t.Fatal(rows, err)
		}
	}
	// Replaced between the look and the act.
	if err := s.dropAdopted(context.Background(), adoptedRow{2, a.Marks["sites 2"]}); err != nil || len(f.all("site.remove")) != 0 {
		t.Fatal(err, f.all("site.remove"))
	}
	if err := s.dropAdopted(context.Background(), adoptedRow{1, a.Marks["sites 1"]}); err != nil || len(f.all("site.remove")) != 1 || !strings.Contains(f.all("site.remove")[0], "anna.com") {
		t.Fatal(err, f.all("site.remove"))
	}
	var left string
	if err := s.db.QueryRow("SELECT group_concat(domain) FROM sites").Scan(&left); err != nil || left != "after.example" {
		t.Fatal(left, err)
	}
	for table, id := range map[string]int64{"sysusers": 1, "users": 7, "databases": 1} {
		if err := a.mark(s.db, table, id); err != nil {
			t.Fatal(err)
		}
		if rows, err := a.rows(s.db, table, []int64{id}); err != nil || len(rows) != 1 {
			t.Fatal(table, rows, err)
		}
	}
	s.db.Close()
	if _, err := a.rows(s.db, "sites", a.Sites); err == nil {
		t.Fatal("an unreadable record passed for a deleted one")
	}
}

func TestPHPFromOtherPanel(t *testing.T) {
	js := `{"upload_max_filesize":"100M","post_max_size":"200M","max_execution_time":"120","memory_limit":"512M","opcache.max_accelerated_files":"1",
		"sendmail_path":"/usr/sbin/sendmail -t -i -f 'admin@example.com'","session.save_path":"/x","max_input_vars":"10000"}`
	site := MigSite{MaxBodyMB: 128, MemoryLimit: "256M", UploadMax: "128M", MaxExecTime: 60}
	phpLimitsFrom(js, &site)
	if site.MemoryLimit != "512M" || site.UploadMax != "100M" || site.MaxBodyMB != 200 || site.MaxExecTime != 120 {
		t.Errorf("limits: %+v", site)
	}
	ini := phpIniFrom(js).Ini
	if ini["max_input_vars"] != "10000" || ini["session.save_path"] != "" {
		t.Errorf("ini: %v", ini)
	}
	if v := sendmailFrom(js); v != "/usr/sbin/sendmail -t -i -f admin@example.com" {
		t.Errorf("sendmail_path: %q", v)
	}
	if v := sendmailFrom(`{"sendmail_path":"/usr/sbin/sendmail -f 'a@b.c; rm x'"}`); v != "" {
		t.Errorf("unsafe sendmail_path taken over: %q", v)
	}
	phpLimitsFrom(`{"memory_limit":"-1","max_execution_time":"0"}`, &site)
	if site.MemoryLimit != "512M" || site.MaxExecTime != 120 {
		t.Errorf("odd limits taken over: %+v", site)
	}
}
