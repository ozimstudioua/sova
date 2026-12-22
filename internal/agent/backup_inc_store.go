package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Incremental copies lie in a restic repository: a folder of small files on
// this server's disk or in a remote storage. restic itself never sees the
// storage. It talks to a bridge on a socket (restic's REST protocol), and the
// agent passes the files on with the connections ordinary copies use: the
// pinned SSH key, the signed S3 requests. The folder is laid out as restic
// does it, so it can be opened with restic alone too.

type blob struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

var errNoBlob = errors.New("no such file in the storage")

// blobs is a storage that keeps a repository. Keys are "repo/type/name".
type blobs interface {
	Put(ctx context.Context, key string, r io.Reader, size int64) error
	// Read is n bytes from off; n < 0 is up to the end.
	Read(ctx context.Context, key string, off, n int64) ([]byte, error)
	Stat(ctx context.Context, key string) (int64, error)
	// Files are those right in dir, or in its folders for "data".
	Files(ctx context.Context, dir string) ([]blob, error)
	Remove(ctx context.Context, key string) error
	// Drop removes the whole repository.
	Drop(ctx context.Context, repo string) error
	Close() error
}

func openBlobs(ctx context.Context, t BackupTarget) (blobs, error) {
	switch t.Type {
	case "local":
		return localBlobs{BackupRoot}, nil
	case "sftp":
		return openSFTP(ctx, t)
	case "s3":
		return openS3(t)
	}
	return nil, errors.New("incremental copies cannot be kept in this storage")
}

// maxBlob is more than any file restic makes: packs are 16 MB and a bit.
const maxBlob = 256 << 20

func readBlob(r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxBlob+1))
	if err == nil && len(b) > maxBlob {
		err = errors.New("a file in the storage is too big")
	}
	return b, err
}

// ---- this server's disk

type localBlobs struct{ root string }

func noFile(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return errNoBlob
	}
	return err
}

func (l localBlobs) Put(_ context.Context, key string, r io.Reader, _ int64) error {
	p := l.root + "/" + key
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(p), ".part-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // gone after the rename
	_, err = io.Copy(f, r)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), p)
}

func (l localBlobs) Read(_ context.Context, key string, off, n int64) ([]byte, error) {
	f, err := os.Open(l.root + "/" + key)
	if err != nil {
		return nil, noFile(err)
	}
	defer f.Close()
	if n < 0 {
		n = maxBlob + 1
	}
	return readBlob(io.NewSectionReader(f, off, n))
}

func (l localBlobs) Stat(_ context.Context, key string) (int64, error) {
	st, err := os.Stat(l.root + "/" + key)
	if err != nil {
		return 0, noFile(err)
	}
	return st.Size(), nil
}

func (l localBlobs) Files(_ context.Context, dir string) ([]blob, error) {
	var out []blob
	err := filepath.WalkDir(l.root+"/"+dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() || strings.HasPrefix(d.Name(), ".") {
			return err
		}
		st, err := d.Info()
		if err == nil {
			out = append(out, blob{d.Name(), st.Size()})
		}
		return err
	})
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	return out, err
}

func (l localBlobs) Remove(_ context.Context, key string) error {
	return noFile(os.Remove(l.root + "/" + key))
}
func (l localBlobs) Drop(_ context.Context, repo string) error {
	return os.RemoveAll(l.root + "/" + repo)
}
func (l localBlobs) Close() error { return nil }

// ---- SFTP

func (s *sftpRemote) Read(_ context.Context, key string, off, n int64) ([]byte, error) {
	f, err := s.c.Open(path.Join(s.base, key))
	if err != nil {
		return nil, noFile(err)
	}
	defer f.Close()
	if n < 0 {
		st, err := f.Stat()
		if err != nil {
			return nil, err
		}
		n = max(0, st.Size()-off)
	}
	if n > maxBlob {
		return nil, errors.New("a file in the storage is too big")
	}
	b := make([]byte, n)
	got, err := f.ReadAt(b, off)
	if errors.Is(err, io.EOF) {
		err = nil
	}
	return b[:got], err
}

func (s *sftpRemote) Stat(_ context.Context, key string) (int64, error) {
	st, err := s.c.Stat(path.Join(s.base, key))
	if err != nil {
		return 0, noFile(err)
	}
	return st.Size(), nil
}

