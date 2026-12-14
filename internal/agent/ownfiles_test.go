package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestOwnFiles(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "u/data/www/a")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"x.php", "y.php"} {
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.Symlink("/etc", filepath.Join(dir, "link"))
	ctx := context.Background()
	if got, err := ownFiles(ctx, root, []string{dir}); err != nil || len(got) != 2 {
		t.Fatal(got, err)
	}
	if got, err := ownFiles(ctx, root, []string{dir + "/x.php"}); err != nil || len(got) != 1 {
		t.Fatal(got, err)
	}
	for _, bad := range []string{"x.php", root, "/etc/passwd", dir + "/../a", dir + "/link/passwd", dir + "/link", dir + "/none"} {
		if got, err := ownFiles(ctx, root, []string{bad}); err == nil {
			t.Error(bad, got)
		}
	}
}
