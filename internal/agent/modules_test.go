package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A module that does not start leaves nothing of a first install, and the old
// version of an update; a second try works.
func TestPutModule(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "ai")
	n := 0
	fresh := func(v string) string {
		n++
		f := filepath.Join(root, ".new", strings.Repeat("x", n), "ai")
		_ = os.MkdirAll(f, 0o755)
		_ = os.WriteFile(filepath.Join(f, "module.json"), []byte(`{"name":"ai","version":"`+v+`"}`), 0o644)
		return f
	}
	have := func() string { m, _ := ReadModule(dir); return m.Version }
	bad := map[string]bool{}
	start := func(ctx context.Context) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if bad[have()] {
			return errors.New("no answer from " + have())
		}
		return nil
	}
	removed := 0
	remove := func(ctx context.Context) error { removed++; return ctx.Err() }
	put := func(ctx context.Context, v, was string) string {
		if err := putModule(ctx, dir, fresh(v), was, start, remove); err != nil {
			return err.Error()
		}
		return ""
	}
	ctx := context.Background()

	bad["1"] = true
	if e := put(ctx, "1", ""); !strings.Contains(e, "not installed") || have() != "" || removed != 1 {
		t.Fatal(e, have(), removed)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("the folder stays")
	}
	// Stopped in the middle: the way back still runs.
	over, cancel := context.WithCancel(ctx)
	cancel()
	if e := put(over, "1", ""); strings.Contains(e, "could not be removed") || have() != "" {
		t.Fatal(e, have())
	}
	failing := func(context.Context) error { return errors.New("systemd says no") }
	if err := putModule(ctx, dir, fresh("1"), "", start, failing); err == nil || !strings.Contains(err.Error(), "systemd says no") || have() != "" {
		t.Fatal(err, have())
	}
	bad["1"] = false
	if e := put(ctx, "1", ""); e != "" || have() != "1" {
		t.Fatal(e, have())
	}
	bad["2"] = true
	if e := put(ctx, "2", "1"); !strings.Contains(e, "1 is back") || have() != "1" {
		t.Fatal(e, have())
	}
	if e := put(over, "3", "1"); !strings.Contains(e, "1 is back") || have() != "1" {
		t.Fatal(e, have())
	}
	bad["1"] = true
	if e := put(ctx, "2", "1"); !strings.Contains(e, "does not start either") || have() != "1" {
		t.Fatal(e, have())
	}
}
