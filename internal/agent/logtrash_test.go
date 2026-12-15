package agent

import (
	"context"
	"os"
	"testing"
)

func TestLogTrash(t *testing.T) {
	home := t.TempDir()
	if err := os.Chmod(home, 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home+"/data/logs", 0750); err != nil {
		t.Fatal(err)
	}
	p := LogTrashParams{Path: "logs/site-frontend.access.log", Token: "0123456789abcdef01234567"}
	act := func(action string) error {
		p.Action = action
		return logTrash(context.Background(), home, os.Geteuid(), os.Getegid(), p)
	}
	file := home + "/data/" + p.Path
	f, err := os.OpenFile(file, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0640)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString("past"); err != nil {
		t.Fatal(err)
	}
	if err := act("trash"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("new"); err != nil {
		t.Fatal(err)
	}
	if err := act("restore"); err != nil {
		t.Fatal(err)
	}
	for dest, want := range map[string]string{file: "new", file + ".restored-01234567": "past"} {
		if b, err := os.ReadFile(dest); err != nil || string(b) != want {
			t.Fatal(dest, err, string(b))
		}
	}
	p.Path += ".1.gz"
	if err := os.WriteFile(file+".1.gz", []byte("archive"), 0640); err != nil {
		t.Fatal(err)
	}
	if err := act("trash"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file + ".1.gz"); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := act("purge"); err != nil {
		t.Fatal(err)
	}
	if err := act("restore"); err == nil {
		t.Fatal("restored purged log")
	}
	if err := os.Symlink(file, home+"/data/logs/link.log"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"logs/link.log", "logs/../test.log", "www/a.log", "logs", "logs/sub/test.log"} {
		p.Path = name
		if err := act("trash"); err == nil {
			t.Fatal(name)
		}
	}
}

func TestLogRestoreConflict(t *testing.T) {
	home := t.TempDir()
	if err := os.Chmod(home, 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home+"/data/logs", 0750); err != nil {
		t.Fatal(err)
	}
	p := LogTrashParams{Path: "logs/site.log.1.gz", Token: "0123456789abcdef01234567"}
	act := func(action string) error {
		p.Action = action
		return logTrash(t.Context(), home, os.Geteuid(), os.Getegid(), p)
	}
	dest := home + "/data/" + p.Path
	copyName := dest + ".restored-01234567"
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(name, []byte(body), 0640); err != nil {
			t.Fatal(err)
		}
	}
	write(dest, "old")
	if err := act("trash"); err != nil {
		t.Fatal(err)
	}
	write(dest, "new")
	write(copyName, "existing")
	if err := act("restore"); err == nil {
		t.Fatal("replaced an occupied file")
	}
	for name, want := range map[string]string{dest: "new", copyName: "existing", home + "/.sova-log-trash/" + p.Token: "old"} {
		if data, err := os.ReadFile(name); err != nil || string(data) != want {
			t.Fatal(name, err, string(data))
		}
	}
	if err := os.Remove(copyName); err != nil {
		t.Fatal(err)
	}
	if err := act("restore"); err != nil {
		t.Fatal(err)
	}
	p.Path += ".restored-01234567"
	if err := act("trash"); err != nil {
		t.Fatal(err)
	}
	if err := act("purge"); err != nil {
		t.Fatal(err)
	}
}
