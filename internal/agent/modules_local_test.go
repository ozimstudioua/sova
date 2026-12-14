package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalModule(t *testing.T) {
	src := t.TempDir()
	put := func(j string) { _ = os.WriteFile(filepath.Join(src, "module.json"), []byte(j), 0o644) }
	_ = os.WriteFile(filepath.Join(src, "run"), []byte("x"), 0o755)
	for _, bad := range []string{
		`{"name":"ai","version":"1.0.0"}`, `{"name":"x-../a","version":"1.0.0"}`, `{"name":"x-a","version":"1"}`,
		`{"name":"x-a","version":"1.0.0","clients":true}`, `{"name":"x-a","version":"1.0.0","access":["root"]}`,
	} {
		put(bad)
		if _, err := checkLocal(src); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	put(`{"name":"x-a","version":"1.0.0","access":["processes","journal"]}`)
	if _, err := checkLocal(src); err != nil {
		t.Fatal(err)
	}
	to := filepath.Join(t.TempDir(), "x-a")
	if err := copyPlain(src, to); err != nil {
		t.Fatal(err)
	}
	_ = os.Symlink("/etc/shadow", filepath.Join(src, "ui"))
	if err := copyPlain(src, to); err == nil {
		t.Fatal("a link was copied")
	}
	_ = os.Remove(filepath.Join(src, "run"))
	_ = os.Symlink("/bin/sh", filepath.Join(src, "run"))
	if _, err := checkLocal(src); err == nil {
		t.Fatal("a link as the program")
	}

	// The panel's way in is closed for local names.
	raw, _ := json.Marshal(ModuleParams{Name: "x-a", Version: "1.0.0"})
	if _, err := handleModule(context.Background(), raw); err == nil || !strings.Contains(err.Error(), "console") {
		t.Fatal("the panel may install a local module", err)
	}
}

// The unit of SOVA's own modules stays closed; access opens only what it names.
func TestModuleServiceUnit(t *testing.T) {
	u, err := moduleService("ai", nil)
	if err != nil || !strings.Contains(u, "ProtectProc=invisible\n") || strings.Contains(u, "SupplementaryGroups") || strings.Contains(u, "%!") || !strings.HasSuffix(u, "TasksMax=64\n") {
		t.Fatal(err, u)
	}
	u, _ = moduleService("x-a", []string{"processes", "journal"})
	if !strings.Contains(u, "ProtectProc=default\n") || !strings.Contains(u, "SupplementaryGroups=systemd-journal\n") || !strings.Contains(u, "DynamicUser=yes") {
		t.Fatal(u)
	}
}
