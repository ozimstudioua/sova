package agent

import (
	"compress/gzip"
	"io"
	"os"
	"testing"
)

func TestRestoreChecksFullDump(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "dump")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	if _, err := gz.Write([]byte("SELECT 1;")); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	size, err := f.Seek(0, io.SeekCurrent)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	if err = checkDump(f); err != nil {
		t.Fatal(err)
	}
	if err = f.Truncate(size - 1); err != nil {
		t.Fatal(err)
	}
	if checkDump(f) == nil {
		t.Fatal("accepted truncated archive")
	}
}
