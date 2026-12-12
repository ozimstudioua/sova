package agent

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeCloud plays Dropbox and Google Drive, dropping and misplacing things
// the way a network does.
type fakeCloud struct {
	t        *testing.T
	url      string
	tokens   int
	revoked  bool
	expireAt int // the access token of this number is refused once
	reqs     int
	// Dropbox
	files    map[string][]byte
	sessions map[string][]byte
	lose     int // this append arrives but is answered with an error
	appends  int
	// Google
	nodes   map[string]*gNode
	upload  map[string]*gNode
	sizes   map[string]int
	puts    int
	losePut int
	half    int // this PUT keeps only part of its piece
}

type gNode struct {
	ID, Name string
	Parents  []string
	Props    map[string]string
	Data     []byte
	Folder   bool
}

func (f *fakeCloud) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	if strings.HasSuffix(r.URL.Path, "/token") {
		if f.revoked {
			w.WriteHeader(400)
			fmt.Fprint(w, `{"error":"invalid_grant"}`)
			return
		}
		f.tokens++
		fmt.Fprintf(w, `{"access_token":"at%d","expires_in":3600}`, f.tokens)
		return
	}
	f.reqs++
	if r.Header.Get("Authorization") != fmt.Sprintf("Bearer at%d", f.tokens) || f.expireAt == f.reqs {
		w.WriteHeader(401)
		return
	}
	var arg struct {
		Path   string
		Cursor struct {
			ID     string `json:"session_id"`
			Offset int
		}
		Commit struct{ Path string }
	}
	_ = json.Unmarshal([]byte(r.Header.Get("Dropbox-API-Arg")), &arg)
	p := r.URL.Path
	q := r.URL.Query()
	switch {
	case p == "/2/files/upload_session/start":
		f.sessions["s1"] = nil
		fmt.Fprint(w, `{"session_id":"s1"}`)
	case p == "/2/files/upload_session/append_v2":
		f.appends++
		if at := len(f.sessions["s1"]); arg.Cursor.Offset != at {
			w.WriteHeader(409)
			fmt.Fprintf(w, `{"error_summary":"incorrect_offset/","error":{".tag":"incorrect_offset","correct_offset":%d}}`, at)
			return
		}
		f.sessions["s1"] = append(f.sessions["s1"], body...)
		if f.appends == f.lose {
			w.WriteHeader(502)
			return
		}
		fmt.Fprint(w, "null")
	case p == "/2/files/upload_session/finish":
		if arg.Cursor.Offset != len(f.sessions["s1"]) {
			w.WriteHeader(409)
			return
		}
		f.files[arg.Commit.Path] = f.sessions["s1"]
		fmt.Fprintf(w, `{"size":%d}`, len(f.sessions["s1"]))
	case p == "/2/files/download":
		b, ok := f.files[arg.Path]
		if !ok {
			w.WriteHeader(409)
			fmt.Fprint(w, `{"error_summary":"path/not_found/"}`)
			return
		}
		_, _ = w.Write(b)
	case p == "/2/files/delete_v2":
		var in struct{ Path string }
		_ = json.Unmarshal(body, &in)
		n := 0
		for k := range f.files {
			if strings.HasPrefix(k, in.Path+"/") {
				delete(f.files, k)
				n++
			}
		}
		if n == 0 {
			w.WriteHeader(409)
			fmt.Fprint(w, `{"error_summary":"path_lookup/not_found/"}`)
			return
		}
		fmt.Fprint(w, `{}`)

	case p == "/drive/v3/files" && r.Method == "GET":
		type out struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		list := []out{}
		query := q.Get("q")
		props := regexp.MustCompile(`key='([^']+)' and value='([^']+)'`).FindAllStringSubmatch(query, -1)
		in := regexp.MustCompile(`^'([^']+)' in parents and name = '([^']+)'`).FindStringSubmatch(query)
		if len(props) == 0 && in == nil {
			f.t.Errorf("unexpected query %s", query)
		}
		for _, n := range f.nodes {
			ok := true
			for _, m := range props {
				ok = ok && n.Props[m[1]] == m[2]
			}
			if in != nil {
				ok = len(n.Parents) == 1 && n.Parents[0] == in[1] && n.Name == in[2]
			}
			if ok {
				list = append(list, out{n.ID, n.Name})
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"files": list})
	case (p == "/drive/v3/files" || p == "/upload/drive/v3/files") && r.Method == "POST":
		var in struct {
			Name          string
			Parents       []string
			AppProperties map[string]string
		}
		if err := json.Unmarshal(body, &in); err != nil {
			f.t.Error(err)
		}
		n := &gNode{ID: "id" + strconv.Itoa(len(f.nodes)+len(f.upload)+1), Name: in.Name, Parents: in.Parents, Props: in.AppProperties}
		if strings.HasPrefix(p, "/upload") {
			f.upload[n.ID] = n
			f.sizes[n.ID], _ = strconv.Atoi(r.Header.Get("X-Upload-Content-Length"))
			w.Header().Set("Location", f.url+"/session/"+n.ID)
			return
		}
		n.Folder = true
		f.nodes[n.ID] = n
		fmt.Fprintf(w, `{"id":%q}`, n.ID)
	case strings.HasPrefix(p, "/session/"):
		id := strings.TrimPrefix(p, "/session/")
		n := f.upload[id]
		rng := r.Header.Get("Content-Range")
		if !strings.HasPrefix(rng, "bytes */") {
			f.puts++
			var a, b, size int
			if _, err := fmt.Sscanf(rng, "bytes %d-%d/%d", &a, &b, &size); err != nil || b-a+1 != len(body) || size != f.sizes[id] {
				f.t.Errorf("bad range %s for %d bytes", rng, len(body))
			}
			if a != len(n.Data) {
				f.t.Errorf("a piece at %d, %d expected", a, len(n.Data))
			}
			if f.puts == f.half {
				body = body[:len(body)/2]
			}
			n.Data = append(n.Data, body...)
			if f.puts == f.losePut {
				w.WriteHeader(503)
				return
			}
		}
		if len(n.Data) < f.sizes[id] {
			if len(n.Data) > 0 {
				w.Header().Set("Range", fmt.Sprintf("bytes=0-%d", len(n.Data)-1))
			}
			w.WriteHeader(308)
			return
		}
		f.nodes[id] = n
		fmt.Fprintf(w, `{"id":%q,"size":"%d"}`, id, len(n.Data))
	case strings.HasPrefix(p, "/drive/v3/files/"):
		id := strings.TrimPrefix(p, "/drive/v3/files/")
		n := f.nodes[id]
		if n == nil {
			w.WriteHeader(404)
			return
		}
		if r.Method == "DELETE" {
			delete(f.nodes, id)
			for k, x := range f.nodes {
				if len(x.Parents) == 1 && x.Parents[0] == id {
					delete(f.nodes, k)
				}
			}
			w.WriteHeader(204)
			return
		}
		_, _ = w.Write(n.Data)
	default:
		f.t.Errorf("unexpected %s %s", r.Method, r.URL)
		w.WriteHeader(404)
	}
}

