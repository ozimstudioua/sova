package fsop

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setup(t *testing.T) (*os.Root, string) {
	dir := t.TempDir()
	base := filepath.Join(dir, "data")
	os.MkdirAll(filepath.Join(base, "www"), 0o755)
	os.WriteFile(filepath.Join(dir, "secret"), []byte("s"), 0o644)
	r, err := os.OpenRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r, base
}

func run(t *testing.T, r *os.Root, op Op, in string) (string, error) {
	var out bytes.Buffer
	err := Run(r, op, strings.NewReader(in), &out)
	return out.String(), err
}

func TestEscapes(t *testing.T) {
	r, base := setup(t)
	os.Symlink("../secret", filepath.Join(base, "www", "link"))
	os.Symlink("/etc", filepath.Join(base, "www", "etc"))
	for _, p := range []string{"www/link", "www/etc/passwd", "../secret", "/../secret"} {
		if out, err := run(t, r, Op{Op: "read", Path: p}, ""); err == nil {
			t.Errorf("read %s escaped: %s", p, out)
		}
	}
	if _, err := run(t, r, Op{Op: "upload", Path: "www/link"}, "x"); err == nil {
		// Writing replaces the link itself (rename), never the target.
		if b, _ := os.ReadFile(filepath.Join(filepath.Dir(base), "secret")); string(b) != "s" {
			t.Error("wrote through a symlink")
		}
	}
	if _, err := run(t, r, Op{Op: "delete", Paths: []string{"."}}, ""); err == nil {
		t.Error("deleting the root must fail")
	}
}

func TestFileOps(t *testing.T) {
	r, base := setup(t)
	if _, err := run(t, r, Op{Op: "upload", Path: "www/a.txt"}, "hello"); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, r, Op{Op: "upload", Path: "www/a.txt"}, "x"); err != ErrExists {
		t.Fatalf("overwrite without flag: %v", err)
	}
	if _, err := run(t, r, Op{Op: "write", Path: "www/a.txt", Overwrite: true}, "hello2"); err != nil {
		t.Fatal(err)
	}
	out, err := run(t, r, Op{Op: "read", Path: "www/a.txt"}, "")
	if err != nil || !strings.Contains(out, "hello2") {
		t.Fatalf("read: %v %s", err, out)
	}
	run(t, r, Op{Op: "mkdir", Path: "www/d"}, "")
	run(t, r, Op{Op: "copy", Path: "www/a.txt", To: "www/d/b.txt"}, "")
	if _, err := run(t, r, Op{Op: "copy", Path: "www/d", To: "www/d/x"}, ""); err == nil {
		t.Error("copy into itself")
	}
	run(t, r, Op{Op: "rename", Path: "www/d", To: "www/e"}, "")
	out, _ = run(t, r, Op{Op: "list", Path: "www"}, "")
	var list []Entry
	json.Unmarshal([]byte(out), &list)
	if len(list) != 2 || list[0].Name != "e" || list[0].Type != "dir" {
		t.Fatalf("list: %s", out)
	}
	if _, err := run(t, r, Op{Op: "chmod", Paths: []string{"www/e"}, Mode: "0640", Recursive: true}, ""); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(filepath.Join(base, "www/e")); st.Mode().Perm() != 0o750 {
		t.Errorf("dir mode %o", st.Mode().Perm())
	}
	if _, err := run(t, r, Op{Op: "compress", Paths: []string{"www/e", "www/a.txt"}, To: "www/pack"}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, r, Op{Op: "extract", Path: "www/pack.zip", To: "www/out"}, ""); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(base, "www/out/e/b.txt")); err != nil || string(b) != "hello2" {
		t.Fatalf("extract: %v %q", err, b)
	}
	run(t, r, Op{Op: "delete", Paths: []string{"www/out", "www/pack.zip"}}, "")
	if _, err := os.Stat(filepath.Join(base, "www/out")); err == nil {
		t.Error("delete")
	}
}

