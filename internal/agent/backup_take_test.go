package agent

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	tRepo = "inc-0123456789abcdef"
	tPass = "a test password"
)

func tLinkID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// tLink lays a link between two calls of this process, as the panels do.
func tLink(t *testing.T) (source, keeper string, cut func()) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	a, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	b, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	source, keeper = tLinkID(), tLinkID()
	for id, c := range map[string]net.Conn{source: a, keeper: b} {
		go func() {
			p, _ := json.Marshal(map[string]string{"id": id})
			_ = streamLink(context.Background(), p, c, c)
			c.Close()
		}()
	}
	return source, keeper, func() { a.Close() }
}

// tServe takes over the link as handleIncServe does, with restic run here.
func tServe(t *testing.T, root, link string, limit int64, check func(string) error) (*take, chan error) {
	t.Helper()
	l, err := takeLink(context.Background(), link)
	if err != nil {
		t.Fatal(err)
	}
	p := IncServeParams{IncRepo: IncRepo{Repo: tRepo, Target: BackupTarget{Type: "local"}, Password: tPass}, Limit: limit}
	ctx := context.Background()
	br := &bridge{ctx: ctx, repo: tRepo, mode: bridgeRead, open: func() (blobs, error) { return localBlobs{root}, nil }}
	dir := t.TempDir()
	tk := newTake(ctx, p, br, dir)
	tk.stop = func() { _ = l.Close() }
	tk.check = check
	if err := tk.readHead(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		serveLink(l, tk)
		_, err := tk.finish()
		done <- err
	}()
	return tk, done
}

