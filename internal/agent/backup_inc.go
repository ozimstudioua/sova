package agent

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Incremental copies, made by restic: every copy is a whole one to restore
// from, but only what the storage does not have yet is sent there.
//
// restic reads files of site owners as root, so it runs shut in: it sees the
// one folder it copies and nothing else of the server, has no network and may
// write nothing but its cache. Without that an owner who swaps a folder for a
// link at the right moment gets files of others into a copy of theirs.
//
// To restore or download, a copy is first made into the same archive an
// ordinary one is, and then goes the same way (openBackup).

const resticVersion = "0.20.0"

// The sums are of the files on github.com/restic/restic/releases.
var resticSums = map[string]string{
	"amd64": "0ccd9fa7885074a24603b051e01bf9bd8b5e45d6a1791e9d9887e9e9372107f7",
	"arm64": "1188daded239bccb5952a01d2ad33e77a0d3dc34f9d9fc1e7fdda618d44938ef",
}

const (
	resticBin   = "/usr/local/lib/sova/restic-" + resticVersion
	resticCache = "/var/cache/sova-restic"
	resticRun   = "/run/sova-restic"
)

var (
	incRepoRe = regexp.MustCompile(`^inc-[0-9a-f]{16}$`)
	incSnapRe = blobNameRe
)

// ValidIncRepo: the name of a repository's folder.
func ValidIncRepo(r string) bool { return incRepoRe.MatchString(r) }

// IncRepo is where a plan's incremental copies lie.
type IncRepo struct {
	Repo     string       `json:"repo"`
	Target   BackupTarget `json:"target"`
	Password string       `json:"password"`
}

func (r *IncRepo) check() error {
	if !ValidIncRepo(r.Repo) {
		return errors.New("invalid repository")
	}
	if len(r.Password) < MinBackupPassword || strings.ContainsAny(r.Password, "\r\n\x00") {
		return errors.New("the backup password is too short")
	}
	return nil
}

// Copies and restores share a repository; removing old copies has it alone.
var incLocks sync.Map

func incLock(repo string) *sync.RWMutex {
	m, _ := incLocks.LoadOrStore(repo, &sync.RWMutex{})
	return m.(*sync.RWMutex)
}

var resticOnce sync.Mutex

// ensureRestic fetches the one version the panel was tested with. The
// distributions have older ones.
func ensureRestic(ctx context.Context) error {
	resticOnce.Lock()
	defer resticOnce.Unlock()
	if st, err := os.Stat(resticBin); err == nil && st.Size() > 0 {
		return nil
	}
	want, ok := resticSums[runtime.GOARCH]
	if !ok {
		return errors.New("incremental copies do not work on this processor")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		"https://github.com/restic/restic/releases/download/v"+resticVersion+"/restic_"+resticVersion+"_linux_"+runtime.GOARCH+".bz2", nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("download restic: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("download restic: HTTP %d", resp.StatusCode)
	}
	packed, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return fmt.Errorf("download restic: %w", err)
	}
	if sum := sha256.Sum256(packed); hex.EncodeToString(sum[:]) != want {
		return errors.New("download restic: the file is not the one expected")
	}
	if err := os.MkdirAll(filepath.Dir(resticBin), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(resticBin), ".restic-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = io.Copy(f, bzip2.NewReader(bytes.NewReader(packed)))
	if err == nil {
		err = f.Chmod(0o755)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), resticBin)
}

// cleanInc stops what a stopped agent left running: its restic would go on
// asking a socket nobody listens on.
func cleanInc() {
	_ = exec.Command("systemctl", "kill", "--signal=KILL", "sova-restic-*.service", "sova-quiet-*.service").Run()
	wakeLeft()
	_ = os.RemoveAll(resticRun)
	left, _ := filepath.Glob(BackupRoot + "/" + takePrefix + "*")
	aside, _ := filepath.Glob(BackupRoot + "/" + quietPrefix + "*")
	left = append(left, aside...)
	for _, d := range left {
		_ = os.RemoveAll(d)
	}
	// Caches of repositories long gone, here or on another server.
	caches, _ := os.ReadDir(resticCache)
	for _, d := range caches {
		if st, err := d.Info(); err == nil && time.Since(st.ModTime()) > 60*24*time.Hour {
			_ = os.RemoveAll(resticCache + "/" + d.Name())
		}
	}
}

