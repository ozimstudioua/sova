package store

import (
	"path/filepath"
	"testing"
)

// Audit 61: a deleted client's invoices never free a number, and their
// money records stay in the archive.
func TestInvoiceNumbersAndArchive(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	next := func(uid int64) string {
		var n int
		if err := db.QueryRow(`INSERT INTO invoice_counters (year, last) VALUES ('2026', 1)
			ON CONFLICT (year) DO UPDATE SET last = last + 1 RETURNING last`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		num := "2026-" + string(rune('0'+n))
		if _, err := db.Exec(`INSERT INTO invoices (number, user_id, kind, amount) VALUES (?, ?, 'new', 100)`, num, uid); err != nil {
			t.Fatal(err)
		}
		return num
	}
	var ids []int64
	for _, l := range []string{"a1", "b2", "c3"} {
		res, err := db.Exec(`INSERT INTO users (login, password_hash, role) VALUES (?, 'x', 'user')`, l)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		ids = append(ids, id)
		next(id)
	}
	if _, err := db.Exec(`INSERT INTO payments (user_id, months, amount, paid_until) VALUES (?, 1, 100, 1)`, ids[1]); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM users WHERE id = ?`, ids[1]); err != nil {
		t.Fatal(err)
	}
	if got := next(ids[2]); got != "2026-4" {
		t.Fatalf("number after a deletion: %s", got)
	}
	var inv, pay int
	_ = db.QueryRow(`SELECT COUNT(*) FROM invoices_archive WHERE login = 'b2'`).Scan(&inv)
	_ = db.QueryRow(`SELECT COUNT(*) FROM payments_archive WHERE login = 'b2'`).Scan(&pay)
	if inv != 1 || pay != 1 {
		t.Fatalf("archive: %d invoices, %d payments", inv, pay)
	}
}

// Two clients in a row get the same ids: the archive keeps both, and gen
// tells the accounts apart.
func TestArchiveKeepsBothGenerations(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ids, gens := map[int64]bool{}, map[string]bool{}
	for i, l := range []string{"same", "same"} {
		res, err := db.Exec(`INSERT INTO users (login, password_hash, role) VALUES (?, 'x', 'user')`, l)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		var gen string
		if err := db.QueryRow(`SELECT gen FROM users WHERE id = ?`, id).Scan(&gen); err != nil || len(gen) != 32 {
			t.Fatalf("gen %q: %v", gen, err)
		}
		ids[id], gens[gen] = true, true
		for _, q := range []string{
			`INSERT INTO invoices (number, user_id, kind, amount) VALUES ('2026-' || ?2, ?1, 'new', 100)`,
			`INSERT INTO payments (user_id, months, amount, paid_until) VALUES (?1, 1, ?2, 1)`,
			`INSERT INTO settings (key, value) VALUES ('setup.user.' || ?1, ?2)`,
		} {
			if _, err := db.Exec(q, id, i+1); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.Exec(`DELETE FROM users WHERE id = ?`, id); err != nil {
			t.Fatal(err)
		}
	}
	if len(ids) != 1 || len(gens) != 2 {
		t.Fatalf("want one id used twice with two gens: %v %v", ids, gens)
	}
	var inv, pay, left int
	_ = db.QueryRow(`SELECT COUNT(DISTINCT number) FROM invoices_archive`).Scan(&inv)
	_ = db.QueryRow(`SELECT COUNT(*) FROM payments_archive`).Scan(&pay)
	_ = db.QueryRow(`SELECT COUNT(*) FROM settings WHERE key LIKE 'setup.user.%'`).Scan(&left)
	if inv != 2 || pay != 2 || left != 0 {
		t.Fatalf("archive: %d invoices, %d payments; %d settings left", inv, pay, left)
	}
}
