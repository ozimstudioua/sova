package panel

import (
	"testing"
	"time"
)

func TestHourlyPlan(t *testing.T) {
	at := func(h, m int) int64 { return time.Date(2026, 12, 22, h, m, 0, 0, localZone()).Unix() }
	for _, x := range []struct{ every, h, m, want int }{{1, 10, 0, 11}, {1, 10, 59, 11}, {6, 10, 5, 12}, {6, 12, 0, 18}, {12, 13, 0, 0}, {4, 23, 30, 0}} {
		last := at(x.h, x.m)
		p := &Plan{Enabled: true, Frequency: "hourly", Every: x.every, LastRunAt: &last}
		if n, ok := p.next(time.Now()); !ok || n.Hour() != x.want || n.Minute() != 0 || n.Unix() <= last || n.Unix()-last > int64(x.every)*3600 {
			t.Errorf("every %d from %d:%02d: %v", x.every, x.h, x.m, n)
		}
	}
}

func TestIncCheckDue(t *testing.T) {
	night := time.Date(2026, 12, 22, 3, 0, 0, 0, localZone())
	ago := func(d time.Duration) int64 { return night.Add(-d).Unix() }
	day := 24 * time.Hour
	for _, x := range []struct {
		name string
		p    Plan
		now  time.Time
		want bool
	}{
		{"never checked, at night", Plan{}, night, true},
		{"never checked, by day", Plan{}, night.Add(9 * time.Hour), false},
		{"three days ago", Plan{CheckedAt: ago(3 * day)}, night, false},
		{"eight days ago", Plan{CheckedAt: ago(8 * day)}, night, true},
		{"eight days ago, by day", Plan{CheckedAt: ago(8 * day)}, night.Add(9 * time.Hour), false},
		{"the server sleeps at night", Plan{CheckedAt: ago(10 * day)}, night.Add(9 * time.Hour), true},
		{"a problem yesterday", Plan{CheckedAt: ago(day), CheckError: "x"}, night, true},
	} {
		if got := incCheckDue(&x.p, x.now); got != x.want {
			t.Errorf("%s: %v", x.name, got)
		}
	}
}

func TestCheckIncPlan(t *testing.T) {
	admin, src := &User{Role: "admin"}, int64(1)
	good := Plan{Docker: "none", Encrypt: true}
	for _, x := range []struct {
		u     *User
		f     func(*Plan)
		store string
		want  string
	}{
		{admin, func(*Plan) {}, "sftp", ""},
		{&User{Role: "user"}, func(*Plan) {}, "sftp", "backup_inc_admin"},
		{admin, func(*Plan) {}, "gdrive", "backup_inc_storage"},
		{admin, func(p *Plan) { p.Encrypt = false }, "s3", "backup_inc_password"},
		{admin, func(p *Plan) { p.Docker = "all" }, "s3", "backup_inc_docker"},
		{admin, func(p *Plan) { p.SourceID = &src }, "s3", ""},
	} {
		p := good
		x.f(&p)
		if got := checkIncPlan(x.u, &p, &Storage{Type: x.store}); got != x.want {
			t.Errorf("%q, want %q", got, x.want)
		}
	}
}

// A wiped source server gives nearly empty copies: they must not push the good
// ones out.
func TestShrunk(t *testing.T) {
	s := testServer(t)
	src := int64(1)
	p := &Plan{ID: 9, Incremental: true, SourceID: &src}
	s.must(t, `INSERT INTO backup_plans (id, name, storage_id) VALUES (9, 'x', 1)`)
	add := func(full string) {
		s.must(t, `INSERT INTO backups (run, plan_id, storage_id, status, items) VALUES (?, 9, 1, 'done', ?)`, "r"+full, `[{"kind":"rdir","full":`+full+`},{"kind":"rdb","full":10}]`)
	}
	want := func(held, first bool) {
		t.Helper()
		if was, now, f := s.shrunk(p); (was > 0) != held || f != first {
			t.Fatal(was, now, f)
		}
	}
	want(false, false)
	add("1000")
	want(false, false)
	add("900")
	want(false, false)
	add("20")
	want(true, true)
	add("21")
	want(true, false)
	p.SourceID = nil
	want(false, false)
}
