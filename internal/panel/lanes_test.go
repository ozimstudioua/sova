package panel

import (
	"path/filepath"
	"testing"

	"sova/internal/store"
)

// Every kind of task is picked up by exactly the lane that is woken for it.
func TestLanesAgree(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, kind := range []string{"site.apply", "backup.run", "migrate.site", "deploy.git", "cms.install",
		"staging.sync", "staging.restore", "staging.delete", "docker.deploy", "dbimport.run", "dbimport.doctor", "virus.scan", "db.install", "os.upgrade", "php.install"} {
		if _, err := db.Exec(`DELETE FROM tasks`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO tasks (kind, login, target, params) VALUES (?, '', '', '{}')`, kind); err != nil {
			t.Fatal(err)
		}
		for lane, cond := range laneCond {
			var n int
			_ = db.QueryRow(`SELECT COUNT(*) FROM tasks WHERE ` + cond).Scan(&n)
			if want := lane == laneOf(kind); (n == 1) != want {
				t.Errorf("%s: lane %s picks it: %v, should: %v", kind, lane, n == 1, want)
			}
		}
	}
}
