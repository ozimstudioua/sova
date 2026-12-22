package fsop

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGrep(t *testing.T) {
	dir := t.TempDir()
	write := func(p, s string) {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o755)
		if err := os.WriteFile(filepath.Join(dir, p), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("www/site/index.php", "<?php\n<TITLE>Home</title>\n")
	write("www/site/vendor/lib.php", "<title>skip</title>")
	write("www/site/logo.png", "<title>binary</title>")
	write("www/site/news/item.tpl", "x\ny\n<title>{$title}</title>")
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Run(root, Op{Op: "grep", Path: "www/site", Text: "<title>"}, nil, &out); err != nil {
		t.Fatal(err)
	}
	var r struct{ Hits []Hit }
	if json.Unmarshal(out.Bytes(), &r) != nil || len(r.Hits) != 2 || r.Hits[0] != (Hit{"www/site/index.php", 2, "<TITLE>Home</title>"}) || r.Hits[1].Line != 3 {
		t.Fatal(out.String())
	}
	if Run(root, Op{Op: "grep", Path: "www/site", Text: " "}, nil, &out) == nil {
		t.Fatal("empty search")
	}
}

// Ⱥ takes two bytes and its lower case three: places in the two differ.
func TestGrepLongLineOfOtherLetters(t *testing.T) {
	dir := t.TempDir()
	line := strings.Repeat("Ⱥ", 400) + "Needle"
	if err := os.WriteFile(filepath.Join(dir, "a.html"), []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var b bytes.Buffer
	if err := grep(root, ".", "needle", json.NewEncoder(&b)); err != nil || !strings.Contains(b.String(), "Needle") {
		t.Fatal(err, b.String())
	}
}