func tRestic(t *testing.T, repo string, args ...string) (string, error) {
	t.Helper()
	bin := os.Getenv("SOVA_TEST_RESTIC")
	if bin == "" {
		t.Skip("SOVA_TEST_RESTIC is not set")
	}
	cmd := exec.Command(bin, args...)
	cmd.Env = []string{"RESTIC_REPOSITORY=" + repo, "RESTIC_PASSWORD=" + tPass, "RESTIC_CACHE_DIR=" + t.TempDir(), "HOME=/nonexistent", "PATH=/usr/bin:/bin"}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func tMust(t *testing.T, repo string, args ...string) string {
	t.Helper()
	out, err := tRestic(t, repo, args...)
	if err != nil {
		t.Fatalf("restic %v: %v\n%s", args, err, out)
	}
	return out
}

func tCheck(t *testing.T) func(string) error {
	return func(root string) error {
		if out, err := tRestic(t, root+"/"+tRepo, "--no-cache", "repair", "index"); err != nil {
			return errors.New(out)
		}
		out, err := tRestic(t, root+"/"+tRepo, "--no-cache", "check", "--read-data")
		if err != nil || strings.Contains(out, "not referenced in any index") {
			return errors.New(out)
		}
		return nil
	}
}

func tFiles(t *testing.T, root string) map[string]string {
	t.Helper()
	m := map[string]string{}
	_ = filepath.Walk(root, func(p string, st os.FileInfo, err error) error {
		if err == nil && st.Mode().IsRegular() {
			b, _ := os.ReadFile(p)
			s := sha256.Sum256(b)
			m[strings.TrimPrefix(p, root)] = hex.EncodeToString(s[:])
		}
		return nil
	})
	return m
}

// tCopy makes one copy over a link, as the other server would.
func tCopy(t *testing.T, root, src string, limit int64) (string, error) {
	t.Helper()
	a, b, _ := tLink(t)
	tk, done := tServe(t, root, b, limit, tCheck(t))
	ctx, end, err := withLink(context.Background(), BackupTarget{Type: linkTarget, Path: a})
	if err != nil {
		t.Fatal(err)
	}
	br := &bridge{ctx: ctx, repo: tRepo, mode: bridgeAppend, open: func() (blobs, error) { return openLink(BackupTarget{Path: a}) }}
	srv := httptest.NewServer(br)
	defer srv.Close()
	type ans struct {
		out string
		err error
	}
	got := make(chan ans, 1)
	go func() {
		out, err := tRestic(t, "rest:"+srv.URL+"/", "backup", "--retry-lock", "0s", src)
		got <- ans{out, err}
	}()
	select {
	case x := <-got:
		end()
		if err := <-done; err != nil {
			return "", err
		}
		if x.err != nil {
			t.Fatalf("%v\n%s", x.err, x.out)
		}
	case err := <-done:
		end()
		return "", err
	}
	return tk.snap, nil
}

func tRepoWith(t *testing.T) (root, src string) {
	t.Helper()
	old := takeOpens
	t.Cleanup(func() { takeOpens = old })
	root, src = t.TempDir(), t.TempDir()
	takeOpens = func(_ *take, snap string) error {
		out, err := tRestic(t, root+"/"+tRepo, "--no-lock", "cat", "tree", snap)
		if err != nil {
			return errors.New(out)
		}
		return nil
	}
	tMust(t, root+"/"+tRepo, "init")
	for i, n := range []string{"a", "b", "c"} {
		b := make([]byte, 3<<20*(i+1))
		_, _ = rand.Read(b)
		if err := os.WriteFile(src+"/"+n, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root, src
}

func TestTakeCopies(t *testing.T) {
	root, src := tRepoWith(t)
	old := takeBatch
	takeBatch = 2 << 20 // so that batches follow each other
	defer func() { takeBatch = old }()
	first, err := tCopy(t, root, src, 0)
	if err != nil || first == "" {
		t.Fatal(first, err)
	}
	was := tFiles(t, src)
	size := func() (n int64) {
		all, _ := localBlobs{root}.Files(context.Background(), tRepo+"/data")
		for _, x := range all {
			n += x.Size
		}
		return
	}
	before := size()
	_ = os.WriteFile(src+"/new", bytes.Repeat([]byte("новий файл"), 1000), 0o600)
	second, err := tCopy(t, root, src, 0)
	if err != nil || second == "" || second == first {
		t.Fatal(second, err)
	}
	if n := size() - before; n <= 0 || n > 200<<10 {
		t.Fatalf("a small change added %d bytes", n)
	}
	out := t.TempDir()
	tMust(t, root+"/"+tRepo, "restore", first, "--target", out)
	if got := tFiles(t, out+src); len(got) != 3 || !equalMaps(got, was) {
		t.Fatal("the first copy came back different")
	}
	tMust(t, root+"/"+tRepo, "check", "--read-data")
	if l, _ := os.ReadDir(root + "/" + tRepo + "/locks"); len(l) != 0 {
		t.Fatal("locks of another server are left here")
	}
}

func equalMaps(a, b map[string]string) bool {
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return len(a) == len(b)
}

func TestTakeLimit(t *testing.T) {
	root, src := tRepoWith(t)
	if _, err := tCopy(t, root, src, 5<<20); err == nil || !strings.Contains(err.Error(), TakeLimitError) {
		t.Fatal(err)
	}
	if out := tMust(t, root+"/"+tRepo, "snapshots", "--json"); strings.TrimSpace(out) != "[]" {
		t.Fatal(out)
	}
}

// What a broken into server may try over the link.
func TestTakeRefuses(t *testing.T) {
	root, src := tRepoWith(t)
	good, err := tCopy(t, root, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	was := tFiles(t, root)
	ctx := context.Background()
	open := func() (*linkBlobs, chan error, func()) {
		a, b, _ := tLink(t)
		_, done := tServe(t, root, b, 0, tCheck(t))
		_, end, err := withLink(ctx, BackupTarget{Type: linkTarget, Path: a})
		if err != nil {
			t.Fatal(err)
		}
		s, _ := openLink(BackupTarget{Path: a})
		return s.(*linkBlobs), done, end
	}
	put := func(s *linkBlobs, kind string, body []byte) error {
		sum := sha256.Sum256(body)
		return s.Put(ctx, blobKey(tRepo, kind, hex.EncodeToString(sum[:])), bytes.NewReader(body), int64(len(body)))
	}

	s, done, end := open()
	if b, err := s.Read(ctx, blobKey(tRepo, "snapshots", good), 0, -1); err != nil || len(b) == 0 {
		t.Fatal("reads its own copies", err)
	}
	for path := range was {
		key := strings.TrimPrefix(path, "/")
		if s.Remove(ctx, key) == nil {
			t.Fatal("removed " + key)
		}
		if strings.Contains(key, "/data/") || strings.Contains(key, "/index/") {
			_ = s.Put(ctx, key, strings.NewReader("junk"), 4)
		} else if s.Put(ctx, key, strings.NewReader("junk"), 4) == nil {
			t.Fatal("overwrote " + key)
		}
	}
	if put(s, "keys", []byte("another key")) == nil {
		t.Fatal("added a key")
	}
	for _, p := range []string{"inc-ffffffffffffffff/x/../../config", tRepo + "/../../etc/passwd", tRepo + "/data/../../../x"} {
		if _, err := s.Read(ctx, p, 0, -1); err == nil {
			t.Fatal("read " + p)
		}
	}
	end()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !equalMaps(tFiles(t, root), was) {
		t.Fatal("the repository changed")
	}

	// Junk that only its name vouches for.
	s, done, end = open()
	_ = put(s, "data", bytes.Repeat([]byte("junk"), 5000))
	end()
	if err := <-done; err == nil {
		t.Fatal("junk was taken")
	}
	if !equalMaps(tFiles(t, root), was) {
		t.Fatal("junk got into the repository")
	}

	// The worst: a pack made with the right key that says it holds all the
	// old pieces, and a list saying the same. A cleaning could then take
	// the true ones for spare copies and remove them.
	pack, index := forge(t, root+"/"+tRepo)
	s, done, end = open()
	_ = put(s, "data", pack)
	_ = put(s, "index", index)
	end()
	// "wrong data": restic took the pack for one of its own and only reading
	// the pieces gave it away, so the forgery is a good one.
	if err := <-done; err == nil || !strings.Contains(err.Error(), "wrong data returned") {
		t.Fatal("a forged pack: ", err)
	}
	if !equalMaps(tFiles(t, root), was) {
		t.Fatal("the forged pack got into the repository")
	}

	// A record of a copy that is not there.
	s, done, end = open()
	_ = put(s, "snapshots", []byte("not a copy"))
	end()
	if err := <-done; err == nil || !equalMaps(tFiles(t, root), was) {
		t.Fatal("a false copy", err)
	}

	// A list alone is dropped without a word.
	s, done, end = open()
	_ = put(s, "index", index)
	end()
	if err := <-done; err != nil || !equalMaps(tFiles(t, root), was) {
		t.Fatal("a forged list", err)
	}
}

func TestTakeCutLinkGoesOn(t *testing.T) {
	root, src := tRepoWith(t)
	a, b, cut := tLink(t)
	tk, done := tServe(t, root, b, 0, tCheck(t))
	ctx, end, err := withLink(context.Background(), BackupTarget{Type: linkTarget, Path: a})
	if err != nil {
		t.Fatal(err)
	}
	defer end()
	// One true pack arrives, then the connection breaks.
	other := t.TempDir()
	_ = os.CopyFS(other, os.DirFS(root))
	tMust(t, other+"/"+tRepo, "backup", src)
	packs, _ := localBlobs{other}.Files(ctx, tRepo+"/data")
	key := blobKey(tRepo, "data", packs[0].Name)
	body, _ := os.ReadFile(other + "/" + key)
	s, _ := openLink(BackupTarget{Path: a})
	if err := s.Put(ctx, key, bytes.NewReader(body), int64(len(body))); err != nil {
		t.Fatal(err)
	}
	cut()
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the other server did not notice")
	}
	if err := linkErr(ctx, ctx.Err()); !errors.Is(err, errLinkGone) {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if tk.kept != int64(len(body)) {
		t.Fatal("what was kept is not counted", tk.kept)
	}
	if _, err := os.Stat(root + "/" + key); err != nil {
		t.Fatal("what came before the cut is lost")
	}
	if _, err := tCopy(t, root, src, 0); err != nil {
		t.Fatal(err)
	}
	tMust(t, root+"/"+tRepo, "check", "--read-data")
}

func TestLinkNobodyWaits(t *testing.T) {
	old := linkWait
	linkWait = 50 * time.Millisecond
	defer func() { linkWait = old }()
	if _, err := takeLink(context.Background(), tLinkID()); err == nil {
		t.Fatal("no link, no error")
	}
	id := tLinkID()
	a, b := net.Pipe()
	defer a.Close()
	p, _ := json.Marshal(map[string]string{"id": id})
	if err := streamLink(context.Background(), p, b, b); err == nil {
		t.Fatal("a link nobody took stays")
	}
	links.Lock()
	defer links.Unlock()
	if len(links.m) != 0 {
		t.Fatal(links.m)
	}
}

// ---- restic's own packing, to forge with

type tKey struct {
	MAC struct {
		K []byte `json:"k"`
		R []byte `json:"r"`
	} `json:"mac"`
	Encrypt []byte `json:"encrypt"`
}

func (k tKey) seal(plain []byte) []byte {
	iv := make([]byte, 16)
	_, _ = rand.Read(iv)
	c, _ := aes.NewCipher(k.Encrypt)
	out := make([]byte, len(plain))
	cipher.NewCTR(c, iv).XORKeyStream(out, plain)
	m, _ := aes.NewCipher(k.MAC.K)
	s := make([]byte, 16)
	m.Encrypt(s, iv)
	return append(append(append([]byte{}, iv...), out...), poly1305(out, k.MAC.R, s)...)
}

func poly1305(msg, r16, s16 []byte) []byte {
	le := func(b []byte) *big.Int {
		x := bytes.Clone(b)
		for i, j := 0, len(x)-1; i < j; i, j = i+1, j-1 {
			x[i], x[j] = x[j], x[i]
		}
		return new(big.Int).SetBytes(x)
	}
	rr := bytes.Clone(r16)
	for _, i := range []int{3, 7, 11, 15} {
		rr[i] &= 15
	}
	for _, i := range []int{4, 8, 12} {
		rr[i] &= 252
	}
	r, p, acc := le(rr), new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 130), big.NewInt(5)), new(big.Int)
	for len(msg) > 0 {
		n := min(16, len(msg))
		acc.Add(acc, le(append(bytes.Clone(msg[:n]), 1)))
		acc.Mod(acc.Mul(acc, r), p)
		msg = msg[n:]
	}
	acc.Add(acc, le(s16))
	out := make([]byte, 16)
	for i, b := range new(big.Int).Mod(acc, new(big.Int).Lsh(big.NewInt(1), 128)).FillBytes(make([]byte, 16)) {
		out[15-i] = b
	}
	return out
}

// forge makes a pack of junk and a list, both saying that every piece of the
// repository lies in it.
func forge(t *testing.T, repo string) (pack, index []byte) {
	t.Helper()
	var k tKey
	if err := json.Unmarshal([]byte(tMust(t, repo, "cat", "masterkey")), &k); err != nil {
		t.Fatal(err)
	}
	type jblob struct {
		ID     string `json:"id"`
		Type   string `json:"type"`
		Offset int    `json:"offset"`
		Length int    `json:"length"`
	}
	var blobs []jblob
	var header []byte
	for _, l := range strings.Split(strings.TrimSpace(tMust(t, repo, "list", "blobs")), "\n") {
		kind, id, _ := strings.Cut(l, " ")
		body := k.seal([]byte("junk in place of the data"))
		raw, err := hex.DecodeString(id)
		if err != nil || len(raw) != 32 {
			continue
		}
		b := byte(0)
		if kind == "tree" {
			b = 1
		}
		header = append(header, b)
		header = binary.LittleEndian.AppendUint32(header, uint32(len(body)))
		header = append(header, raw...)
		blobs = append(blobs, jblob{id, kind, len(pack), len(body)})
		pack = append(pack, body...)
	}
	if len(blobs) < 3 {
		t.Fatal("no pieces")
	}
	h := k.seal(header)
	pack = append(pack, h...)
	pack = binary.LittleEndian.AppendUint32(pack, uint32(len(h)))
	sum := sha256.Sum256(pack)
	j, _ := json.Marshal(map[string]any{"packs": []any{map[string]any{"id": hex.EncodeToString(sum[:]), "blobs": blobs}}})
	return pack, k.seal(j)
}
