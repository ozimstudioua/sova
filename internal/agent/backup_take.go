package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
)

// Taking incremental copies from another server that makes them itself.
//
// That server may be broken into, and it knows the repository's password: it
// can write anything restic would believe. So nothing it sends goes into the
// repository as it came. New packs wait in a folder aside; there restic lists
// them anew and reads every piece back against its sum, and only then they go
// in, with the list made here. Its own list is thrown away: one that says
// "what the old copies need lies in this junk" would make the next cleaning
// remove the good files. It can remove nothing and change nothing.

const takePrefix = ".take-"

// A batch is checked and put away while the next one comes in. In a remote
// storage it takes long, so batches are small there.
var (
	takeBatch       int64 = 2 << 30
	takeBatchRemote int64 = 256 << 20
)

type IncServeParams struct {
	IncRepo
	Link string `json:"link"`
	// Read: the other server restores, and may only read.
	Read bool `json:"read,omitempty"`
	// Limit is how much it may add, in bytes; 0 is up to the disk's reserve.
	Limit int64 `json:"limit,omitempty"`
}

type IncServeResult struct {
	Snap string `json:"snap"` // the copy made, "" when it was not finished
	// Added is what went into the storage, also when it ended badly.
	Added int64  `json:"added"`
	Error string `json:"error,omitempty"`
}

// TakeLimitError starts the message when the other server sent too much.
const TakeLimitError = "the limit is reached"

func handleIncServe(ctx context.Context, params json.RawMessage) (any, error) {
	var p IncServeParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if err := p.IncRepo.check(); err != nil {
		return nil, err
	}
	l, err := takeLink(ctx, p.Link)
	if err != nil {
		return nil, err
	}
	defer l.Close()
	m := incLock(p.Repo)
	m.RLock()
	defer m.RUnlock()
	br := &bridge{ctx: ctx, repo: p.Repo, mode: bridgeRead, open: func() (blobs, error) { return openBlobs(ctx, p.Target) }}
	defer br.close()
	if p.Read {
		serveLink(l, br)
		return IncServeResult{}, nil
	}
	if err := os.MkdirAll(BackupRoot, 0o700); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(BackupRoot, takePrefix)
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	t := newTake(ctx, p, br, dir)
	t.stop = func() { _ = l.Close() }
	t.check = t.resticCheck
	if err := t.readHead(); err != nil {
		return nil, fmt.Errorf("storage: %w", err)
	}
	serveLink(l, t)
	res, err := t.finish()
	if err != nil {
		res.Error = err.Error()
	}
	return res, nil
}

type take struct {
	ctx   context.Context
	p     IncServeParams
	br    *bridge // the repository, to read
	dir   string
	max   int64
	stop  func() // ends the link
	check func(root string) error
	head  map[string][]byte // the config and the keys, for a batch to be a repository

	mu     sync.Mutex
	turn   *sync.Cond
	cur    *batch
	busy   bool // a batch is being put away
	n      int
	added  int64 // came in
	kept   int64 // went into the repository
	err    error
	locks  map[string][]byte
	snap   string
	snapIs []byte
}

type batch struct {
	root   string
	size   int64
	writes int // files on their way in
	packs  map[string]int64
}

func newTake(ctx context.Context, p IncServeParams, br *bridge, dir string) *take {
	t := &take{ctx: ctx, p: p, br: br, dir: dir, max: takeBatchRemote, stop: func() {}, locks: map[string][]byte{}, head: map[string][]byte{}}
	if p.Target.Type == "local" {
		t.max = takeBatch
	}
	t.turn = sync.NewCond(&t.mu)
	t.next()
	return t
}

func (t *take) next() {
	t.n++
	t.cur = &batch{root: fmt.Sprintf("%s/%d", t.dir, t.n), packs: map[string]int64{}}
}

func (t *take) readHead() error {
	return t.br.with(func(s blobs) error {
		b, err := s.Read(t.ctx, t.p.Repo+"/config", 0, -1)
		if err != nil {
			return err
		}
		t.head[t.p.Repo+"/config"] = b
		keys, err := s.Files(t.ctx, t.p.Repo+"/keys")
		if err != nil {
			return err
		}
		for _, k := range keys {
			key := blobKey(t.p.Repo, "keys", k.Name)
			if b, err = s.Read(t.ctx, key, 0, -1); err != nil {
				return err
			}
			t.head[key] = b
		}
		return nil
	})
}

// fail ends it all; the first reason counts.
func (t *take) fail(err error) {
	t.mu.Lock()
	if t.err == nil {
		t.err = err
	}
	t.turn.Broadcast()
	t.mu.Unlock()
	t.stop()
}