// incBox runs restic on one repository.
type incBox struct {
	repo  IncRepo
	dir   string // the socket and the password
	cache string
	br    *bridge
	srv   *http.Server
}

func openInc(ctx context.Context, r IncRepo, mode int) (*incBox, error) {
	return openIncOn(ctx, r, mode, r.Repo, func() (blobs, error) { return openBlobs(ctx, r.Target) })
}

// openIncOn: cache is the folder of restic's cache, open gives the storage.
func openIncOn(ctx context.Context, r IncRepo, mode int, cache string, open func() (blobs, error)) (*incBox, error) {
	if err := r.check(); err != nil {
		return nil, err
	}
	if err := ensureRestic(ctx); err != nil {
		return nil, err
	}
	for _, d := range []string{resticRun, resticCache, resticCache + "/" + cache, resticCache + "/" + cache + "/tmp"} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	now := time.Now()
	_ = os.Chtimes(resticCache+"/"+cache, now, now) // cleanInc removes those long unused
	dir, err := os.MkdirTemp(resticRun, "")
	if err != nil {
		return nil, err
	}
	b := &incBox{repo: r, dir: dir, cache: resticCache + "/" + cache}
	b.br = &bridge{ctx: ctx, repo: r.Repo, mode: mode, open: open}
	if err := os.WriteFile(dir+"/pw", []byte(r.Password+"\n"), 0o600); err != nil {
		b.close()
		return nil, err
	}
	l, err := net.Listen("unix", dir+"/s")
	if err != nil {
		b.close()
		return nil, err
	}
	_ = os.Chmod(dir+"/s", 0o600)
	b.srv = &http.Server{Handler: b.br, ReadHeaderTimeout: time.Minute}
	go func() { _ = b.srv.Serve(l) }()
	return b, nil
}

func (b *incBox) close() {
	if b.srv != nil {
		_ = b.srv.Close()
	}
	b.br.close()
	_ = os.RemoveAll(b.dir)
}

type incRun struct {
	args   []string
	home   string // the one folder it may see (the owner's, or the mail's)
	cwd    string // where in it the copy is taken from
	over   []overlay
	stdout io.Writer
	// feed gives the data to copy. The copy is made only if it returns nil:
	// otherwise restic is stopped before it learns of the end.
	feed func(w io.Writer) error
}

// resticResult: exit 0 or 3 (some files could not be read).
type resticResult struct {
	code   int
	stderr string
}

func (b *incBox) run(ctx context.Context, r incRun) (*resticResult, error) {
	var id [8]byte
	_, _ = rand.Read(id[:])
	unit := "sova-restic-" + hex.EncodeToString(id[:])
	args := []string{"--quiet", "--wait", "--pipe", "--collect", "--unit=" + unit,
		"--property=TemporaryFileSystem=/:ro", "--property=PrivateDevices=yes", "--property=PrivateNetwork=yes",
		"--property=NoNewPrivileges=yes", "--property=CapabilityBoundingSet=CAP_DAC_READ_SEARCH",
		"--property=RestrictAddressFamilies=AF_UNIX", "--property=Nice=15", "--property=IOSchedulingPriority=7",
		"--property=BindReadOnlyPaths=" + resticBin,
		"--property=BindReadOnlyPaths=" + b.dir + "/pw:/io/pw",
		"--property=BindPaths=" + b.dir + "/s:/io/s",
		"--property=BindPaths=" + b.cache + ":/cache",
		"--setenv=RESTIC_REPOSITORY=rest:http+unix:///io/s:/", "--setenv=RESTIC_PASSWORD_FILE=/io/pw",
		"--setenv=RESTIC_CACHE_DIR=/cache", "--setenv=TMPDIR=/cache/tmp", "--setenv=RESTIC_PROGRESS_FPS=0.05",
		"--setenv=GOMAXPROCS=" + strconv.Itoa(max(1, min(4, runtime.NumCPU()/2))), "--setenv=GOGC=30",
	}
	if r.home != "" {
		if !slices.ContainsFunc(r.over, func(o overlay) bool { return o.at == r.home }) {
			args = append(args, "--property=BindReadOnlyPaths=\""+r.home+"\"")
		}
		for _, o := range r.over {
			args = append(args, "--property=BindReadOnlyPaths="+o.bind())
		}
		args = append(args, "--property=WorkingDirectory="+r.cwd)
	}
	args = append(args, resticBin, "-o", "rest.connections=3")
	cmd := exec.Command("systemd-run", append(args, r.args...)...)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	kill := func() {
		_ = exec.Command("systemctl", "kill", "--signal=KILL", unit+".service").Run()
	}
	stderr := &limitedBuffer{max: 256 << 10}
	cmd.Stdout, cmd.Stderr = r.stdout, stderr
	var in io.WriteCloser
	if r.feed != nil {
		var err error
		if in, err = cmd.StdinPipe(); err != nil {
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() {
		// The unit may be a moment away from being there.
		for i := 0; i < 5; i++ {
			kill()
			time.Sleep(time.Second)
		}
		_ = cmd.Process.Kill()
	})
	defer stop()
	var feedErr error
	if r.feed != nil {
		if feedErr = r.feed(in); feedErr != nil {
			kill()
		}
		_ = in.Close()
	}
	err := cmd.Wait()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	res := &resticResult{stderr: stderr.String()}
	var ee *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &ee):
		res.code = ee.ExitCode()
	default:
		return nil, err
	}
	// restic that died by itself says why; the feed only saw a closed pipe.
	if feedErr != nil && (res.code <= 0 || res.stderr == "") {
		return nil, feedErr
	}
	if feedErr != nil || res.code != 0 && res.code != 3 {
		msg := resticMessage(res.stderr)
		if last := b.br.lastError(); last != nil {
			msg = strings.TrimSpace("storage: " + last.Error() + ". " + msg)
		}
		if msg == "" {
			msg = fmt.Sprintf("exit code %d", res.code)
		}
		return nil, fmt.Errorf("restic: %s", msg)
	}
	return res, nil
}

