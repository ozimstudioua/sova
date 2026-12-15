package store

import (
	"context"
	"database/sql"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// openAt makes a database as an older version of the panel left it.
func openAt(t *testing.T, path string, version int, seed ...string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(ON)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	run := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(context.Background(), q, args...); err != nil {
			t.Fatal(q, err)
		}
	}
	run(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at INTEGER NOT NULL DEFAULT (unixepoch()))`)
	files, _ := fs.Glob(migrations, "migrations/*.sql")
	sort.Strings(files)
	for _, f := range files {
		if v, _ := strconv.Atoi(strings.SplitN(filepath.Base(f), "_", 2)[0]); v <= version {
			body, _ := migrations.ReadFile(f)
			run(string(body))
			run(`INSERT INTO schema_migrations (version) VALUES (?)`, v)
		}
	}
	for _, q := range seed {
		run(q)
	}
}

// What was waiting when the panel was updated: tasks are bound to what they
// were made for, or to nothing; payments under way stay.
func TestMigrate044(t *testing.T) {
	path := filepath.Join(t.TempDir(), "p.db")
	openAt(t, path, 43,
		`INSERT INTO users (id, login, role, password_hash) VALUES (7, 'anna', 'user', 'x'), (8, 'bohdan', 'user', 'x')`,
		`INSERT INTO settings (key, value) VALUES ('pay_online', '{"liqpay":{"on":true,"id":"sandbox_i1"},"paypal":{"sandbox":false}}')`,
		`INSERT INTO backup_plans (id, name, storage_id, user_id) VALUES (1, 'night', 1, NULL), (2, 'mine', 1, 7)`,
		`INSERT INTO backups (id, run, storage_id, status, user_id) VALUES (1, 'r1', 1, 'done', 7), (2, 'r2', 1, 'done', 8)`,
		`INSERT INTO tasks (id, kind, user_id, login, target, params, status) VALUES
			(1, 'backup.run', NULL, 'system', 'night', '{"plan_id":1}', 'queued'),
			(2, 'cbackup.run', 7, 'anna', 'mine', '{"plan_id":2}', 'running'),
			(3, 'cbackup.run', 8, 'bohdan', 'mine', '{"plan_id":2}', 'queued'),
			(4, 'cbackup.delete', 7, 'anna', 'r1', '{"backup_id":1}', 'queued'),
			(5, 'cbackup.delete', 7, 'anna', 'r1', '{"backup_id":2}', 'queued'),
			(6, 'backup.run', NULL, 'system', 'night', '{"plan_id":1}', 'done')`,
		`INSERT INTO invoices (id, number, user_id, plan_name, kind, months, amount, currency, period_from, period_to) VALUES (5, '2026-00005', 7, 'p', 'renew', 1, 100, 'грн', 0, 1)`,
		`INSERT INTO online_payments (id, key, invoice_id, provider, ref, amount, currency, status) VALUES (3, 'k1', 5, 'liqpay', 'k1', 100, 'UAH', 'created'), (4, 'k2', 5, 'mono', 'm', 100, 'UAH', 'review')`,
	)
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for id, bound := range map[int]bool{1: true, 2: true, 3: false, 4: true, 5: false, 6: false} {
		var gen sql.NullString
		if err := db.QueryRow(`SELECT json_extract(params, '$.gen') FROM tasks WHERE id = ?`, id).Scan(&gen); err != nil || (gen.String != "") != bound {
			t.Error("task", id, gen, err)
		}
	}
	var n int
	_ = db.QueryRow(`SELECT COUNT(*) FROM tasks t JOIN users u ON u.gen = json_extract(t.params, '$.user_gen') WHERE t.id = 4 AND u.id = 7`).Scan(&n)
	if n != 1 {
		t.Error("the client is not on the task")
	}
	if _, err := db.Exec(`DELETE FROM users WHERE id = 7`); err != nil {
		t.Fatal(err)
	}
	_ = db.QueryRow(`SELECT COUNT(*) FROM online_payments WHERE number = '2026-00005' AND login = 'anna' AND invoice_id IS NULL AND test = (provider = 'liqpay')`).Scan(&n)
	if n != 2 {
		t.Error("payments under way are lost:", n)
	}
	var bad string
	if err := db.QueryRow(`PRAGMA foreign_key_check`).Scan(&bad); err != sql.ErrNoRows {
		t.Error("foreign keys", bad, err)
	}
}

// Databases that ran the trash and Docker for clients before they were
// released: from each of those versions, in the form they had then.
func TestMigrate059(t *testing.T) {
	for _, from := range []int{55, 56, 57, 58} {
		for _, old := range []bool{false, true} {
			path := filepath.Join(t.TempDir(), "p.db")
			seed := []string{
				`INSERT INTO users (id, login, role, password_hash) VALUES (7, 'anna', 'user', 'x')`,
				`INSERT INTO sysusers (id, name, panel_user_id) VALUES (70, 'anna', 7)`,
				`INSERT INTO sites (id, domain, sysuser_id, doc_root) VALUES (1, 'second.example', 70, 'second')`,
			}
			if from >= 56 {
				if old {
					seed = append(seed, `DROP TABLE docker_apps`,
						`CREATE TABLE docker_apps (name TEXT PRIMARY KEY, user_id INTEGER REFERENCES users(id) ON DELETE SET NULL, memory_mb INTEGER NOT NULL, disk_bytes INTEGER NOT NULL DEFAULT 0)`,
						`INSERT INTO docker_apps (name, user_id, memory_mb, disk_bytes) VALUES ('u7-a', 7, 300, 5)`)
				} else {
					seed = append(seed, `INSERT INTO docker_apps (name, user_id, disk_bytes) VALUES ('u7-a', 7, 5)`)
				}
			}
			if from >= 57 {
				// The first item was about another site that had the id 1.
				seed = append(seed, `UPDATE sites SET trashed = 1, status = 'deleting' WHERE id = 1`,
					`INSERT INTO trash (id, kind, ref, name, state, data, purge_at) VALUES (1, 'site', 1, 'first.example', 'purging', '{"files":true}', 1),
						(2, 'site', 1, 'second.example', 'in', '{}', 9999999999), (3, 'files', 0, 'a', 'in', '{}', 1), (4, 'files', 0, 'b', 'in', '{}', 1)`)
			}
			openAt(t, path, from, seed...)
			db, err := Open(path)
			if err != nil {
				t.Fatal(from, old, err)
			}
			count := func(q string) (n int) {
				t.Helper()
				if err := db.QueryRow(q).Scan(&n); err != nil {
					t.Fatal(from, old, q, err)
				}
				return n
			}
			if _, err := db.Exec(`INSERT INTO docker_apps (name, user_id) VALUES ('u7-b', 7)`); err != nil {
				t.Error(from, old, err)
			}
			if from >= 56 && count(`SELECT COUNT(*) FROM docker_apps WHERE name = 'u7-a' AND user_id = 7 AND disk_bytes = 5`) != 1 {
				t.Error(from, old, "the app is lost")
			}
			if from >= 57 && (count(`SELECT COUNT(*) FROM trash`) != 3 || count(`SELECT COUNT(*) FROM trash WHERE id = 1`) != 0) {
				t.Error(from, old, "the wrong items are left")
			}
			if from >= 57 {
				if _, err := db.Exec(`INSERT INTO trash (kind, ref, name, purge_at) VALUES ('site', 1, 'third.example', 1)`); err == nil {
					t.Error(from, old, "two items for one site")
				}
			}
			if _, err := db.Exec(`DELETE FROM sites; DELETE FROM sysusers; DELETE FROM users`); err != nil {
				t.Error(from, old, err)
			}
			if count(`SELECT COUNT(*) FROM docker_apps WHERE user_id IS NULL`) < 1 {
				t.Error(from, old, "the foreign key is lost")
			}
			db.Close()
		}
	}
}

func TestMigrate066(t *testing.T) {
	path := filepath.Join(t.TempDir(), "p.db")
	openAt(t, path, 64,
		`INSERT INTO users(id,login,role,password_hash) VALUES(7,'olena','user','x')`,
		`INSERT INTO databases(id,engine,name,user_id) VALUES(1,'mysql','shop',7)`,
		`INSERT INTO tasks(kind,status,params) VALUES('dbimport.run','running','{"db":1,"engine":"mysql","name":"shop"}'),('dbimport.run','done','{"db":1,"engine":"mysql","name":"shop"}')`,
		`INSERT INTO traffic(site_id,day,user_id,bytes_out) VALUES(5,'2026-12-15',7,900),(-7,'2026-12-15',7,100)`)
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var usage, site, bound int
	if err := db.QueryRow(`SELECT (SELECT bytes_out FROM traffic_usage WHERE user_id=7), (SELECT SUM(bytes_out) FROM traffic), (SELECT COUNT(*) FROM tasks t JOIN databases d ON json_extract(t.params,'$.gen')=d.gen WHERE t.status='running')`).Scan(&usage, &site, &bound); err != nil || usage != 1000 || site != 900 || bound != 1 {
		t.Fatal(usage, site, bound, err)
	}
}
