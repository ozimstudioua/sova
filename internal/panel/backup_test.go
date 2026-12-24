package panel

import (
	"strings"
	"testing"

	"sova/internal/agent"
)

func TestStoreAddressKeepsNoSecrets(t *testing.T) {
	a := storeAddress(agent.BackupTarget{Type: "s3", Bucket: "b1", Prefix: "x", AccessKey: "AK", SecretKey: "SK", Password: "pw", Key: "PEM"})
	for _, secret := range []string{"AK", "SK", "pw", "PEM"} {
		if strings.Contains(a, `"`+secret+`"`) {
			t.Errorf("secret %q stored in %s", secret, a)
		}
	}
	if !strings.Contains(a, `"bucket":"b1"`) {
		t.Errorf("bucket missing: %s", a)
	}
}

// A site whose folder was removed is not a failure, but the last copy that
// still has it stays, and a run with nothing in it is no copy.
func TestSiteFolderGone(t *testing.T) {
	s, f := twoClients(t)
	s.must(t, `UPDATE backup_plans SET keep = 1`)
	run := func() {
		t.Helper()
		if code, _ := s.as(tAdmin, "POST", "/backups/plans/1/run", ""); code != 202 {
			t.Fatal(code)
		}
		s.runTasks(t, "backup")
		s.must(t, `UPDATE backups SET run = 'run' || id`) // names are by the second
	}
	last := func() (status, msg string) {
		_ = s.db.QueryRow(`SELECT status, error FROM backups ORDER BY id DESC LIMIT 1`).Scan(&status, &msg)
		return
	}
	run()
	f.mu.Lock()
	f.data = map[string]any{"backup.site": agent.BackupItem{Missing: true}}
	f.mu.Unlock()
	for range 3 {
		run()
		if st, msg := last(); st != "done" || msg != "" {
			t.Fatal(st, msg)
		}
	}
	if n := s.num(t, `SELECT COUNT(*) FROM backups WHERE id = 1 AND status = 'done'`); n != 1 {
		t.Error("the last copy with the site is gone")
	}
	if n := s.num(t, `SELECT COUNT(*) FROM backups`); n != 2 {
		t.Error("runs left:", n)
	}
	s.must(t, `UPDATE backup_plans SET databases = 'none', mail = 'none', docker = 'none'`)
	run()
	if st, _ := last(); st != "failed" {
		t.Error("an empty run is", st)
	}
}