// resticMessage is what matters of restic's words: they come as text or, with
// --json, as objects.
func resticMessage(s string) string {
	last := ""
	for _, l := range strings.Split(s, "\n") {
		l = strings.TrimSpace(l)
		var m struct {
			Type    string `json:"message_type"`
			Message string `json:"message"`
			Error   struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if strings.HasPrefix(l, "{") && json.Unmarshal([]byte(l), &m) == nil {
			if l = m.Message; l == "" {
				l = m.Error.Message
			}
		}
		if l != "" {
			last = l
		}
	}
	return last[:min(len(last), 500)]
}

// realErrors are the files a copy misses, but for those that were gone by the
// time their turn came: a site lives while it is copied.
func realErrors(stderr string) (first string, n int) {
	for _, l := range strings.Split(stderr, "\n") {
		var m struct {
			Type  string `json:"message_type"`
			Item  string `json:"item"`
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		l = strings.TrimSpace(l)
		if json.Unmarshal([]byte(l), &m) != nil || m.Type != "error" || strings.Contains(m.Error.Message, "no such file or directory") {
			continue
		}
		if n++; first == "" {
			first = m.Item + ": " + m.Error.Message
		}
	}
	return first, n
}

// lastLine keeps the last line written, which with --json is the summary.
type lastLine struct{ cur, last []byte }

func (l *lastLine) Write(p []byte) (int, error) {
	n := len(p)
	for {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			break
		}
		l.last = append(append(l.last[:0], l.cur...), p[:i]...)
		l.cur, p = l.cur[:0], p[i+1:]
	}
	if len(l.cur)+len(p) > 1<<20 {
		l.cur = l.cur[:0]
	}
	l.cur = append(l.cur, p...)
	return n, nil
}

// backup makes one snapshot. name is the archive's name, the same as of an
// ordinary copy.
func (b *incBox) backup(ctx context.Context, name string, r incRun) (*BackupItem, error) {
	out := &lastLine{}
	r.args = append([]string{"backup", "--json", "--host", "sova", "--tag", name}, r.args...)
	r.stdout = out
	res, err := b.run(ctx, r)
	if err != nil {
		return nil, err
	}
	var sum struct {
		Type  string `json:"message_type"`
		Snap  string `json:"snapshot_id"`
		Added int64  `json:"data_added_packed"`
		Bytes int64  `json:"total_bytes_processed"`
		Files int64  `json:"total_files_processed"`
	}
	if json.Unmarshal(out.last, &sum) != nil || sum.Type != "summary" || !incSnapRe.MatchString(sum.Snap) {
		return nil, errors.New("restic did not say what it made: " + resticMessage(res.stderr))
	}
	if first, n := realErrors(res.stderr); n > 0 || res.code == 3 && !strings.Contains(res.stderr, "no such file") {
		if first == "" {
			first = resticMessage(res.stderr)
		}
		return nil, fmt.Errorf("%d files could not be read: %s", max(n, 1), first)
	}
	return &BackupItem{File: name, Size: sum.Added, Snap: sum.Snap, Full: sum.Bytes, Files: sum.Files}, nil
}

// ---- actions

// handleIncOpen gets a repository ready: makes it when it is not there, and
// takes away the locks a stopped copy left.
func handleIncOpen(ctx context.Context, params json.RawMessage) (any, error) {
	var p IncRepo
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	b, err := openInc(ctx, p, bridgeAppend)
	if err != nil {
		return nil, err
	}
	defer b.close()
	var there bool
	sctx, cancel := context.WithTimeout(ctx, storageTimeout)
	defer cancel()
	err = b.br.with(func(s blobs) error {
		// Asked here too, not only by restic: it would try again for a
		// quarter of an hour before it says what is wrong.
		if _, err := s.Files(sctx, p.Repo+"/keys"); err != nil {
			return err
		}
		_, err := s.Stat(sctx, p.Repo+"/config")
		there = err == nil
		if errors.Is(err, errNoBlob) {
			return nil
		}
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("storage: %w", err)
	}
	cmd := []string{"init"}
	if there {
		cmd = []string{"unlock"}
	}
	_, err = b.run(ctx, incRun{args: cmd})
	return nil, err
}

type IncSiteParams struct {
	IncRepo
	BackupSiteParams
	Excludes []string `json:"excludes,omitempty"`
}

func handleIncSite(ctx context.Context, params json.RawMessage) (any, error) {
	var p IncSiteParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	base, err := siteDir(p.Owner, p.Domain)
	if err != nil {
		return nil, err
	}
	folder, err := siteFolder(p.Dir, p.Domain)
	if err != nil {
		return nil, err
	}
	if missing, err := siteThere(base, folder, p.SkipMissing); err != nil {
		return nil, err
	} else if missing {
		return &BackupItem{Missing: true}, nil
	}
	// Seen is the owner's whole folder: its name is root's, and a link put
	// anywhere in it leads out of it to nothing.
	args, err := excludeArgs(p.Excludes)
	if err != nil {
		return nil, err
	}
	return excluded(p.Excludes)(incCopy(ctx, p.IncRepo, "site-"+p.Domain+".tar.gz", incRun{args: append(args, "--", folder), home: WWWRoot + "/" + p.Owner, cwd: base}))
}

func incCopy(ctx context.Context, r IncRepo, name string, run incRun) (any, error) {
	l := incLock(r.Repo)
	l.RLock()
	defer l.RUnlock()
	ctx, done, err := withLink(ctx, r.Target)
	if err != nil {
		return nil, err
	}
	defer done()
	b, err := openInc(ctx, r, bridgeAppend)
	if err != nil {
		return nil, linkErr(ctx, err)
	}
	defer b.close()
	it, err := b.backup(ctx, name, run)
	if err != nil {
		return nil, linkErr(ctx, err)
	}
	return it, nil
}

type IncMailParams struct {
	IncRepo
	Domain string `json:"domain"`
}

func handleIncMail(ctx context.Context, params json.RawMessage) (any, error) {
	var p IncMailParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if !ValidDomain(p.Domain) {
		return nil, errors.New("invalid domain")
	}
	if st, err := os.Lstat(MailRoot + "/" + p.Domain); err != nil || !st.IsDir() {
		if err := os.MkdirAll(MailRoot+"/"+p.Domain, 0o700); err != nil { // no mail yet: an empty copy
			return nil, err
		}
	}
	// tmp holds letters still on their way in.
	return incCopy(ctx, p.IncRepo, "mail-"+p.Domain+".tar.gz", incRun{
		args: []string{"--exclude=tmp", "--exclude=dovecot.index.cache", "--", p.Domain}, home: MailRoot, cwd: MailRoot})
}

type IncDBParams struct {
	IncRepo
	Engine string `json:"engine"`
	Name   string `json:"name"`
}

func dumpName(engine, db string) string {
	if engine == "mysql" {
		return "mysql-" + db + ".sql.gz"
	}
	return "pgsql-" + db + ".dump"
}

// incDumpFile is the dump's name in the repository.
const incDumpFile = "dump"

func handleIncDB(ctx context.Context, params json.RawMessage) (any, error) {
	var p IncDBParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if !ValidEngine(p.Engine) || !ValidDBName(p.Name) {
		return nil, errors.New("invalid database")
	}
	// Not packed: a packed dump is different all through after any change.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	feed := func(w io.Writer) error {
		cmd := exec.CommandContext(ctx, "runuser", "-u", "postgres", "--", "pg_dump", "--format=custom", "--compress=0", "--", p.Name)
		cmd.Dir = "/"
		if p.Engine == "mysql" {
			cmd = mysqlDumper(ctx, p.Name, "--events", "--skip-dump-date")
		}
		var stderr limitedBuffer
		stderr.max = 8 << 10
		cmd.Stdout, cmd.Stderr = w, &stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("dump %s: %v %s", p.Name, err, strings.TrimSpace(stderr.String()))
		}
		return nil
	}
	// The name keeps databases apart: each is compared with its own last copy.
	return incCopy(ctx, p.IncRepo, dumpName(p.Engine, p.Name), incRun{args: []string{"--stdin", "--stdin-filename", incDumpFile}, feed: feed})
}

