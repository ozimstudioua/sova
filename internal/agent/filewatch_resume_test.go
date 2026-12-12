package agent

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Walking in parts, each resuming after the last, covers every file once.
func TestResumeCoversAll(t *testing.T) {
	root := t.TempDir()
	files := []string{"a.php", "b/c.php", "b/d/e.php", "b-x.php", "b/z.php", "www/site.com/index.php", "www/site.com/wp/x.php", "www/z.php"}
	for _, f := range files {
		p := filepath.Join(root, f)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, nil, 0o644)
	}
	var got []string
	after := ""
	for range 20 {
		var part []string
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if path == root {
				return nil
			}
			rel := strings.TrimPrefix(path, root+"/")
			if d.IsDir() {
				if beforeResume(rel, after, true) {
					return filepath.SkipDir
				}
				return nil
			}
			if beforeResume(rel, after, false) {
				return nil
			}
			part = append(part, rel)
			if len(part) == 3 {
				return filepath.SkipAll
			}
			return nil
		})
		got = append(got, part...)
		if len(part) < 3 {
			break
		}
		after = part[len(part)-1]
	}
	if len(got) != len(files) {
		t.Fatalf("got %v", got)
	}
	seen := map[string]bool{}
	for _, f := range got {
		if seen[f] {
			t.Fatalf("twice: %s in %v", f, got)
		}
		seen[f] = true
	}
}