func TestZipSlip(t *testing.T) {
	r, base := setup(t)
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for _, n := range []string{"../../evil", "/abs", "ok/f"} {
		w, _ := zw.Create(n)
		w.Write([]byte("x"))
	}
	zw.Close()
	os.WriteFile(filepath.Join(base, "www/z.zip"), b.Bytes(), 0o644)
	if _, err := run(t, r, Op{Op: "extract", Path: "www/z.zip", To: "www/x"}, ""); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"www/x/evil", "www/x/abs", "www/x/ok/f"} {
		if _, err := os.Stat(filepath.Join(base, p)); err != nil {
			t.Errorf("%s missing (names must be kept inside)", p)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(base), "evil")); err == nil {
		t.Error("zip slip")
	}
}

func TestUploadShort(t *testing.T) {
	dir := t.TempDir()
	r, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Mkdir(dir+"/www", 0o755)
	if err := os.WriteFile(dir+"/www/a.txt", []byte("good"), 0o644); err != nil {
		t.Fatal(err)
	}
	n := int64(10)
	if _, err := run(t, r, Op{Op: "upload", Path: "www/a.txt", Overwrite: true, Size: &n}, "part"); err == nil {
		t.Fatal("a short upload must fail")
	}
	if b, _ := os.ReadFile(dir + "/www/a.txt"); string(b) != "good" {
		t.Fatalf("the old file was replaced: %q", b)
	}
	n = 4
	if _, err := run(t, r, Op{Op: "upload", Path: "www/a.txt", Overwrite: true, Size: &n}, "new!"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dir + "/www/a.txt"); string(b) != "new!" {
		t.Fatalf("got %q", b)
	}
}

func TestUsage(t *testing.T) {
	r, base := setup(t)
	for _, dir := range []string{"www/sub", TrashDir} {
		if err := r.Mkdir(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range map[string]string{"www/sub/file": "abcd", "www/.hidden": "ab", "x": "abc", ".trash/old": "hidden"} {
		if err := os.WriteFile(filepath.Join(base, name), []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("www", filepath.Join(base, "alias")); err != nil {
		t.Fatal(err)
	}
	out, err := run(t, r, Op{Op: "usage"}, "")
	var report usageReport
	if err != nil || json.Unmarshal([]byte(out), &report) != nil || report.Count != 3 || report.Files != 3 || report.Size != 9 || report.Skipped != 0 || report.Entries[0].Name != "www" || report.Entries[0].Size != 6 || report.Entries[2].Type != "link" {
		t.Fatal(out, err)
	}
	for _, p := range []string{"alias/sub", "alias", ".trash", "x"} {
		if _, err := run(t, r, Op{Op: "usage", Path: p}, ""); err == nil {
			t.Errorf("unexpected scan of %q", p)
		}
	}
}

func TestServerUsage(t *testing.T) {
	r, base := setup(t)
	for _, d := range []string{"proc", "dev", "sys", "run", "var", "var/log"} {
		if err := r.Mkdir(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"var/log/a", "proc/ignore", "dev/ignore"} {
		if err := os.WriteFile(filepath.Join(base, name), []byte("abc"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("var", base+"/alias"); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := ServerUsage(t.Context(), r, ".", json.NewEncoder(&b)); err != nil {
		t.Fatal(err)
	}
	var report usageReport
	if err := json.Unmarshal(b.Bytes(), &report); err != nil || report.Size != 3 || report.Count != 3 || report.Skipped != 0 {
		t.Fatal(err, b.String())
	}
	for _, p := range []string{"alias/log", "proc", "sys/a", "../etc"} {
		if err := ServerUsage(t.Context(), r, p, json.NewEncoder(&b)); err == nil {
			t.Fatal(p)
		}
	}
}

func TestUsageOpenDirectory(t *testing.T) {
	root, base := setup(t)
	parent, err := root.Open(".")
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	www, err := openUsageDir(parent, "www")
	if err != nil {
		t.Fatal(err)
	}
	defer www.Close()
	if err := root.Rename("www", "original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("original", base+"/www"); err != nil {
		t.Fatal(err)
	}
	if f, err := openUsageDir(parent, "www"); err == nil {
		f.Close()
		t.Fatal("followed replacement link")
	}
	if err := root.Mkdir("original/child", 0750); err != nil {
		t.Fatal(err)
	}
	sub, err := openUsageDir(www, "child")
	if err != nil {
		t.Fatal(err)
	}
	sub.Close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := ServerUsage(ctx, root, ".", json.NewEncoder(&bytes.Buffer{})); err != context.Canceled {
		t.Fatal(err)
	}
}