func (s *sftpRemote) Files(ctx context.Context, dir string) ([]blob, error) {
	list, err := s.c.ReadDir(path.Join(s.base, dir))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []blob
	for _, e := range list {
		switch {
		case e.IsDir():
			sub, err := s.Files(ctx, dir+"/"+e.Name())
			if err != nil {
				return nil, err
			}
			out = append(out, sub...)
		case e.Mode().IsRegular() && !strings.HasSuffix(e.Name(), ".part"):
			out = append(out, blob{e.Name(), e.Size()})
		}
	}
	return out, nil
}

func (s *sftpRemote) Remove(_ context.Context, key string) error {
	return noFile(s.c.Remove(path.Join(s.base, key)))
}

func (s *sftpRemote) Drop(_ context.Context, repo string) error {
	dir := path.Join(s.base, repo)
	if _, err := s.c.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	var clear func(dir string) error
	clear = func(dir string) error {
		list, err := s.c.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, e := range list {
			p := path.Join(dir, e.Name())
			if e.IsDir() {
				err = clear(p)
			} else {
				err = s.c.Remove(p)
			}
			if err != nil {
				return err
			}
		}
		return s.c.RemoveDirectory(dir)
	}
	return clear(dir)
}

// ---- S3

func s3NoBlob(err error) error {
	var e *s3Error
	if errors.As(err, &e) && e.status == http.StatusNotFound && !strings.Contains(e.text, "NoSuchBucket") {
		return errNoBlob
	}
	return err
}

func (s *s3Remote) Read(ctx context.Context, key string, off, n int64) ([]byte, error) {
	if n == 0 {
		return nil, nil
	}
	rng := ""
	switch {
	case n > 0:
		rng = fmt.Sprintf("bytes=%d-%d", off, off+n-1)
	case off > 0:
		rng = fmt.Sprintf("bytes=%d-", off)
	}
	u, _ := s.objectURL(key, nil)
	resp, err := s.doRange(ctx, http.MethodGet, u, nil, 0, rng)
	if err != nil {
		return nil, s3NoBlob(err)
	}
	defer resp.Body.Close()
	if rng != "" && resp.StatusCode != http.StatusPartialContent {
		return nil, errors.New("this S3 storage does not give parts of files")
	}
	return readBlob(resp.Body)
}

func (s *s3Remote) Stat(ctx context.Context, key string) (int64, error) {
	u, _ := s.objectURL(key, nil)
	resp, err := s.do(ctx, http.MethodHead, u, nil, 0)
	if err != nil {
		return 0, s3NoBlob(err)
	}
	resp.Body.Close()
	return resp.ContentLength, nil
}

func (s *s3Remote) Files(ctx context.Context, dir string) ([]blob, error) {
	list, err := s.list(ctx, dir)
	for i := range list {
		list[i].Name = path.Base(list[i].Name)
	}
	return list, err
}

func (s *s3Remote) Remove(ctx context.Context, key string) error {
	u, _ := s.objectURL(key, nil)
	resp, err := s.do(ctx, http.MethodDelete, u, nil, 0)
	if err != nil {
		return s3NoBlob(err)
	}
	resp.Body.Close()
	return nil
}

func (s *s3Remote) Drop(ctx context.Context, repo string) error { return s.DeleteRun(ctx, repo) }

// ---- the bridge

// What restic may do through a bridge.
const (
	bridgeRead   = iota // restore, verify
	bridgeAppend        // copy: adds files, removes only its own locks
	bridgeFull          // remove old copies
)

type bridge struct {
	ctx  context.Context
	repo string
	mode int
	open func() (blobs, error)

	mu   sync.Mutex
	cur  blobs
	last error // why the storage did not answer, for the message
}

var blobNameRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (b *bridge) store() (blobs, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cur == nil {
		s, err := b.open()
		if err != nil {
			b.last = err
			return nil, err
		}
		b.cur = s
	}
	return b.cur, nil
}

// with does one thing in the storage. A connection that failed is opened
// anew: restic itself tries again for up to a quarter of an hour.
func (b *bridge) with(f func(blobs) error) error {
	var err error
	for try := 0; try < 2; try++ {
		var s blobs
		if s, err = b.store(); err == nil {
			if err = f(s); err == nil || errors.Is(err, errNoBlob) {
				return err
			}
			b.mu.Lock()
			b.last = err
			if b.cur == s {
				b.cur = nil
				_ = s.Close()
			}
			b.mu.Unlock()
		}
		if b.ctx.Err() != nil {
			return b.ctx.Err()
		}
	}
	return err
}