func newFakeCloud(t *testing.T) *fakeCloud {
	f := &fakeCloud{t: t, files: map[string][]byte{}, sessions: map[string][]byte{}, nodes: map[string]*gNode{}, upload: map[string]*gNode{}, sizes: map[string]int{}}
	srv := httptest.NewServer(f)
	f.url = srv.URL
	a, b, c, d, ch, del := dropboxAPI, dropboxContent, googleToken, googleAPI, cloudChunk, cloudRetryDelay
	dropboxAPI, dropboxContent, googleToken, googleAPI = srv.URL, srv.URL, srv.URL+"/token", srv.URL
	cloudChunk, cloudRetryDelay = 1000, time.Millisecond
	t.Cleanup(func() {
		srv.Close()
		dropboxAPI, dropboxContent, googleToken, googleAPI, cloudChunk, cloudRetryDelay = a, b, c, d, ch, del
	})
	return f
}

func TestCloudRemotes(t *testing.T) {
	data := make([]byte, 5500)
	_, _ = rand.Read(data)
	run := "20261212-030000-daily"
	for _, kind := range []string{"dropbox", "gdrive"} {
		for _, trouble := range []string{"none", "lost answer", "half a piece", "expired token"} {
			t.Run(kind+" "+trouble, func(t *testing.T) {
				f := newFakeCloud(t)
				switch trouble {
				case "lost answer":
					f.lose, f.losePut = 3, 3
				case "half a piece":
					f.half = 2
				case "expired token":
					f.expireAt = 5
				}
				ctx := context.Background()
				target := BackupTarget{Type: kind, ClientID: "c", RefreshToken: "r", Path: "srv1"}
				open := func() remote {
					rm, err := openRemote(ctx, target)
					if err != nil {
						t.Fatal(err)
					}
					return rm
				}
				rm := open()
				for _, name := range []string{"site-a.com.tar.gz", "mysql-a.sql.gz"} {
					if err := rm.Put(ctx, run+"/"+name, bytes.NewReader(data), int64(len(data))); err != nil {
						t.Fatal(err)
					}
				}
				rm.Close()
				rm = open() // another day, nothing remembered
				var got bytes.Buffer
				if err := rm.Get(ctx, run+"/mysql-a.sql.gz", &got); err != nil || !bytes.Equal(got.Bytes(), data) {
					t.Fatalf("read back %d bytes: %v", got.Len(), err)
				}
				if err := rm.DeleteRun(ctx, "20261212-030000-other"); err != nil {
					t.Fatalf("deleting a run that is not there: %v", err)
				}
				if err := rm.DeleteRun(ctx, run); err != nil {
					t.Fatal(err)
				}
				if err := rm.Get(ctx, run+"/mysql-a.sql.gz", io.Discard); err == nil {
					t.Fatal("still there after the delete")
				}
				if len(f.files) != 0 || len(f.nodes) > 1 {
					t.Fatalf("left behind: %d files, %d nodes", len(f.files), len(f.nodes))
				}
			})
		}
	}
}