func (t *take) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	kind, name, _ := strings.Cut(strings.Trim(r.URL.Path, "/"), "/")
	if kind == "locks" { // of this copy alone: ours are not its business
		t.serveLock(w, r, name)
		return
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		t.br.ServeHTTP(w, r)
		return
	case http.MethodPost:
	default:
		http.Error(w, "not allowed", http.StatusForbidden)
		return
	}
	if !blobNameRe.MatchString(name) {
		http.Error(w, "not allowed", http.StatusForbidden)
		return
	}
	var err error
	switch kind {
	case "data":
		err = t.pack(name, r.Body)
	case "index": // made here anew
		_, err = io.Copy(io.Discard, io.LimitReader(r.Body, maxBlob))
	case "snapshots":
		err = t.snapshot(name, r.Body)
	default: // the config and the keys above all
		http.Error(w, "not allowed", http.StatusForbidden)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

const maxSmall = 8 << 20 // a snapshot, a lock

func readNamed(name string, r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxSmall+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxSmall {
		return nil, errors.New("too big")
	}
	if sum := sha256.Sum256(b); hex.EncodeToString(sum[:]) != name {
		return nil, errors.New("the file came damaged")
	}
	return b, nil
}

func (t *take) serveLock(w http.ResponseWriter, r *http.Request, name string) {
	if name != "" && !blobNameRe.MatchString(name) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	var body []byte
	if r.Method == http.MethodPost {
		var err error
		if body, err = readNamed(name, r.Body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	have, ok := t.locks[name]
	switch {
	case r.Method == http.MethodGet && name == "":
		list := []blob{}
		for n, b := range t.locks {
			list = append(list, blob{n, int64(len(b))})
		}
		w.Header().Set("Content-Type", "application/vnd.x.restic.rest.v2")
		_ = json.NewEncoder(w).Encode(list)
	case r.Method == http.MethodPost && len(t.locks) < 16:
		t.locks[name] = body
	case r.Method == http.MethodDelete && ok:
		delete(t.locks, name)
	case r.Method == http.MethodGet && ok:
		_, _ = w.Write(have)
	case r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodDelete:
		http.Error(w, "not found", http.StatusNotFound)
	default:
		http.Error(w, "not allowed", http.StatusForbidden)
	}
}

func (t *take) snapshot(name string, r io.Reader) error {
	b, err := readNamed(name, r)
	if err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.snap != "" && t.snap != name {
		return errors.New("one copy at a time")
	}
	t.snap, t.snapIs = name, b
	return t.err
}

// takeReserve is what always stays free on the disk.
func takeReserve(dir string) (free, reserve int64) {
	var st syscall.Statfs_t
	if syscall.Statfs(dir, &st) != nil {
		return 0, 1
	}
	return int64(st.Bavail) * int64(st.Bsize), min(20<<30, max(1<<30, int64(st.Blocks)*int64(st.Bsize)/20))
}

// room counts n more bytes against the limits.
func (t *take) room(n int64) error {
	t.mu.Lock()
	t.added += n
	added, err := t.added, t.err
	t.mu.Unlock()
	if err != nil {
		return err
	}
	if t.p.Limit > 0 && added > t.p.Limit {
		err = fmt.Errorf("%s: the other server sent more than %d MB of new data", TakeLimitError, t.p.Limit>>20)
	} else if free, reserve := takeReserve(t.dir); free < reserve {
		err = fmt.Errorf("%s: only %d MB is free on this server's disk", TakeLimitError, free>>20)
	}
	if err != nil {
		t.fail(err)
	}
	return err
}

type roomReader struct {
	t *take
	r io.Reader
	n int64
}

func (r *roomReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if n > 0 {
		r.n += int64(n)
		if r.n > maxBlob {
			return 0, errors.New("the file is too big")
		}
		if rerr := r.t.room(int64(n)); rerr != nil {
			return 0, rerr
		}
	}
	return n, err
}

func (t *take) pack(name string, body io.Reader) error {
	t.mu.Lock()
	// The last batch is not away yet and this one is full: it waits.
	for t.busy && t.cur.size >= t.max && t.err == nil {
		t.turn.Wait()
	}
	if t.err != nil {
		defer t.mu.Unlock()
		return t.err
	}
	b := t.cur
	b.writes++
	t.mu.Unlock()

	size, err := t.write(b, name, body)

	t.mu.Lock()
	defer t.mu.Unlock()
	b.writes--
	if err == nil {
		if _, again := b.packs[name]; again {
			t.added -= size
		} else {
			b.packs[name] = size
			b.size += size
		}
	} else {
		t.added -= size
	}
	if b.writes == 0 {
		t.turn.Broadcast()
	}
	if t.cur.size >= t.max && !t.busy && t.err == nil {
		full := t.cur
		t.busy = true
		t.next()
		go func() {
			if err := t.away(full); err != nil {
				t.fail(err)
			}
			t.mu.Lock()
			t.busy = false
			t.turn.Broadcast()
			t.mu.Unlock()
		}()
	}
	if err == nil {
		err = t.err
	}
	return err
}

// write puts a pack aside, if it is what its name says.
func (t *take) write(b *batch, name string, body io.Reader) (int64, error) {
	path := b.root + "/" + blobKey(t.p.Repo, "data", name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return 0, err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".part-")
	if err != nil {
		return 0, err
	}
	defer os.Remove(f.Name())
	h := sha256.New()
	in := &roomReader{t: t, r: body}
	_, err = io.CopyBuffer(io.MultiWriter(f, h), in, make([]byte, 256<<10))
	if err == nil && hex.EncodeToString(h.Sum(nil)) != name {
		err = errors.New("the file came damaged")
	}
	if err == nil && t.p.Target.Type == "local" {
		err = f.Sync() // it goes in by its name alone
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	return in.n, err
}

// away checks a batch and puts it into the repository: the packs, then the
// list of what is in them.
func (t *take) away(b *batch) error {
	t.mu.Lock()
	for b.writes > 0 {
		t.turn.Wait()
	}
	t.mu.Unlock()
	defer os.RemoveAll(b.root)
	if len(b.packs) == 0 {
		return nil
	}
	aside := localBlobs{b.root}
	for key, body := range t.head {
		if err := aside.Put(t.ctx, key, strings.NewReader(string(body)), int64(len(body))); err != nil {
			return err
		}
	}
	if err := t.check(b.root); err != nil {
		return fmt.Errorf("what the other server sent is not in order, nothing of it was added: %w", err)
	}
	index, err := aside.Files(t.ctx, t.p.Repo+"/index")
	if err != nil {
		return err
	}
	if len(index) == 0 {
		return errors.New("what the other server sent is not in order: it has no contents")
	}
	names := make([]string, 0, len(b.packs))
	for n := range b.packs {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		if err := t.keep(b.root, blobKey(t.p.Repo, "data", n)); err != nil {
			return fmt.Errorf("storage: %w", err)
		}
		t.mu.Lock()
		t.kept += b.packs[n]
		t.mu.Unlock()
	}
	for _, x := range index {
		if blobNameRe.MatchString(x.Name) {
			if err := t.keep(b.root, blobKey(t.p.Repo, "index", x.Name)); err != nil {
				return fmt.Errorf("storage: %w", err)
			}
		}
	}
	return nil
}

func (t *take) keep(root, key string) error {
	path := root + "/" + key
	return t.br.with(func(s blobs) error {
		if l, ok := s.(localBlobs); ok {
			if err := os.MkdirAll(filepath.Dir(l.root+"/"+key), 0o700); err != nil {
				return err
			}
			return os.Rename(path, l.root+"/"+key)
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			return err
		}
		return s.Put(t.ctx, key, f, st.Size())
	})
}

// resticCheck lists the packs in root and reads every piece of them back.
func (t *take) resticCheck(root string) error {
	box, err := openIncOn(t.ctx, t.p.IncRepo, bridgeFull, t.p.Repo+"-take", func() (blobs, error) { return localBlobs{root}, nil })
	if err != nil {
		return err
	}
	defer box.close()
	if _, err := box.run(t.ctx, incRun{args: []string{"--no-cache", "repair", "index"}}); err != nil {
		return err
	}
	out := &limitedBuffer{max: 64 << 10}
	res, err := box.run(t.ctx, incRun{args: []string{"--no-cache", "check", "--read-data"}, stdout: out})
	if err != nil {
		return err
	}
	if s := out.String() + res.stderr; strings.Contains(s, "not referenced in any index") {
		return errors.New("a file cannot be read")
	}
	return nil
}

// finish puts away what is left and, last of all, the copy's own record.
// Without it (the connection broke) the packs stay: the next copy goes on
// from there.
func (t *take) finish() (res IncServeResult, err error) {
	t.mu.Lock()
	for t.busy {
		t.turn.Wait()
	}
	last, snap, body := t.cur, t.snap, t.snapIs
	err = t.err
	t.mu.Unlock()
	defer func() { res.Added = t.kept }()
	if err == nil {
		err = t.away(last)
	}
	if err != nil {
		return res, err
	}
	if snap == "" {
		return res, nil
	}
	key := blobKey(t.p.Repo, "snapshots", snap)
	if err := t.br.with(func(s blobs) error {
		return s.Put(t.ctx, key, strings.NewReader(string(body)), int64(len(body)))
	}); err != nil {
		return res, fmt.Errorf("storage: %w", err)
	}
	if err := t.opens(snap); err != nil {
		_ = t.br.with(func(s blobs) error { return s.Remove(t.ctx, key) })
		return res, fmt.Errorf("the copy does not open: %w", err)
	}
	res.Snap = snap
	return res, nil
}

// opens: the copy and its top folder can be read from the repository.
var takeOpens = func(t *take, snap string) error {
	box, err := openInc(t.ctx, t.p.IncRepo, bridgeRead)
	if err != nil {
		return err
	}
	defer box.close()
	_, err = box.run(t.ctx, incRun{args: []string{"--no-lock", "cat", "tree", snap}})
	return err
}

func (t *take) opens(snap string) error { return takeOpens(t, snap) }
