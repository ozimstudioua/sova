package fsop

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTrash(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	put := func(p, text string) {
		t.Helper()
		_ = os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o755)
		if err := os.WriteFile(filepath.Join(dir, p), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	has := func(p string) bool { _, err := os.Lstat(filepath.Join(dir, p)); return err == nil }
	run := func(op Op) error { return Run(root, op, nil, &bytes.Buffer{}) }
	put("www/a/index.php", "a")
	put("www/b/index.php", "b")
	both := []string{"www/a", "www/b/index.php"}

	if err := run(Op{Op: "trash", Paths: both, To: "0123456789ab"}); err != nil {
		t.Fatal(err)
	}
	if has("www/a") || has("www/b/index.php") || !has(".trash/0123456789ab/0/a/index.php") || !has(".trash/0123456789ab/1/index.php") {
		t.Fatal("not moved")
	}
	var out bytes.Buffer
	if err := Run(root, Op{Op: "list"}, nil, &out); err != nil || strings.Contains(out.String(), ".trash") {
		t.Fatal("the trash shows in the listing", out.String(), err)
	}

	// Something took a place meanwhile: nothing is put back, nothing lost.
	put("www/b/index.php", "new")
	if err := run(Op{Op: "untrash", Paths: both, To: "0123456789ab"}); !errors.Is(err, ErrExists) {
		t.Fatal(err)
	}
	if has("www/a") || !has(".trash/0123456789ab/0/a/index.php") {
		t.Fatal("half put back")
	}
	_ = os.RemoveAll(filepath.Join(dir, "www/b")) // the folder itself is gone too
	if err := run(Op{Op: "untrash", Paths: both, To: "0123456789ab"}); err != nil {
		t.Fatal(err)
	}
	if !has("www/a/index.php") || !has("www/b/index.php") || has(".trash/0123456789ab") {
		t.Fatal("not put back")
	}

	// A folder with no files in it gives way; one with a file does not.
	if err := run(Op{Op: "trash", Paths: both, To: "0123456789ae"}); err != nil {
		t.Fatal(err)
	}
	_ = os.MkdirAll(filepath.Join(dir, "www/a/x/y"), 0o755)
	put("www/b/index.php", "new")
	if err := run(Op{Op: "untrash", Paths: both, To: "0123456789ae"}); !errors.Is(err, ErrExists) || !has("www/a/x/y") {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(dir, "www/b/index.php"))
	if err := run(Op{Op: "untrash", Paths: both, To: "0123456789ae"}); err != nil || !has("www/a/index.php") || has("www/a/x") {
		t.Fatal("an empty folder is in the way", err)
	}

	// One path that is not there: the others stay in their places.
	if err := run(Op{Op: "trash", Paths: []string{"www/a", "www/none"}, To: "0123456789ac"}); err == nil || !has("www/a/index.php") || has(".trash/0123456789ac") {
		t.Fatal("half moved", err)
	}
	for _, op := range []Op{
		{Op: "trash", Paths: []string{"."}, To: "0123456789ad"}, {Op: "trash", Paths: []string{".trash"}, To: "0123456789ad"},
		{Op: "trash", Paths: []string{"www/a"}, To: "../../x"}, {Op: "untrash", Paths: []string{"../a"}, To: ""},
	} {
		if run(op) == nil {
			t.Fatal("accepted", op)
		}
	}
}