func TestCloudRevoked(t *testing.T) {
	f := newFakeCloud(t)
	f.revoked = true
	for _, kind := range []string{"dropbox", "gdrive"} {
		rm, err := openRemote(context.Background(), BackupTarget{Type: kind, ClientID: "c", RefreshToken: "r", Path: "srv1"})
		if err != nil {
			t.Fatal(err)
		}
		if err := rm.Put(context.Background(), "a/b", strings.NewReader("x"), 1); !errors.Is(err, errCloudRevoked) {
			t.Fatalf("%s: %v", kind, err)
		}
	}
}

func TestPublicAddr(t *testing.T) {
	for a, want := range map[string]bool{
		"8.8.8.8": true, "2606:4700::1111": true,
		"127.0.0.1": false, "10.1.2.3": false, "192.168.0.1": false, "172.20.1.1": false, "169.254.169.254": false, "100.64.1.1": false, "0.0.0.0": false,
		"::1": false, "::ffff:127.0.0.1": false, "::ffff:10.0.0.1": false, "fe80::1": false, "fd00::1": false, "64:ff9b::a00:1": false, "2002:a00:1::": false, "224.0.0.1": false, "::127.0.0.1": false,
	} {
		if got := publicAddr(netip.MustParseAddr(a)); got != want {
			t.Errorf("%s: %v", a, got)
		}
	}
	// And in use: a client's S3 storage on this very machine.
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()
	rm, err := openS3(BackupTarget{Type: "s3", Endpoint: srv.URL, Bucket: "bucket", AccessKey: "a", SecretKey: "b", PathStyle: true, PublicOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := rm.Put(context.Background(), "a/b", strings.NewReader("x"), 1); !errors.Is(err, errNotPublic) {
		t.Fatalf("a local address was dialled: %v", err)
	}
	if _, err := openSFTP(context.Background(), BackupTarget{Host: "localhost", User: "u", Password: "p", PublicOnly: true}); !errors.Is(err, errNotPublic) {
		t.Fatalf("a local address was dialled: %v", err)
	}
}

func TestCappedWriter(t *testing.T) {
	var b bytes.Buffer
	w := &cappedWriter{&b, 10}
	if _, err := w.Write(make([]byte, 10)); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("x")); err == nil {
		t.Fatal("more than the archive's size was taken")
	}
}
