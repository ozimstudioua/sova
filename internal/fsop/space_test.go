package fsop

import (
	"errors"
	"os"
	"testing"
)

func TestOutputBudgets(t *testing.T) {
	root, _ := setup(t)
	for _, name := range []string{"a", "b"} {
		if err := root.WriteFile("www/"+name, []byte("abc"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	for _, op := range []Op{
		{Op: "copy", Path: "www", To: "dup", MaxBytes: 5},
		{Op: "compress", Paths: []string{"www"}, To: "out.zip", MaxBytes: 5},
		{Op: "upload", Path: "www/b", Overwrite: true, MaxBytes: 5},
	} {
		if _, err := run(t, root, op, "abcdef"); !errors.Is(err, ErrPlan) {
			t.Fatalf("%s: %v", op.Op, err)
		}
	}
	if _, err := root.Stat("out.zip"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("partial zip remains")
	}
	if _, err := run(t, root, Op{Op: "compress", Paths: []string{"www"}, To: "out.zip"}, ""); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("www/b", []byte("original"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, root, Op{Op: "extract", Path: "out.zip", MaxBytes: 5}, ""); !errors.Is(err, ErrPlan) {
		t.Fatal(err)
	}
	if b, err := root.ReadFile("www/b"); err != nil || string(b) != "original" {
		t.Fatalf("lost previous file %q: %v", b, err)
	}
	if _, err := run(t, root, Op{Op: "extract", Path: "out.zip", MaxBytes: 6}, ""); err != nil {
		t.Fatal(err)
	}
}

func TestModeWholeInput(t *testing.T) {
	for _, bad := range []string{"77g", "777 ", "07777", "1000", "-1"} {
		if _, err := parseMode(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if m, err := parseMode("0755"); err != nil || m != 0755 {
		t.Fatal(m, err)
	}
}
