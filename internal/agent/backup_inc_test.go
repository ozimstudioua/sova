package agent

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func sum(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func bridgeFor(t *testing.T, root string, mode int) (*bridge, func(method, path, rng string, body []byte) (int, string)) {
	t.Helper()
	b := &bridge{ctx: context.Background(), repo: "inc-0123456789abcdef", mode: mode, open: func() (blobs, error) { return localBlobs{root}, nil }}
	return b, func(method, path, rng string, body []byte) (int, string) {
		r := httptest.NewRequest(method, path, bytes.NewReader(body))
		if rng != "" {
			r.Header.Set("Range", rng)
		}
		w := httptest.NewRecorder()
		b.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
}

func TestBridge(t *testing.T) {
	root := t.TempDir()
	_, do := bridgeFor(t, root, bridgeAppend)
	data := []byte("0123456789")
	name := sum(data)
	if c, _ := do("HEAD", "/config", "", nil); c != 404 {
		t.Fatal("no config yet", c)
	}
	if c, b := do("GET", "/data/", "", nil); c != 200 || strings.TrimSpace(b) != "[]" {
		t.Fatal("empty list", c, b)
	}
	if c, _ := do("POST", "/config", "", []byte("cfg")); c != 200 {
		t.Fatal("config", c)
	}
	if c, _ := do("POST", "/data/"+name, "", data); c != 200 {
		t.Fatal("put", c)
	}
	// What came damaged is not kept.
	if c, _ := do("POST", "/data/"+name, "", []byte("012345678X")); c != 400 {
		t.Fatal("damaged file taken", c)
	}
	if _, err := os.Stat(root + "/inc-0123456789abcdef/data/" + name[:2] + "/" + name); err != nil {
		t.Fatal("restic's own layout", err)
	}
	if c, b := do("GET", "/data/"+name, "bytes=2-5", nil); c != 206 || b != "2345" {
		t.Fatal("range", c, b)
	}
	if c, b := do("GET", "/data/"+name, "bytes=7-", nil); c != 206 || b != "789" {
		t.Fatal("open range", c, b)
	}
	if c, b := do("GET", "/data/"+name, "", nil); c != 200 || b != "0123456789" {
		t.Fatal("whole", c, b)
	}
	var l []blob
	if _, b := do("GET", "/data/", "", nil); json.Unmarshal([]byte(b), &l) != nil || len(l) != 1 || l[0] != (blob{name, 10}) {
		t.Fatal("list", b)
	}
	// A copy adds; it takes away only its own locks.
	if c, _ := do("DELETE", "/data/"+name, "", nil); c != 403 {
		t.Fatal("copying may not remove data", c)
	}
	lock := []byte("lock")
	do("POST", "/locks/"+sum(lock), "", lock)
	if c, _ := do("DELETE", "/locks/"+sum(lock), "", nil); c != 200 {
		t.Fatal("lock", c)
	}
	for _, p := range []string{"/data/../config", "/data/" + name + "/x", "/other/" + name, "/data/..%2f..%2fetc", "/keys/abc"} {
		if c, _ := do("GET", p, "", nil); c != 404 {
			t.Error("outside the repository:", p, c)
		}
	}
	_, read := bridgeFor(t, root, bridgeRead)
	if c, _ := read("POST", "/data/"+name, "", data); c != 403 {
		t.Fatal("reading may not write", c)
	}
	_, full := bridgeFor(t, root, bridgeFull)
	if c, _ := full("DELETE", "/data/"+name, "", nil); c != 200 {
		t.Fatal("delete", c)
	}
}

type brokenBlobs struct {
	localBlobs
	bad bool
}

func (b brokenBlobs) Stat(ctx context.Context, key string) (int64, error) {
	if b.bad {
		return 0, errors.New("connection lost")
	}
	return b.localBlobs.Stat(ctx, key)
}

// A lost connection is opened anew.
func TestBridgeReconnects(t *testing.T) {
	root, opened := t.TempDir(), 0
	b := &bridge{ctx: context.Background(), repo: "inc-0123456789abcdef", open: func() (blobs, error) {
		opened++
		return brokenBlobs{localBlobs{root}, opened == 1}, nil
	}}
	w := httptest.NewRecorder()
	b.ServeHTTP(w, httptest.NewRequest(http.MethodHead, "/config", nil))
	if w.Code != 404 || opened != 2 {
		t.Fatal(w.Code, opened)
	}
}

func TestDumpScan(t *testing.T) {
	dump := "-- x\nCREATE TABLE `a` (\n) ;\nINSERT INTO `a` VALUES ('CREATE TABLE `no`');\nCREATE TABLE `b` (\n);\n" +
		"--\n-- Dumping events for database 'x'\n--\nCREATE EVENT e ON SCHEDULE EVERY 1 DAY DO DELETE FROM a;\n--\n-- Dumping routines for database 'x'\n--\nCREATE FUNCTION f();\n-- Dump completed\n"
	var out strings.Builder
	var d dumpScan
	if err := d.copy(&out, strings.NewReader(dump)); err != nil || d.whole() != nil || d.tables != 2 {
		t.Fatal(err, d)
	}
	if strings.Contains(out.String(), "CREATE EVENT") || !strings.Contains(out.String(), "CREATE FUNCTION") {
		t.Fatal(out.String())
	}
	d = dumpScan{}
	_ = d.copy(io.Discard, strings.NewReader(dump[:len(dump)-20]))
	if d.whole() == nil {
		t.Fatal("a cut dump passed")
	}
	// A line longer than the buffer passes as it is.
	long := "INSERT INTO `a` VALUES ('" + strings.Repeat("z", 3<<20) + "');\n"
	out.Reset()
	if err := (&dumpScan{}).copy(&out, strings.NewReader(long)); err != nil || out.String() != long {
		t.Fatal("long line", err)
	}
}

func TestRealErrors(t *testing.T) {
	gone := `{"message_type":"error","error":{"message":"lstat a: no such file or directory"},"during":"archival","item":"/a"}`
	bad := `{"message_type":"error","error":{"message":"read b: input/output error"},"during":"archival","item":"/b"}`
	if _, n := realErrors(gone); n != 0 {
		t.Fatal("a file gone meanwhile is not an error")
	}
	if first, n := realErrors(gone + "\n" + bad); n != 1 || !strings.Contains(first, "/b") {
		t.Fatal(first, n)
	}
}

func TestLastLine(t *testing.T) {
	var l lastLine
	for _, p := range []string{"one\ntw", "o\nthr", "ee\n"} {
		_, _ = l.Write([]byte(p))
	}
	if string(l.last) != "three" {
		t.Fatalf("%q", l.last)
	}
}

// Letters read or moved since the copy do not come back as doubles.
func TestMissingLetters(t *testing.T) {
	root := t.TempDir()
	put := func(p string) {
		_ = os.MkdirAll(root+"/"+p[:strings.LastIndex(p, "/")], 0o755)
		_ = os.WriteFile(root+"/"+p, nil, 0o600)
	}
	put("d.test/ann/cur/1.a:2,S")       // was unread
	put("d.test/ann/.Trash/cur/2.a:2,") // was in the inbox
	put("d.test/bob/cur/3.a:2,")        // ann's 3.a is another letter
	have, err := lettersNow(root, "d.test")
	if err != nil {
		t.Fatal(err)
	}
	var in, out bytes.Buffer
	tw := tar.NewWriter(&in)
	for _, n := range []string{"d.test/ann/new/1.a", "d.test/ann/cur/2.a:2,", "d.test/ann/cur/3.a:2,", "d.test/ann/subscriptions"} {
		_ = tw.WriteHeader(&tar.Header{Name: n, Size: 2, Mode: 0o600, Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte("ok"))
	}
	_ = tw.Close()
	if err := missingLetters(&out, &in, have); err != nil {
		t.Fatal(err)
	}
	var got []string
	for tr := tar.NewReader(&out); ; {
		h, err := tr.Next()
		if err != nil {
			break
		}
		got = append(got, h.Name)
	}
	if strings.Join(got, " ") != "d.test/ann/cur/3.a:2, d.test/ann/subscriptions" {
		t.Fatal(got)
	}
}

// A storage with a folder set: listing asks the bucket, with the folder in
// the prefix. Asked of the folder, S3 answers that there is no such key, and
// old copies were never removed.
func TestS3ListInFolder(t *testing.T) {
	var asked, removed []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodDelete:
			removed = append(removed, r.URL.Path)
		case r.URL.Query().Get("list-type") == "2" && strings.Trim(r.URL.Path, "/") == "bkt":
			asked = append(asked, r.URL.Query().Get("prefix"))
			_, _ = io.WriteString(w, `<ListBucketResult><Contents><Key>my/srv/run/a.gz</Key><Size>7</Size></Contents></ListBucketResult>`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	rm, err := openS3(BackupTarget{Type: "s3", Endpoint: srv.URL, Bucket: "bkt", AccessKey: "a", SecretKey: "b", PathStyle: true, Prefix: "my/srv"})
	if err != nil {
		t.Fatal(err)
	}
	if err := rm.DeleteRun(context.Background(), "run"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(asked, " ") != "my/srv/run/" || strings.Join(removed, " ") != "/bkt/my/srv/run/a.gz" {
		t.Fatal(asked, removed)
	}
	if l, err := rm.Files(context.Background(), "run"); err != nil || len(l) != 1 || l[0] != (blob{"a.gz", 7}) {
		t.Fatal(l, err)
	}
}
