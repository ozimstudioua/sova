package update

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUnpackLimitBeforeCreatingFile(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, "archive.gz")
	f, err := os.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "payload", Size: 1<<30 + 1, Mode: 0600}); err != nil {
		t.Fatal(err)
	}
	// Only the header is needed. A huge body should never be requested.
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := untar(name, dir); err == nil || !strings.Contains(err.Error(), "extraction limits") {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "payload")); !os.IsNotExist(err) {
		t.Fatal("created oversized file")
	}
}
