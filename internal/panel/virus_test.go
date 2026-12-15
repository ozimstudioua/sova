package panel

import (
	"context"
	"testing"
	"time"

	"sova/internal/agent"
)

func TestVirus(t *testing.T) {
	s := testServer(t,
		`INSERT INTO users (id, login, role, password_hash) VALUES (7, 'olena', 'user', 'x'), (8, 'other', 'user', 'x')`,
		`INSERT INTO sysusers (id, name, panel_user_id) VALUES (70, 'olena', 7), (80, 'other', 8)`)
	f := withAgent(t, s)
	hits := func(l ...agent.VirusHit) {
		f.mu.Lock()
		f.data = map[string]any{"virus.status": agent.VirusStatus{Installed: true, BaseAt: 5}, "virus.scan": agent.VirusResult{Files: 9, Hits: l}}
		f.mu.Unlock()
	}
	a, b := agent.VirusHit{Path: "www/a.php", Signature: "X"}, agent.VirusHit{Path: "www/b.php", Signature: "Y"}
	hits(a, b)
	if c, _ := as(s.handleVirusScan, payUser, "POST", `{"owner": "other"}`); c != 404 {
		t.Error("another's files", c)
	}
	for _, want := range []float64{1, 0} { // the second time it waits already
		if c, v := as(s.handleVirusScan, payUser, "POST", `{"owner": ""}`); c != 202 || v["queued"] != want {
			t.Error(c, v)
		}
	}
	logf := func(string, ...any) {}
	run := func() {
		t.Helper()
		if err := s.taskVirusScan(context.Background(), `{"owner": "olena"}`, logf); err != nil {
			t.Fatal(err)
		}
	}
	run()
	if c, v := as(s.handleVirus, payOther, "GET", ""); c != 200 || len(v["hits"].([]any)) != 0 || len(v["owners"].([]any)) != 1 {
		t.Error("another client sees them", v)
	}
	if c, _ := as(s.handleVirusHit, payOther, "PUT", `{"state": "gone"}`, "id", "1"); c != 404 {
		t.Error(c)
	}
	if c, _ := as(s.handleVirusHit, payUser, "PUT", `{"state": "ignored"}`, "id", "1"); c != 200 {
		t.Error(c)
	}
	count := func(q string) (n int) {
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM virus_hits WHERE ` + q).Scan(&n)
		return
	}
	run()
	if count("ignored = 1") != 1 || count("1") != 2 {
		t.Error("a false alarm is forgotten")
	}
	a.Signature = "Z"
	hits(a)
	run()
	if count("ignored = 0 AND signature = 'Z'") != 1 || count("1") != 1 {
		t.Error("a new name for the file, and the other is clean now")
	}
	// At night, once.
	s.must(t, `DELETE FROM tasks`)
	_ = s.setSetting("virus", VirusSettings{Schedule: "weekly"})
	night := time.Date(2026, 12, 15, 3, 10, 0, 0, time.Local)
	for i, at := range []time.Time{night.Add(-2 * time.Hour), night, night.Add(time.Hour), night.AddDate(0, 0, 1), night.AddDate(0, 0, 7)} {
		s.nightVirus(context.Background(), at)
		var n int
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM tasks`).Scan(&n)
		if want := []int{0, 2, 2, 2, 4}[i]; n != want {
			t.Errorf("step %d: %d", i, n)
		}
		s.must(t, `UPDATE tasks SET status = 'done'`)
	}
}
