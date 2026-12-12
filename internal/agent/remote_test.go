package agent

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeS3 keeps objects and multipart uploads in memory.
type fakeS3 struct {
	mu       sync.Mutex
	objects  map[string][]byte
	uploads  map[string]map[int][]byte
	aborted  int
	failPart int // fail this part number once
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ") {
		w.WriteHeader(403)
		return
	}
	key := r.URL.Path
	q := r.URL.Query()
	body, _ := io.ReadAll(r.Body)
	switch {
	case r.Method == "POST" && q.Has("uploads"):
		id := fmt.Sprintf("up%d", len(f.uploads)+1)
		f.uploads[id] = map[int][]byte{}
		fmt.Fprintf(w, "<InitiateMultipartUploadResult><UploadId>%s</UploadId></InitiateMultipartUploadResult>", id)
	case r.Method == "PUT" && q.Get("uploadId") != "":
		n, _ := strconv.Atoi(q.Get("partNumber"))
		if int64(len(body)) != r.ContentLength {
			w.WriteHeader(400)
			return
		}
		if n == f.failPart {
			f.failPart = 0
			w.WriteHeader(500)
			return
		}
		f.uploads[q.Get("uploadId")][n] = body
		w.Header().Set("ETag", fmt.Sprintf(`"etag%d"`, n))
	case r.Method == "POST" && q.Get("uploadId") != "":
		var c struct {
			Parts []struct {
				Number int    `xml:"PartNumber"`
				ETag   string `xml:"ETag"`
			} `xml:"Part"`
		}
		if xml.Unmarshal(body, &c) != nil {
			w.WriteHeader(400)
			return
		}
		up := f.uploads[q.Get("uploadId")]
		var all []byte
		for i, p := range c.Parts {
			if p.Number != i+1 || p.ETag != fmt.Sprintf(`"etag%d"`, p.Number) {
				fmt.Fprint(w, "<Error><Code>InvalidPart</Code><Message>bad</Message></Error>")
				return
			}
			all = append(all, up[p.Number]...)
		}
		f.objects[key] = all
		delete(f.uploads, q.Get("uploadId"))
		fmt.Fprint(w, "<CompleteMultipartUploadResult/>")
	case r.Method == "DELETE" && q.Get("uploadId") != "":
		delete(f.uploads, q.Get("uploadId"))
		f.aborted++
		w.WriteHeader(204)
	case r.Method == "PUT":
		f.objects[key] = body
	case r.Method == "GET":
		b, ok := f.objects[key]
		if !ok {
			w.WriteHeader(404)
			return
		}
		w.Write(b)
	default:
		w.WriteHeader(405)
	}
}

func TestS3Multipart(t *testing.T) {
	oldMin, oldPart := s3MultipartMin, s3PartMin
	oldDelay := s3RetryDelay
	s3MultipartMin, s3PartMin, s3RetryDelay = 1000, 300, time.Millisecond
	defer func() { s3MultipartMin, s3PartMin, s3RetryDelay = oldMin, oldPart, oldDelay }()

	fs := &fakeS3{objects: map[string][]byte{}, uploads: map[string]map[int][]byte{}, failPart: 2}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	rm, err := openS3(BackupTarget{Type: "s3", Endpoint: srv.URL, Bucket: "bkt", AccessKey: "a", SecretKey: "b", PathStyle: true, Prefix: "p"})
	if err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 2500)
	rand.Read(data)
	if err := rm.Put(context.Background(), "run/site-x.tar.gz", bytes.NewReader(data), int64(len(data))); err != nil {
		t.Fatal(err)
	}
	if got := fs.objects["/bkt/p/run/site-x.tar.gz"]; !bytes.Equal(got, data) {
		t.Fatalf("object differs: %d bytes", len(got))
	}
	var buf bytes.Buffer
	if err := rm.Get(context.Background(), "run/site-x.tar.gz", &buf); err != nil || !bytes.Equal(buf.Bytes(), data) {
		t.Fatalf("get: %v", err)
	}
	// Small files still go in one PUT.
	if err := rm.Put(context.Background(), "run/small", strings.NewReader("hi"), 2); err != nil || string(fs.objects["/bkt/p/run/small"]) != "hi" {
		t.Fatalf("small: %v", err)
	}
	if len(fs.uploads) != 0 || fs.aborted != 0 {
		t.Fatalf("uploads left: %v, aborted %d", fs.uploads, fs.aborted)
	}
}

func TestS3MultipartAborts(t *testing.T) {
	oldMin, oldPart := s3MultipartMin, s3PartMin
	oldDelay := s3RetryDelay
	s3MultipartMin, s3PartMin, s3RetryDelay = 1000, 300, time.Millisecond
	defer func() { s3MultipartMin, s3PartMin, s3RetryDelay = oldMin, oldPart, oldDelay }()
	fs := &fakeS3{objects: map[string][]byte{}, uploads: map[string]map[int][]byte{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PUT" && r.URL.Query().Get("partNumber") == "3" {
			io.Copy(io.Discard, r.Body)
			w.WriteHeader(500)
			return
		}
		fs.ServeHTTP(w, r)
	}))
	defer srv.Close()
	rm, _ := openS3(BackupTarget{Type: "s3", Endpoint: srv.URL, Bucket: "bkt", AccessKey: "a", SecretKey: "b", PathStyle: true})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	data := make([]byte, 2000)
	err := rm.Put(ctx, "x", bytes.NewReader(data), int64(len(data)))
	if err == nil || fs.aborted != 1 || len(fs.uploads) != 0 {
		t.Fatalf("err %v aborted %d uploads %d", err, fs.aborted, len(fs.uploads))
	}
}

func TestS3PartSize(t *testing.T) {
	for _, size := range []int64{1, 5 << 30, 100 << 30, 5 << 40} {
		ps := s3PartSize(size)
		if (size+ps-1)/ps > s3MaxParts {
			t.Errorf("%d: part %d gives too many parts", size, ps)
		}
	}
}