func (b *bridge) close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cur != nil {
		_ = b.cur.Close()
		b.cur = nil
	}
}

func (b *bridge) lastError() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.last
}

var blobTypes = []string{"data", "index", "keys", "locks", "snapshots"}

// blobKey is where a file of the repository lies: as restic lays it out.
func blobKey(repo, kind, name string) string {
	if kind == "data" {
		return repo + "/data/" + name[:2] + "/" + name
	}
	return repo + "/" + kind + "/" + name
}

func (b *bridge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	fail := func(err error) {
		if errors.Is(err, errNoBlob) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		http.Error(w, "storage: "+err.Error(), http.StatusInternalServerError)
	}
	p := strings.Trim(r.URL.Path, "/")
	kind, name, _ := strings.Cut(p, "/")
	var key string
	switch {
	case p == "":
		if r.Method != http.MethodPost || b.mode == bridgeRead { // ?create=true
			http.Error(w, "not allowed", http.StatusForbidden)
		}
		return
	case p == "config":
		key = b.repo + "/config"
	case !slices.Contains(blobTypes, kind):
		http.Error(w, "not found", http.StatusNotFound)
		return
	case name == "":
		if r.Method != http.MethodGet {
			http.Error(w, "not allowed", http.StatusMethodNotAllowed)
			return
		}
		list := []blob{}
		err := b.with(func(s blobs) error {
			all, err := s.Files(b.ctx, b.repo+"/"+kind)
			list = list[:0]
			for _, x := range all {
				if blobNameRe.MatchString(x.Name) {
					list = append(list, x)
				}
			}
			return err
		})
		if err != nil {
			fail(err)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.x.restic.rest.v2")
		_ = json.NewEncoder(w).Encode(list)
		return
	case blobNameRe.MatchString(name):
		key = blobKey(b.repo, kind, name)
	default:
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	switch r.Method {
	case http.MethodHead:
		var size int64
		if err := b.with(func(s blobs) (err error) { size, err = s.Stat(b.ctx, key); return }); err != nil {
			fail(err)
			return
		}
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	case http.MethodGet:
		off, n, ranged := int64(0), int64(-1), false
		if h := r.Header.Get("Range"); h != "" {
			from, to, _ := strings.Cut(strings.TrimPrefix(h, "bytes="), "-")
			var err error
			if off, err = strconv.ParseInt(from, 10, 64); err != nil || off < 0 {
				http.Error(w, "range", http.StatusRequestedRangeNotSatisfiable)
				return
			}
			if to != "" {
				end, err := strconv.ParseInt(to, 10, 64)
				if err != nil || end < off {
					http.Error(w, "range", http.StatusRequestedRangeNotSatisfiable)
					return
				}
				n = end - off + 1
			}
			ranged = true
		}
		var body []byte
		if err := b.with(func(s blobs) (err error) { body, err = s.Read(b.ctx, key, off, n); return }); err != nil {
			fail(err)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		if ranged {
			w.WriteHeader(http.StatusPartialContent)
		}
		_, _ = w.Write(body)
	case http.MethodPost:
		if b.mode == bridgeRead {
			http.Error(w, "not allowed", http.StatusForbidden)
			return
		}
		body, err := readBlob(r.Body)
		if err != nil {
			fail(err)
			return
		}
		// Every file but the config is named by its sum: what arrived is
		// whole before it goes to the storage.
		if kind != "config" {
			if sum := sha256.Sum256(body); hex.EncodeToString(sum[:]) != name {
				http.Error(w, "the file came damaged", http.StatusBadRequest)
				return
			}
		}
		if err := b.with(func(s blobs) error { return s.Put(b.ctx, key, bytes.NewReader(body), int64(len(body))) }); err != nil {
			fail(err)
		}
	case http.MethodDelete:
		if b.mode != bridgeFull && !(b.mode == bridgeAppend && kind == "locks") {
			http.Error(w, "not allowed", http.StatusForbidden)
			return
		}
		if err := b.with(func(s blobs) error { return s.Remove(b.ctx, key) }); err != nil {
			fail(err)
		}
	default:
		http.Error(w, "not allowed", http.StatusMethodNotAllowed)
	}
}

// storageTimeout bounds one look at the storage outside restic.
const storageTimeout = 2 * time.Minute
