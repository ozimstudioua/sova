package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestSystemReboot(t *testing.T) {
	// Only stub binaries can be found. Never call the machine's systemd.
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write("systemctl", "echo inactive")
	write("systemd-run", `echo "$@" > "$0.args"`)
	for _, body := range []string{"null", "{}", `{"confirm":false}`, `{"confirm":true,"command":"other"}`} {
		if _, err := handleSystemReboot(context.Background(), []byte(body)); err == nil {
			t.Fatal(body)
		}
	}
	const yes = `{"confirm":true}`
	write("systemctl", "echo active")
	if _, err := handleSystemReboot(context.Background(), []byte(yes)); err == nil {
		t.Fatal("accepted during update")
	}
	record := filepath.Join(dir, "systemd-run.args")
	if _, err := os.Stat(record); !os.IsNotExist(err) {
		t.Fatal("scheduled prematurely")
	}
	write("systemctl", "echo inactive")
	if _, err := handleSystemReboot(context.Background(), []byte(yes)); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(record)
	if err != nil || string(b) != "--quiet --collect --unit=sova-reboot --on-active=5s --timer-property=AccuracySec=100ms /usr/bin/systemctl reboot\n" {
		t.Fatal(string(b), err)
	}
}
