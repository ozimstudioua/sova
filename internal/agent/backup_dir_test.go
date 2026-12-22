package agent

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestCleanBackupDir(t *testing.T) {
	for in, want := range map[string]string{"/etc/": "/etc", " /var//www ": "/var/www", "/srv/a b": "/srv/a b", "/": "", "etc": "", "/a/../etc": "", "/proc/1": "", "/dev": "",
		BackupRoot: "", BackupRoot + "/x": "", "/var/backups/sova2": "/var/backups/sova2", "/x\ny": "", "/a:b": "", "": ""} {
		got, err := CleanBackupDir(in)
		if got != want || (err == nil) != (want != "") {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	if InDir("/etcetera", "/etc") || !InDir("/etc/x", "/etc") || !InDir("/etc", "/etc") {
		t.Error("InDir")
	}
	if f := DirFile("/var/www/Wow"); !ValidBackupFile(f) || !strings.HasPrefix(f, "dir-var-www-wow-") || incIsPulled(f) || incIsDump(f) {
		t.Error(f)
	}
}

func TestSafeHome(t *testing.T) {
	d := t.TempDir() // ours, not root's, or in /tmp anyone may write to
	if err := os.MkdirAll(d+"/a/b", 0o755); err != nil {
		t.Fatal(err)
	}
	if h := safeHome(d + "/a/b"); h == d+"/a/b" || !strings.HasPrefix(d, h) {
		t.Error(h)
	}
	// /etc is root's everywhere; /usr/share is open to all on GitHub's machines.
	if h := safeHome("/etc/no-such"); h != "/etc/no-such" {
		t.Error(h)
	}
}

func TestUntarInto(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("needs root")
	}
	testUntar(t)
}

func testUntar(t *testing.T) {
	d := t.TempDir()
	pack := func(w io.Writer) error {
		tw := tar.NewWriter(w)
		_ = tw.WriteHeader(&tar.Header{Name: "etc/x", Mode: 0o640, Size: 2, Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte("ok"))
		return tw.Close()
	}
	if err := untarInto(context.Background(), d, pack); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(d + "/etc/x"); string(b) != "ok" {
		t.Fatal(string(b))
	}
	if err := untarInto(context.Background(), d, func(w io.Writer) error { return errors.New("cut") }); err == nil || err.Error() != "cut" {
		t.Fatal(err)
	}
}

func TestCloudSpace(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch {
		case strings.HasSuffix(r.URL.Path, "token"):
			_, _ = w.Write([]byte(`{"access_token":"t","expires_in":3600}`))
		case strings.HasSuffix(r.URL.Path, "get_space_usage") && string(body) == "null":
			_, _ = w.Write([]byte(`{"used":30,"allocation":{".tag":"individual","allocated":100}}`))
		case strings.HasSuffix(r.URL.Path, "/about"):
			_, _ = w.Write([]byte(`{"storageQuota":{"limit":"200","usage":"50"}}`))
		default:
			w.WriteHeader(400)
		}
	}))
	defer srv.Close()
	a, b, c := dropboxAPI, googleAPI, googleToken
	dropboxAPI, googleAPI, googleToken = srv.URL, srv.URL, srv.URL+"/token"
	defer func() { dropboxAPI, googleAPI, googleToken = a, b, c }()
	for kind, want := range map[string][2]int64{"dropbox": {100, 70}, "gdrive": {200, 150}} {
		q, _ := json.Marshal(BackupSpaceParams{Target: BackupTarget{Type: kind, ClientID: "i", RefreshToken: "r", Path: "srv"}})
		got, err := handleBackupSpace(context.Background(), q)
		if err != nil {
			t.Fatal(kind, err)
		}
		if s := got.(BackupSpace); s.Total != want[0] || s.Free != want[1] {
			t.Error(kind, s)
		}
	}
}

func TestDirSizes(t *testing.T) {
	d := t.TempDir()
	_ = os.MkdirAll(d+"/a/cache", 0o755)
	for f, n := range map[string]int{"/a/x": 50000, "/a/cache/y": 70000, "/a/z.log": 90000} {
		_ = os.WriteFile(d+f, make([]byte, n), 0o644)
	}
	size := func(ex ...string) int64 {
		q, _ := json.Marshal(DirSizesParams{Paths: []string{d + "/a"}, Excludes: ex})
		got, err := handleDirSizes(context.Background(), q)
		if err != nil {
			t.Fatal(err)
		}
		return got.(map[string]int64)[d+"/a"] / 10000
	}
	if a, b := size(), size("*.log", d+"/a/cache/"); a < 21 || b < 5 || b > 6 {
		t.Error(a, b)
	}
}
