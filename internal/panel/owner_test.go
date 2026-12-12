package panel

import (
	"path/filepath"
	"testing"

	"sova/internal/store"
)

func TestDomainFree(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := &Server{db: db}
	for _, q := range []string{
		`INSERT INTO users (id, login, role, password_hash) VALUES (1, 'admin', 'admin', 'x'), (2, 'olena', 'user', 'x'), (3, 'petro', 'user', 'x')`,
		`INSERT INTO sysusers (id, name, panel_user_id) VALUES (1, 'olena', 2), (2, 'petro', 3), (3, 'adm', NULL)`,
		`INSERT INTO sites (id, domain, sysuser_id, doc_root) VALUES (1, 'olena.com', 1, 'x'), (2, 'shop.petro.net', 2, 'x'), (3, 'panel.example', 3, 'x')`,
		`INSERT INTO site_aliases (site_id, name) VALUES (1, 'olena.org')`,
		`INSERT INTO dns_zones (name, user_id) VALUES ('admin-zone.test', NULL)`,
		`INSERT INTO mail_domains (name, user_id) VALUES ('mail.petro.net', 3)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	olena, petro, admin := &User{ID: 2, Role: "user"}, &User{ID: 3, Role: "user"}, &User{ID: 1, Role: "admin"}
	cases := []struct {
		u    *User
		name string
		want bool
	}{
		{olena, "blog.olena.com", true},
		{olena, "olena.com", true},
		{olena, "x.olena.org", true},
		{olena, "olenacom.net", true},
		{olena, "evil.shop.petro.net", false}, // under someone else's site
		{olena, "petro.net", false},           // above someone else's site
		{olena, "shop.petro.net", false},
		{olena, "x.mail.petro.net", false},
		{olena, "www.panel.example", false}, // under an admin's site
		{olena, "a.admin-zone.test", false}, // under an admin's zone
		{olena, "*.petro.net", false},
		{olena, "com.ua", false}, // a public suffix
		{olena, "pp.ua", false},  // a public suffix
		{olena, "shop.pp.ua", true},
		{petro, "new.petro.net", true},
		{petro, "olena.com", false},
		{admin, "evil.shop.petro.net", true},
	}
	for _, c := range cases {
		if got := s.domainFree(c.u, c.name); got != c.want {
			t.Errorf("user %d, %s: got %v, want %v", c.u.ID, c.name, got, c.want)
		}
	}
}