type IncForgetParams struct {
	IncRepo
	Snaps []string `json:"snaps"`
	// Prune gives back the space; it reads and rewrites, so not every time.
	Prune bool `json:"prune"`
}

func handleIncForget(ctx context.Context, params json.RawMessage) (any, error) {
	var p IncForgetParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	for _, s := range p.Snaps {
		if !incSnapRe.MatchString(s) {
			return nil, errors.New("invalid copy")
		}
	}
	l := incLock(p.Repo)
	l.Lock()
	defer l.Unlock()
	b, err := openInc(ctx, p.IncRepo, bridgeFull)
	if err != nil {
		return nil, err
	}
	defer b.close()
	if _, err := b.run(ctx, incRun{args: []string{"unlock"}}); err != nil {
		return nil, err
	}
	if len(p.Snaps) > 0 {
		// Only those still there: asked again after a failure, some are gone.
		var out bytes.Buffer
		if _, err := b.run(ctx, incRun{args: []string{"snapshots", "--json"}, stdout: &out}); err != nil {
			return nil, err
		}
		var have []struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(out.Bytes(), &have); err != nil {
			return nil, err
		}
		there := map[string]bool{}
		for _, h := range have {
			there[h.ID] = true
		}
		args := []string{"forget"}
		for _, s := range p.Snaps {
			if there[s] {
				args = append(args, s)
			}
		}
		if len(args) > 1 {
			if _, err := b.run(ctx, incRun{args: args}); err != nil {
				return nil, err
			}
		}
	}
	if p.Prune {
		if _, err := b.run(ctx, incRun{args: []string{"prune", "--max-unused", "10%"}}); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

// handleIncDrop removes a repository nothing refers to any more.
func handleIncDrop(ctx context.Context, params json.RawMessage) (any, error) {
	var p IncRepo
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if !ValidIncRepo(p.Repo) {
		return nil, errors.New("invalid repository")
	}
	l := incLock(p.Repo)
	l.Lock()
	defer l.Unlock()
	s, err := openBlobs(ctx, p.Target)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	if err := s.Drop(ctx, p.Repo); err != nil {
		return nil, err
	}
	return nil, os.RemoveAll(resticCache + "/" + p.Repo)
}

type IncCheckParams struct {
	IncRepo
	// Part of Parts of the data is read back whole.
	Part  int `json:"part"`
	Parts int `json:"parts"`
}

// handleIncCheck looks whether the storage still holds everything, and reads
// a part of it back: a damaged file is seen only by reading it.
func handleIncCheck(ctx context.Context, params json.RawMessage) (any, error) {
	var p IncCheckParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if p.Parts < 1 || p.Parts > 256 || p.Part < 1 || p.Part > p.Parts {
		return nil, errors.New("invalid part")
	}
	l := incLock(p.Repo)
	l.RLock()
	defer l.RUnlock()
	b, err := openInc(ctx, p.IncRepo, bridgeRead)
	if err != nil {
		return nil, err
	}
	defer b.close()
	_, err = b.run(ctx, incRun{args: []string{"--no-lock", "check", fmt.Sprintf("--read-data-subset=%d/%d", p.Part, p.Parts)}})
	return nil, err
}

// incRead gives what a copy holds: a tar of the files, or the dump.
func incRead(ctx context.Context, p BackupFileParams, w io.Writer) error {
	if !incSnapRe.MatchString(p.Snap) || !ValidBackupFile(p.File) {
		return errors.New("invalid copy")
	}
	l := incLock(p.Repo)
	l.RLock()
	defer l.RUnlock()
	ctx, done, err := withLink(ctx, p.Target)
	if err != nil {
		return err
	}
	defer done()
	b, err := openInc(ctx, IncRepo{Repo: p.Repo, Target: p.Target, Password: p.Password}, bridgeRead)
	if err != nil {
		return linkErr(ctx, err)
	}
	defer b.close()
	args := []string{"--no-lock", "dump", "--archive", "tar", p.Snap, "/"}
	if incIsDump(p.File) || incIsPulled(p.File) {
		args = []string{"--no-lock", "dump", p.Snap, "/" + incDumpFile}
	}
	res, err := b.run(ctx, incRun{args: args, stdout: w})
	if err == nil && res.code != 0 {
		err = errors.New("restic: " + resticMessage(res.stderr))
	}
	return linkErr(ctx, err)
}

func incIsDump(file string) bool {
	return strings.HasPrefix(file, "mysql-") || strings.HasPrefix(file, "pgsql-")
}

// incIsPulled: from another server, kept as the one stream it came in.
func incIsPulled(file string) bool { return strings.HasPrefix(file, "pull-") }

// incArchive makes a copy into the archive an ordinary one would be.
func incArchive(ctx context.Context, p BackupFileParams) (path string, done func(), err error) {
	dir, err := fetchDir()
	if err != nil {
		return "", nil, err
	}
	done = func() { _ = os.RemoveAll(dir) }
	defer func() {
		if err != nil {
			done()
		}
	}()
	path = dir + "/" + filepath.Base(p.File)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", nil, err
	}
	bw := bufio.NewWriterSize(f, 1<<20)
	if strings.HasSuffix(p.File, ".gz") {
		gz, _ := gzip.NewWriterLevel(bw, gzip.BestSpeed)
		err = incRead(ctx, p, gz)
		if cerr := gz.Close(); err == nil {
			err = cerr
		}
	} else {
		err = incRead(ctx, p, bw)
	}
	if ferr := bw.Flush(); err == nil {
		err = ferr
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return path, done, err
}

// ---- the trial restore

type IncTryParams struct {
	BackupFileParams
	Files  int64  `json:"files"`
	Full   int64  `json:"full"`
	Engine string `json:"engine,omitempty"`
	// Foreign: made by another server. A dump of it is not loaded here.
	Foreign bool `json:"foreign,omitempty"`
}

// IncTryResult: what was proven.
type IncTryResult struct {
	Files  int64 `json:"files,omitempty"`
	Tables int   `json:"tables,omitempty"`
	// ReadOnly: the dump was read whole but not loaded, for want of space.
	ReadOnly bool `json:"read_only,omitempty"`
}

// handleIncTry restores a copy without touching what is live: files are read
// out whole and counted, a dump is loaded into a database made for it.
func handleIncTry(ctx context.Context, params json.RawMessage) (any, error) {
	var p IncTryParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if incIsPulled(p.File) || p.Foreign && incIsDump(p.File) {
		return incTryPulled(ctx, p)
	}
	if incIsDump(p.File) {
		return incTryDB(ctx, p)
	}
	pr, pw := io.Pipe()
	var files, size int64
	counted := make(chan error, 1)
	go func() {
		err := func() error {
			tr := tar.NewReader(bufio.NewReaderSize(pr, 1<<20))
			for {
				h, err := tr.Next()
				if err == io.EOF {
					_, err = io.Copy(io.Discard, pr)
					return err
				}
				if err != nil {
					return err
				}
				if h.Typeflag == tar.TypeReg { // restic counts these alone
					files++
					n, err := io.Copy(io.Discard, tr)
					if err != nil {
						return err
					}
					size += n
				}
			}
		}()
		pr.CloseWithError(err)
		counted <- err
	}()
	err := incRead(ctx, p.BackupFileParams, pw)
	pw.CloseWithError(err)
	cerr := <-counted
	if err == nil {
		err = cerr
	}
	if err != nil {
		return nil, err
	}
	if files != p.Files || size != p.Full {
		return nil, fmt.Errorf("the copy holds %d files of %d bytes, it was made with %d of %d", files, size, p.Files, p.Full)
	}
	return IncTryResult{Files: files}, nil
}

// incTryPulled reads a copy of another server to its end. A dump of it is
// not loaded here: it names its own database, which this server may have too,
// and what a broken into server gave is not to be run.
func incTryPulled(ctx context.Context, p IncTryParams) (any, error) {
	pr, pw := io.Pipe()
	res := IncTryResult{ReadOnly: true}
	looked := make(chan error, 1)
	go func() {
		err := res.look(p.File, pr)
		pr.CloseWithError(err)
		looked <- err
	}()
	var n atomic.Int64
	err := incRead(ctx, p.BackupFileParams, countWriter{pw, &n})
	pw.CloseWithError(err)
	lerr := <-looked
	if err == nil {
		err = lerr
	}
	if lerr != nil && errors.Is(err, io.ErrClosedPipe) {
		err = lerr
	}
	if err != nil {
		return nil, err
	}
	if n.Load() != p.Full {
		return nil, fmt.Errorf("the copy holds %d bytes, it was made with %d", n.Load(), p.Full)
	}
	return res, nil
}

func (res *IncTryResult) look(file string, r io.Reader) error {
	file = strings.TrimPrefix(file, "pull-")
	switch {
	case strings.HasPrefix(file, "mysql-"):
		var sc dumpScan
		if err := sc.copy(io.Discard, r); err != nil {
			return err
		}
		res.Tables = sc.tables
		return sc.whole()
	case strings.HasPrefix(file, "pgsql-"):
		head := make([]byte, 5)
		if _, err := io.ReadFull(r, head); err != nil || string(head) != "PGDMP" {
			return errors.New("the copy is not a dump")
		}
	default:
		br := bufio.NewReaderSize(r, 1<<20)
		for tr := tar.NewReader(br); ; {
			h, err := tr.Next()
			if err == io.EOF {
				r = br
				break
			}
			if err != nil {
				return err
			}
			if h.Typeflag == tar.TypeReg {
				res.Files++
			}
		}
	}
	_, err := io.Copy(io.Discard, r)
	return err
}

const incTryPrefix = "sova_try_"

func incTryDB(ctx context.Context, p IncTryParams) (any, error) {
	if !ValidEngine(p.Engine) || p.Engine == "mysql" != strings.HasPrefix(p.File, "mysql-") {
		return nil, errors.New("invalid database")
	}
	name := strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(p.File, "mysql-"), "pgsql-"), ".sql.gz"), ".dump")
	if !ValidDBName(name) {
		return nil, errors.New("invalid database")
	}
	path, done, err := incArchive(ctx, p.BackupFileParams)
	if err != nil {
		return nil, err
	}
	defer done()
	var id [6]byte
	_, _ = rand.Read(id[:])
	tmp := incTryPrefix + hex.EncodeToString(id[:])
	data := "/var/lib/mysql"
	if p.Engine == "pgsql" {
		data = "/var/lib/postgresql"
	}
	// Indexes take about as much as the data; the server keeps a reserve.
	load := diskFree(data) > 3*p.Full+(2<<30)
	res := IncTryResult{ReadOnly: !load}
	bg := context.WithoutCancel(ctx)
	if p.Engine == "mysql" {
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		gz, err := gzip.NewReader(bufio.NewReaderSize(f, 1<<20))
		if err != nil {
			return nil, err
		}
		var sc dumpScan
		if !load {
			if err := sc.copy(io.Discard, gz); err != nil {
				return nil, err
			}
			res.Tables = sc.tables
			return res, sc.whole()
		}
		cmd, safe := mysqlLoader(ctx, tmp)
		if !safe {
			return nil, errors.New("this MariaDB client cannot restore safely (no --sandbox): update MariaDB")
		}
		if _, err := mysqlExec(ctx, "CREATE DATABASE `"+tmp+"` CHARACTER SET utf8mb4;\n"); err != nil {
			return nil, err
		}
		defer func() { _, _ = mysqlExec(bg, "DROP DATABASE IF EXISTS `"+tmp+"`;\n") }()
		in, err := cmd.StdinPipe()
		if err != nil {
			return nil, err
		}
		out := &limitedBuffer{max: 8 << 10}
		cmd.Stdout, cmd.Stderr = out, out
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		cerr := sc.copy(in, gz)
		_ = in.Close()
		if err := cmd.Wait(); err != nil {
			return nil, fmt.Errorf("the dump does not load: %s", strings.TrimSpace(out.String()))
		}
		if cerr != nil {
			return nil, cerr
		}
		if err := sc.whole(); err != nil {
			return nil, err
		}
		got, err := mysqlExec(ctx, "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = '"+tmp+"' AND table_type LIKE '%BASE TABLE';\n")
		if err != nil {
			return nil, err
		}
		res.Tables, _ = strconv.Atoi(strings.TrimSpace(got))
		if res.Tables != sc.tables {
			return nil, fmt.Errorf("%d tables came back of %d in the copy", res.Tables, sc.tables)
		}
		return res, nil
	}
	list, err := pgRestoreFrom(ctx, path, "--list")
	if err != nil {
		return nil, fmt.Errorf("the dump cannot be read: %w", err)
	}
	want := 0
	for _, l := range strings.Split(list, "\n") {
		if f := strings.Fields(l); len(f) > 4 && !strings.HasPrefix(l, ";") && f[3] == "TABLE" && f[4] != "DATA" && f[4] != "ATTACH" {
			want++
		}
	}
	res.Tables = want
	if !load {
		return res, nil
	}
	out, err := pgExec(ctx, fmt.Sprintf("SELECT pg_catalog.pg_get_userbyid(datdba) FROM pg_database WHERE datname = %s;\n", pgLit(name)))
	owner := strings.TrimSpace(out)
	if err != nil {
		return nil, err
	}
	if owner == "" {
		owner = "postgres" // the database is gone since
	}
	if _, err := pgExec(ctx, "CREATE DATABASE "+pgIdent(tmp)+" OWNER "+pgIdent(owner)+" TEMPLATE template0;\n"); err != nil {
		return nil, err
	}
	defer func() { _, _ = pgExec(bg, "DROP DATABASE IF EXISTS "+pgIdent(tmp)+";\n") }()
	args := []string{"--exit-on-error", "--no-owner", "--dbname", tmp}
	if owner != "postgres" {
		args = append(args, "--role", owner)
	}
	if _, err := pgRestoreFrom(ctx, path, args...); err != nil {
		return nil, fmt.Errorf("the dump does not load: %w", err)
	}
	got, err := pgExecIn(ctx, tmp, "SELECT COUNT(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relkind IN ('r', 'p') AND n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname NOT LIKE 'pg_toast%' AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.objid = c.oid AND d.deptype = 'e');\n")
	if err != nil {
		return nil, err
	}
	if n, _ := strconv.Atoi(strings.TrimSpace(got)); n != want {
		return nil, fmt.Errorf("%d tables came back of %d in the copy", n, want)
	}
	return res, nil
}

