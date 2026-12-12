package panel

import (
	"path/filepath"
	"testing"

	"sova/internal/store"
)

func TestDocRootShared(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := &Server{db: db}
	for _, q := range []string{
		`INSERT INTO sysusers (id, name) VALUES (1, 'anna'), (2, 'petro')`,
		`INSERT INTO sites (id, domain, sysuser_id, doc_root) VALUES
			(1, 'a.com', 1, 'a.com'), (2, 'b.com', 1, 'b.com/public'), (3, 'c.com', 2, 'a.com')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	cases := []struct {
		owner, site int64
		root, want  string
	}{
		{1, 1, "a.com", ""},          // itself only
		{1, 0, "a.com", "a.com"},     // same folder
		{1, 0, "a.com/sub", "a.com"}, // inside another site
		{1, 0, "b.com", "b.com"},     // around another site
		{1, 0, "b.com2", ""},         // a different name, not a parent
		{2, 0, "b.com", ""},          // another owner's folders don't count
		{2, 3, "a.com", ""},
	}
	for _, c := range cases {
		if got := s.docRootShared(c.owner, c.site, c.root); got != c.want {
			t.Errorf("owner %d site %d %q: got %q, want %q", c.owner, c.site, c.root, got, c.want)
		}
	}
}
