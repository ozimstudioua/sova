package agent

import (
	"context"
	"os"
	"slices"
	"testing"
	"time"
)

func TestQuietDBs(t *testing.T) {
	d := t.TempDir()
	for _, f := range []string{"/pg/_data/18/docker/PG_VERSION", "/pg/_data/18/docker/base/5/PG_VERSION", "/app/_data/x", "/app/_data/site.db", "/off/_data/ibdata1", "/lite/_data/a/my.sqlite3"} {
		_ = os.MkdirAll(d+f[:len(f)-len("/x")], 0o755)
		_ = os.RemoveAll(d + f)
		_ = os.MkdirAll(d+f, 0o755)
		_ = os.RemoveAll(d + f)
		body := "x"
		if f == "/lite/_data/a/my.sqlite3" {
			body = "SQLite format 3\x00..."
		}
		if err := os.WriteFile(d+f, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	box := func(id, vol string, rw, running, paused bool) (c dockerMounts) {
		c.ID, c.Name, c.State.Running, c.State.Paused = id, "/"+id, running, paused
		c.Mounts = append(c.Mounts, struct {
			Source string
			RW     bool
		}{d + "/" + vol + "/_data", rw})
		return c
	}
	all := []dockerMounts{box("pg", "pg", true, true, false), box("reader", "pg", false, true, false), box("second", "pg", true, true, false),
		box("app", "app", true, true, false), box("off", "off", true, false, false), box("lite", "lite", true, true, true)}
	got := quietDBs(all, d, nil)
	if len(got) != 2 || got[0].dir != d+"/pg/_data/18/docker" || !slices.Equal(got[0].names, []string{"pg", "second"}) ||
		got[1].dir != d+"/lite/_data/a" || len(got[1].ids) != 0 {
		t.Fatalf("%+v", got)
	}
	for _, ex := range []string{d + "/pg/", "docker", d + "/*/_data/18"} {
		if got := quietDBs(all, d, []string{ex}); len(got) != 1 {
			t.Error(ex, got)
		}
	}
	if got := quietDBs(all, d+"/pg/_data/18", nil); len(got) != 1 {
		t.Error("a folder within a volume", got)
	}
	if got := quietDBs(all, d+"/app", nil); len(got) != 0 {
		t.Error(got)
	}
}

func TestChangedSince(t *testing.T) {
	t0 := time.Now()
	old, f := t0.Add(-time.Hour), func(size int64, m time.Time) quietFile { return quietFile{0o600, size, m} }
	dir := quietFile{os.ModeDir | 0o700, 0, old}
	now := map[string]quietFile{".": dir, "same": f(1, old), "grew": f(2, old), "just": f(1, t0), "new": f(1, old), "was-dir": f(1, old)}
	was := map[string]quietFile{".": dir, "same": f(1, old), "grew": f(1, old), "just": f(1, t0), "left": f(1, old), "was-dir": dir}
	again, gone := changedSince(now, was, t0.Add(-time.Second))
	slices.Sort(gone)
	if !slices.Equal(again, []string{".", "grew", "just", "new", "was-dir"}) || !slices.Equal(gone, []string{"left", "was-dir"}) {
		t.Error(again, gone)
	}
}

func TestStandstillRefusals(t *testing.T) {
	if _, err := standstill(context.Background(), quietDB{dir: "/a:b"}, t.TempDir()+"/x"); err == nil {
		t.Error("a colon would split the mount")
	}
}