func pgRestoreFrom(ctx context.Context, path string, args ...string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	cmd := exec.CommandContext(ctx, "runuser", append([]string{"-u", "postgres", "--", "pg_restore"}, args...)...)
	cmd.Dir = "/"
	cmd.Stdin = f
	var out bytes.Buffer
	stderr := &limitedBuffer{max: 8 << 10}
	cmd.Stdout, cmd.Stderr = &out, stderr
	if err := cmd.Run(); err != nil {
		return "", errors.New(strings.TrimSpace(stderr.String()))
	}
	return out.String(), nil
}

// dumpScan passes a MySQL dump on, counting its tables. Its events are left
// out: they would start to run in the database made for the trial.
type dumpScan struct {
	tables int
	ended  bool
}

func (d *dumpScan) copy(w io.Writer, r io.Reader) error {
	br := bufio.NewReaderSize(r, 1<<20)
	start, skip := true, false
	for {
		l, err := br.ReadSlice('\n')
		if start && len(l) > 0 {
			switch {
			case bytes.HasPrefix(l, []byte("CREATE TABLE `")):
				d.tables++
			case bytes.HasPrefix(l, []byte("-- Dumping events for database")):
				skip = true
			case bytes.HasPrefix(l, []byte("-- Dumping routines for database")), bytes.HasPrefix(l, []byte("-- Final view structure")), bytes.HasPrefix(l, []byte("/*!40103 SET TIME_ZONE=@OLD_TIME_ZONE")):
				skip = false
			case bytes.HasPrefix(l, []byte("-- Dump completed")):
				d.ended = true
			}
		}
		if !skip && len(l) > 0 {
			if _, werr := w.Write(l); werr != nil {
				return werr
			}
		}
		start = err == nil
		switch {
		case err == io.EOF:
			return nil
		case err != nil && !errors.Is(err, bufio.ErrBufferFull):
			return err
		}
	}
}

func (d *dumpScan) whole() error {
	if !d.ended {
		return errors.New("the dump in the copy has no end")
	}
	return nil
}
