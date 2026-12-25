package agent

import (
	"io"
	"log/slog"
	"os"
	"testing"
)

func TestCloseLeftHomes(t *testing.T) {
	if os.Getegid() < 1000 {
		t.Skip("needs an ordinary group")
	}
	root := t.TempDir()
	home := func(name string, dirs ...string) string {
		for _, d := range append([]string{""}, dirs...) {
			if err := os.Mkdir(root+"/"+name+d, 0o750); err != nil {
				t.Fatal(err)
			}
		}
		return root + "/" + name
	}
	gone := home("gone", "/data", "/data/logs")
	live := home("live", "/data", "/data/logs")
	html := home("html")
	other := home("other", "/data", "/data/logs")
	if err := os.Chmod(other+"/data", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(live, root+"/link"); err != nil {
		t.Fatal(err)
	}
	closeLeftHomes(root, func(n string) bool { return n == "live" }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	for path, want := range map[string]os.FileMode{gone: 0o700, live: 0o750, html: 0o750, other: 0o750} {
		if st, err := os.Stat(path); err != nil || st.Mode().Perm() != want {
			t.Errorf("%s: %v %v, want %v", path, st.Mode().Perm(), err, want)
		}
	}
	if err := closeLeftHome(root + "/none"); err != nil {
		t.Error(err)
	}
	if _, err := os.Lstat(root + "/none"); err == nil {
		t.Error("a missing folder was made")
	}
}
