package agent

import (
	"archive/zip"
	"bufio"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"sova/internal/fsop"
)

// Importing an SQL dump a user brings. Unlike an archive of our own backups
// the file is foreign, so it is never read by the superuser: a throw-away
// account with rights on that one database loads it, in the client's sandbox
// and under a uid that owns nothing. The dump streams from the file through
// the filter (dbimport_sql.go) into the client, so its size does not matter.
//
// The database is left either with the dump in it or as it was before:
// PostgreSQL loads in one transaction, MySQL gets a dump of the database
// first and is put back from it.

// ImportRoot holds uploaded dumps and, during an import, what is needed to
// undo it: one folder per token.
var ImportRoot = "/var/lib/sova-agent/imports"

const (
	// importUID runs the clients. Nothing else has it; no account is needed.
	importUID      = 65530
	importUserPre  = "sova_imp_"
	importKeep     = 24 * time.Hour // an upload nobody imported
	importFreeRoom = 512 << 20      // always left on the disk
	ImportChunkMax = 64 << 20
)

var (
	importTokenRe = regexp.MustCompile(`^[0-9]{1,18}-[0-9]{1,18}-[a-f0-9]{24}$`)
	importRunRe   = regexp.MustCompile(`^[a-f0-9]{12}$`)
)

func ValidImportToken(t string) bool { return importTokenRe.MatchString(t) }

var (
	errNoRoom       = errors.New("not enough free disk space for this import")
	errOverPlan     = errors.New("the dump is larger than the plan's free disk space")
	errImportCancel = errors.New("the import was cancelled")
	errBadArchive   = errors.New("the archive is damaged")
	errPacking      = errors.New("this compression is not supported: use gzip, bzip2 or zip")
	errManyFiles    = errors.New("the zip must hold exactly one SQL file")
	errFileArchive  = errors.New("this is an archive of files, not an SQL dump")
	errPgForMy      = errors.New("this is a PostgreSQL dump, the database is MySQL")
	errMyForPg      = errors.New("this is a MySQL dump, the database is PostgreSQL")
	errShortUpload  = errors.New("the file is not uploaded whole")
)

// ErrStopping: the agent is being restarted; ask again and the import is
// taken up, after undoing what was cut off.
var ErrStopping = errors.New("the agent is stopping")

// ImportErrorCode names the failures the panel explains in the user's
// language; "" for the rest, which are told as the server put them.
func ImportErrorCode(msg string) string {
	for code, e := range map[string]error{
		"room": errNoRoom, "plan": errOverPlan, "cancel": errImportCancel, "damaged": errBadArchive,
		"packing": errPacking, "files": errManyFiles, "archive": errFileArchive, "pg_for_my": errPgForMy,
		"my_for_pg": errMyForPg, "short": errShortUpload, "many_dbs": errManyDBs, "cut": errCutDump,
		"utf16": errUTF16Dump, "not_sql": errNotSQLDump,
	} {
		if strings.Contains(msg, e.Error()) {
			return code
		}
	}
	if strings.Contains(msg, "already exists") {
		return "exists"
	}
	return ""
}

// ---------------------------------------------------------------- uploads

type DBImportChunkParams struct {
	Token  string `json:"token"`
	Size   int64  `json:"size"` // of the whole file
	Offset int64  `json:"offset"`
	Length int64  `json:"length"`
}

func importDir(token string) string     { return filepath.Join(ImportRoot, token) }
func importUpload(token string) string  { return filepath.Join(importDir(token), "upload") }
func importBefore(token string) string  { return filepath.Join(importDir(token), "before.sql.gz") }
func importPending(token string) string { return filepath.Join(importDir(token), "pending.json") }

func diskFree(dir string) int64 {
	var st syscall.Statfs_t
	if syscall.Statfs(dir, &st) != nil {
		return 0
	}
	return int64(st.Bavail) * int64(st.Bsize)
}

// handleDBImportBegin makes room for an upload and sweeps old ones out.
func handleDBImportBegin(_ context.Context, params json.RawMessage) (any, error) {
	var p DBImportChunkParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if !ValidImportToken(p.Token) || p.Size <= 0 {
		return nil, errors.New("invalid upload")
	}
	if err := os.MkdirAll(ImportRoot, 0o700); err != nil {
		return nil, err
	}
	// One unfinished upload per user and database is enough.
	mine := p.Token[:strings.LastIndexByte(p.Token, '-')+1]
	list, _ := os.ReadDir(ImportRoot)
	for _, e := range list {
		if strings.HasPrefix(e.Name(), mine) {
			dropImport(e.Name())
		}
	}
	sweepImports()
	if p.Size > diskFree(ImportRoot)-importFreeRoom {
		return nil, errNoRoom
	}
	return nil, os.Mkdir(importDir(p.Token), 0o700)
}

// sweepImports removes uploads nobody came back for.
func sweepImports() {
	list, _ := os.ReadDir(ImportRoot)
	for _, e := range list {
		newest := time.Time{}
		for _, f := range []string{importDir(e.Name()), importUpload(e.Name())} {
			if st, err := os.Stat(f); err == nil && st.ModTime().After(newest) {
				newest = st.ModTime()
			}
		}
		if time.Since(newest) > importKeep {
			dropImport(e.Name())
		}
	}
}

// dropImport deletes a token's files, but never those of an import that is
// running or was cut off and has yet to be undone.
func dropImport(token string) {
	if !ValidImportToken(token) || importRunning(token) {
		return
	}
	if _, err := os.Stat(importPending(token)); err == nil {
		return
	}
	_ = os.RemoveAll(importDir(token))
}

var importLocks sync.Map // token -> *sync.Mutex: one piece at a time

// streamDBImportChunk adds a piece of an upload at its offset. What arrived
// of a broken-off piece is kept: the sender asks how far it got and goes on.
func streamDBImportChunk(_ context.Context, params json.RawMessage, in io.Reader, out io.Writer) error {
	err := importChunk(params, in)
	writeResponse(out, nil, err)
	return err
}

func importChunk(params json.RawMessage, in io.Reader) error {
	var p DBImportChunkParams
	if err := decode(params, &p); err != nil {
		return err
	}
	if !ValidImportToken(p.Token) || p.Offset < 0 || p.Length <= 0 || p.Length > ImportChunkMax || p.Offset > p.Size-p.Length {
		return errors.New("invalid upload")
	}
	l, _ := importLocks.LoadOrStore(p.Token, &sync.Mutex{})
	mu := l.(*sync.Mutex)
	if !mu.TryLock() {
		return errors.New("another piece is being written")
	}
	defer mu.Unlock()
	if importRunning(p.Token) {
		return errors.New("the import has started")
	}
	f, err := os.OpenFile(importUpload(p.Token), os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return errors.New("no such upload")
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Size() < p.Offset {
		return errors.New("a piece is missing before this one")
	}
	if p.Length > diskFree(ImportRoot)-importFreeRoom {
		return errNoRoom
	}
	if err := f.Truncate(p.Offset); err != nil {
		return err
	}
	if _, err := f.Seek(p.Offset, io.SeekStart); err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(in, p.Length))
	if err == nil && n < p.Length {
		err = errShortUpload
	}
	return err
}

// ---------------------------------------------------------------- the job

type DBImportParams struct {
	Engine string `json:"engine"`
	Name   string `json:"name"`
	// Users of the database; the first becomes the owner of what is made.
	Users []string `json:"users"`
	Token string   `json:"token"`
	Run   string   `json:"run"` // one start of an import: asking again joins it
	// The dump: an upload of Size bytes, or a file of a site owner.
	Size  int64  `json:"size,omitempty"`
	Owner string `json:"owner,omitempty"`
	Path  string `json:"path,omitempty"`
	Empty bool   `json:"empty"` // clear the database first
	// MaxBytes the unpacked dump may have (the plan's room), 0: any.
	MaxBytes int64 `json:"max_bytes,omitempty"`
}

func (p *DBImportParams) check() error {
	if !ValidEngine(p.Engine) || !ValidDBName(p.Name) {
		return errors.New("invalid database")
	}
	if len(p.Users) == 0 {
		return errors.New("the database has no user")
	}
	for _, u := range p.Users {
		if !ValidDBUser(u) {
			return errors.New("invalid user name")
		}
	}
	if !ValidImportToken(p.Token) || !importRunRe.MatchString(p.Run) {
		return errors.New("invalid import")
	}
	return nil
}

// DBImportState is what the page shows while an import goes on.
type DBImportState struct {
	Received int64  `json:"received"` // of an upload
	Phase    string `json:"phase"`    // check | save | load | finish | undo, "" when nothing runs
	Done     int64  `json:"done"`
	Total    int64  `json:"total"`
}

type importJob struct {
	p           DBImportParams
	cancel      context.CancelFunc
	cancelled   atomic.Bool
	phase       atomic.Value
	done, total atomic.Int64
	end         chan struct{}
	ended       time.Time
	err         error
}

func (j *importJob) step(phase string, total int64) {
	j.done.Store(0)
	j.total.Store(total)
	j.phase.Store(phase)
}

var imports = struct {
	sync.Mutex
	jobs map[string]*importJob // by token
	// one at a time: server-wide settings are raised meanwhile
	turn sync.Mutex
}{jobs: map[string]*importJob{}}

func importRunning(token string) bool {
	imports.Lock()
	defer imports.Unlock()
	j := imports.jobs[token]
	return j != nil && j.ended.IsZero()
}

// handleDBImport runs an import and answers when it has ended. The panel may
// go away meanwhile: the import goes on, and the same question asked again
// waits for it or gets its result.
func handleDBImport(ctx context.Context, params json.RawMessage) (any, error) {
	var p DBImportParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if err := p.check(); err != nil {
		return nil, err
	}
	imports.Lock()
	for t, j := range imports.jobs {
		if !j.ended.IsZero() && time.Since(j.ended) > importKeep {
			delete(imports.jobs, t)
		}
	}
	j := imports.jobs[p.Token]
	if j == nil || j.p.Run != p.Run {
		if j != nil && j.ended.IsZero() {
			imports.Unlock()
			return nil, errors.New("an import of this file is already running")
		}
		jctx, cancel := context.WithCancel(ctx)
		j = &importJob{p: p, cancel: cancel, end: make(chan struct{})}
		j.step("check", 0)
		imports.jobs[p.Token] = j
		go func() {
			defer cancel()
			imports.turn.Lock()
			err := j.run(ctx, jctx)
			imports.turn.Unlock()
			if ctx.Err() != nil {
				err = ErrStopping
			}
			imports.Lock()
			j.err, j.ended = err, time.Now()
			imports.Unlock()
			if err == nil {
				dropImport(p.Token) // a failed one may be tried again
			}
			close(j.end)
		}()
	}
	imports.Unlock()
	select {
	case <-j.end:
		return nil, j.err
	case <-ctx.Done():
		return nil, ErrStopping
	}
}

type DBImportStatusParams struct {
	Token string `json:"token"`
}

func handleDBImportStatus(_ context.Context, params json.RawMessage) (any, error) {
	var p DBImportStatusParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if !ValidImportToken(p.Token) {
		return nil, errors.New("invalid import")
	}
	var st DBImportState
	if fi, err := os.Stat(importUpload(p.Token)); err == nil {
		st.Received = fi.Size()
	}
	imports.Lock()
	defer imports.Unlock()
	if j := imports.jobs[p.Token]; j != nil && j.ended.IsZero() {
		st.Phase, _ = j.phase.Load().(string)
		st.Done, st.Total = j.done.Load(), j.total.Load()
	}
	return st, nil
}

func handleDBImportCancel(_ context.Context, params json.RawMessage) (any, error) {
	var p DBImportStatusParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	imports.Lock()
	defer imports.Unlock()
	if j := imports.jobs[p.Token]; j != nil && j.ended.IsZero() {
		j.cancelled.Store(true)
		j.cancel()
	}
	return nil, nil
}

// run does the work. base lives as long as the agent, ctx until a cancel.
func (j *importJob) run(base, ctx context.Context) error {
	p := j.p
	if err := os.MkdirAll(importDir(p.Token), 0o700); err != nil {
		return err
	}
	// A run the agent did not live to finish left the database half loaded.
	if _, err := os.Stat(importPending(p.Token)); err == nil {
		if err := j.undo(base); err != nil {
			return err
		}
	}
	if ok, err := dbExists(ctx, p.Engine, p.Name); err != nil {
		return err
	} else if !ok {
		return errors.New("the database does not exist")
	}
	src, err := j.inspect(ctx)
	if err == nil {
		if p.Engine == "mysql" {
			err = j.mysql(base, ctx, src)
		} else {
			err = j.pgsql(ctx, src)
		}
	}
	if err != nil && j.cancelled.Load() && !errors.Is(err, errUndo) {
		return errImportCancel
	}
	return err
}

// ---------------------------------------------------------------- the dump

type dumpSource struct {
	open   func(ctx context.Context) (io.ReadCloser, error) // unpacked
	size   int64                                            // unpacked
	custom bool                                             // pg_dump's own format
}

// cmdReader reads a command's output; its failure is the read's failure.
func cmdReader(cmd *exec.Cmd) io.ReadCloser {
	pr, pw := io.Pipe()
	stderr := &limitedBuffer{max: 16 << 10}
	cmd.Stdout, cmd.Stderr = pw, stderr
	go func() {
		err := cmd.Run()
		if err != nil {
			if msg := strings.TrimSpace(stderr.String()); msg != "" {
				err = errors.New(msg)
			}
		}
		pw.CloseWithError(err) // nil: the end of the file
	}()
	return pr
}

// raw opens the file as it is.
func (j *importJob) raw(ctx context.Context) (io.ReadCloser, int64, error) {
	p := j.p
	if p.Owner == "" {
		f, err := os.Open(importUpload(p.Token))
		if err != nil {
			return nil, 0, errShortUpload
		}
		st, err := f.Stat()
		if err == nil && st.Size() != p.Size {
			err = errShortUpload
		}
		if err != nil {
			f.Close()
			return nil, 0, err
		}
		return f, st.Size(), nil
	}
	// With the owner's own rights, inside the owner's folder.
	st, err := handleFS(ctx, mustJSON(FSParams{Owner: p.Owner, Op: fsop.Op{Op: "stat", Path: p.Path}}))
	if err != nil {
		return nil, 0, err
	}
	var e fsop.Entry
	if err := json.Unmarshal(st.(json.RawMessage), &e); err != nil || e.Type != "file" {
		return nil, 0, errors.New("not a regular file")
	}
	cmd, err := fsCommand(ctx, FSParams{Owner: p.Owner, Op: fsop.Op{Op: "download", Path: p.Path}})
	if err != nil {
		return nil, 0, err
	}
	return cmdReader(cmd), e.Size, nil
}

type readCloser struct {
	io.Reader
	close func()
}

func (r readCloser) Close() error { r.close(); return nil }

// unpack opens the file and takes one layer of compression off.
func (j *importJob) unpack(ctx context.Context) (r io.ReadCloser, size int64, packed bool, err error) {
	ctx, cancel := context.WithCancel(ctx)
	f, size, err := j.raw(ctx)
	if err != nil {
		cancel()
		return nil, 0, false, err
	}
	shut := func() { cancel(); f.Close() }
	br := bufio.NewReaderSize(f, sqlWindow)
	head, _ := br.Peek(6)
	var in io.Reader = br
	switch h := string(head); {
	case strings.HasPrefix(h, "\x1f\x8b"):
		if in, err = gzip.NewReader(br); err != nil {
			err = errBadArchive
		}
		packed = true
	case strings.HasPrefix(h, "BZh"):
		in, packed = bzip2.NewReader(br), true
	case strings.HasPrefix(h, "PK\x03\x04"):
		shut()
		r, size, err = j.unzip(ctx)
		return r, size, true, err
	case strings.HasPrefix(h, "\xfd7zXZ"), strings.HasPrefix(h, "\x28\xb5\x2f\xfd"), strings.HasPrefix(h, "7z\xbc\xaf"), strings.HasPrefix(h, "Rar!"):
		err = errPacking
	}
	if err != nil {
		shut()
		return nil, 0, false, err
	}
	return readCloser{in, shut}, size, packed, nil
}

// unzip needs to seek: a file of an owner is copied to our folder first.
func (j *importJob) unzip(context.Context) (io.ReadCloser, int64, error) {
	name := importUpload(j.p.Token)
	if j.p.Owner != "" {
		name = filepath.Join(importDir(j.p.Token), "copy.zip")
		if _, err := os.Stat(name); err != nil {
			if err := j.copyZip(name); err != nil {
				return nil, 0, err
			}
		}
	}
	z, err := zip.OpenReader(name)
	if err != nil {
		return nil, 0, errBadArchive
	}
	var one *zip.File
	for _, f := range z.File {
		if f.FileInfo().IsDir() || strings.HasPrefix(f.Name, "__MACOSX/") {
			continue
		}
		if one != nil {
			z.Close()
			return nil, 0, errManyFiles
		}
		one = f
	}
	if one == nil {
		z.Close()
		return nil, 0, errManyFiles
	}
	r, err := one.Open()
	if err != nil {
		z.Close()
		return nil, 0, errBadArchive
	}
	return readCloser{r, func() { r.Close(); z.Close() }}, int64(one.UncompressedSize64), nil
}

func (j *importJob) copyZip(name string) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f, size, err := j.raw(ctx)
	if err != nil {
		return err
	}
	defer f.Close()
	if size > diskFree(ImportRoot)-importFreeRoom {
		return errNoRoom
	}
	tmp, err := os.OpenFile(name+".tmp", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(tmp, io.LimitReader(f, size+1))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(name+".tmp", name)
}

// counted reports how much was read, and stops at a cancel.
type counted struct {
	r   io.Reader
	n   *atomic.Int64
	ctx context.Context
}

func (c counted) Read(b []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := c.r.Read(b)
	c.n.Add(int64(n))
	return n, err
}

func dbDataDir(engine string) string {
	if engine == "pgsql" {
		return "/var/lib/postgresql"
	}
	return "/var/lib/mysql"
}

// inspect tells what the file is and, if it is packed, reads it through once:
// a damaged archive or one too large is refused before the database changes.
func (j *importJob) inspect(ctx context.Context) (*dumpSource, error) {
	r, size, packed, err := j.unpack(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { r.Close() }()
	src := &dumpSource{size: size, open: func(ctx context.Context) (io.ReadCloser, error) {
		r, _, _, err := j.unpack(ctx)
		return r, err
	}}
	br := bufio.NewReaderSize(r, 64<<10)
	head, err := br.Peek(4096)
	if err != nil && err != io.EOF {
		if packed {
			return nil, errBadArchive
		}
		return nil, err
	}
	src.custom = bytes.HasPrefix(head, []byte("PGDMP"))
	switch {
	case len(head) > 262 && string(head[257:262]) == "ustar":
		return nil, errFileArchive
	case src.custom && j.p.Engine == "mysql", j.p.Engine == "mysql" && bytes.Contains(head, []byte("-- PostgreSQL database dump")):
		return nil, errPgForMy
	case j.p.Engine == "pgsql" && (bytes.Contains(head, []byte("-- MySQL dump")) || bytes.Contains(head, []byte("-- MariaDB dump")) || bytes.Contains(head, []byte("-- phpMyAdmin SQL Dump"))):
		return nil, errMyForPg
	}
	room := diskFree(dbDataDir(j.p.Engine)) - importFreeRoom
	limit := func(n int64) error {
		if j.p.MaxBytes > 0 && n > j.p.MaxBytes {
			return errOverPlan
		}
		if n > room {
			return errNoRoom
		}
		return nil
	}
	if packed {
		j.step("check", 0)
		in := counted{br, &j.done, ctx}
		n := int64(0)
		for {
			m, err := io.CopyN(io.Discard, in, 16<<20)
			n += m
			if lerr := limit(n); lerr != nil {
				return nil, lerr
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				return nil, errBadArchive
			}
		}
		src.size = n
	}
	return src, limit(src.size)
}

// load streams the dump through its filter into a client. The client must
// not take a source that broke off for the end of the dump, or PostgreSQL
// would commit a part of it: on any failure it is killed, not closed.
func (j *importJob) load(ctx context.Context, src *dumpSource, client func(context.Context) *exec.Cmd, filter func(io.Reader, io.Writer) error, title string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	r, err := src.open(ctx)
	if err != nil {
		return err
	}
	defer r.Close()
	j.step("load", src.size)
	var in io.Reader = counted{r, &j.done, ctx}
	if src.custom {
		// Into plain SQL, so it meets the same filter and the same client.
		cmd := asImporter(exec.CommandContext(ctx, "pg_restore", "--no-owner", "--no-privileges", "--file=-"))
		cmd.Stdin = in
		cmd.WaitDelay = 5 * time.Second
		pr := cmdReader(cmd)
		defer pr.Close()
		in = pr
	}
	cmd := client(ctx)
	stderr := &tailBuffer{max: 4 << 10}
	cmd.Stderr = stderr
	w, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	out := &failWriter{w: w}
	ferr := filter(in, out)
	if ferr != nil && out.err == nil {
		cancel()
		_ = cmd.Wait()
		return ferr
	}
	_ = w.Close()
	if err := cmd.Wait(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		msg := clientError(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("%s: %s", title, msg)
	}
	return ferr
}

// clientError finds the error in the end of what a client says: MariaDB's
// repeats the whole failed statement, which may be megabytes, before it.
func clientError(text string) string {
	if i := strings.LastIndex("\n"+text, "\nERROR "); i >= 0 {
		text = text[i:]
	}
	text = strings.TrimSpace(strings.ToValidUTF8(text, "?"))
	if len(text) > 1500 {
		text = strings.ToValidUTF8(text[:1500], "") + "…"
	}
	return text
}

// failWriter remembers that the client stopped reading: its own error says why.
type failWriter struct {
	w   io.Writer
	err error
}

func (f *failWriter) Write(b []byte) (int, error) {
	n, err := f.w.Write(b)
	if err != nil {
		f.err = err
	}
	return n, err
}

// asImporter takes everything from a command: root's rights, the agent's
// environment and the files it could reach.
func asImporter(cmd *exec.Cmd, env ...string) *exec.Cmd {
	cmd.Env = append([]string{"PATH=/usr/bin:/bin", "LC_ALL=C.UTF-8", "HOME=/nonexistent"}, env...)
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential: &syscall.Credential{Uid: importUID, Gid: importUID, Groups: []uint32{}},
	}
	return cmd
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// ---------------------------------------------------------------- MySQL

// importPendingInfo: what to undo if the agent dies during the import.
type importPendingInfo struct {
	Name     string `json:"name"`
	HadData  bool   `json:"had_data"` // before.sql.gz holds it
	TempUser string `json:"temp_user"`
}

var errUndo = errors.New("the database could not be put back")

func (j *importJob) mysql(base, ctx context.Context, src *dumpSource) (err error) {
	p := j.p
	if !isMySQL() && !mariadbSandbox(ctx) {
		return errors.New("this MariaDB client cannot import safely (no --sandbox): update MariaDB")
	}
	info := importPendingInfo{Name: p.Name, TempUser: importUserPre + p.Run}
	n, err := mysqlExec(ctx, fmt.Sprintf("SELECT (SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA = '%[1]s') + (SELECT COUNT(*) FROM information_schema.ROUTINES WHERE ROUTINE_SCHEMA = '%[1]s') + (SELECT COUNT(*) FROM information_schema.EVENTS WHERE EVENT_SCHEMA = '%[1]s');\n", p.Name))
	if err != nil {
		return err
	}
	if info.HadData = strings.TrimSpace(n) != "0"; info.HadData {
		if err := j.saveBefore(ctx); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	b, _ := json.Marshal(info)
	if err := writeSynced(importPending(p.Token), b); err != nil {
		return err
	}
	defer func() {
		if base.Err() != nil {
			return // the agent is stopping: the next start undoes it
		}
		if err != nil {
			if uerr := j.undo(base); uerr != nil {
				err = fmt.Errorf("%w (%v)", uerr, err)
			}
		}
	}()

	if p.Empty && info.HadData {
		if err := recreateMySQL(ctx, p.Name); err != nil {
			return err
		}
	}
	lower, err := raiseMySQLLimits(ctx)
	if err != nil {
		return err
	}
	defer lower()
	pass := "Aa1!" + randomHex(16)
	gn, err := grantName(ctx, p.Name)
	if err != nil {
		return err
	}
	tmp := "'" + info.TempUser + "'@'localhost'"
	out, err := mysqlExec(ctx, fmt.Sprintf("DROP USER IF EXISTS %[1]s;\nCREATE USER %[1]s IDENTIFIED BY %[2]s;\nGRANT ALL PRIVILEGES ON `%[3]s`.* TO %[1]s;\nSELECT @@socket;\nSELECT COLLATION_NAME FROM information_schema.COLLATIONS WHERE COLLATION_NAME LIKE '%%0900%%' OR COLLATION_NAME LIKE '%%uca1400%%';\n", tmp, myLit(pass), gn))
	if err != nil {
		return err
	}
	socket, colls, _ := strings.Cut(out, "\n")
	client := func(ctx context.Context) *exec.Cmd {
		tool, args := "mariadb", []string{"--no-defaults", "--protocol=socket", "--socket=" + socket, "--user=" + info.TempUser,
			"--default-character-set=utf8mb4", "--binary-mode", "--local-infile=0", "--max-allowed-packet=1G", "--init-command=SET autocommit=0"}
		if isMySQL() {
			tool = "mysql"
		} else {
			args = append(args, "--sandbox")
		}
		return asImporter(exec.CommandContext(ctx, tool, append(args, "--", p.Name)...), "MYSQL_PWD="+pass)
	}
	filter := func(in io.Reader, out io.Writer) error {
		return filterMySQL(in, out, strings.Contains(colls, "0900"), strings.Contains(colls, "uca1400"))
	}
	if err := j.load(ctx, src, client, filter, mysqlTitle()); err != nil {
		return err
	}
	j.step("finish", 0)
	if err := giveDefiners(ctx, p.Name, info.TempUser, "localhost", p.Users[0]); err != nil {
		return err
	}
	if _, err := mysqlExec(ctx, "DROP USER IF EXISTS "+tmp+";\n"); err != nil {
		return err
	}
	return j.settled()
}

// settled: there is nothing to undo any more.
func (j *importJob) settled() error {
	if err := os.Remove(importPending(j.p.Token)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_ = os.Remove(importBefore(j.p.Token))
	return nil
}

func writeSynced(name string, b []byte) error {
	f, err := os.OpenFile(name+".tmp", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if serr := f.Sync(); err == nil {
		err = serr
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(name+".tmp", name)
}

// saveBefore dumps the database as it is.
func (j *importJob) saveBefore(ctx context.Context) error {
	out, err := mysqlExec(ctx, fmt.Sprintf("SELECT COALESCE(SUM(data_length), 0) FROM information_schema.tables WHERE table_schema = '%s';\n", j.p.Name))
	if err != nil {
		return err
	}
	size, _ := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	// Packed it takes less; half is the cautious guess.
	if size/2 > diskFree(ImportRoot)-importFreeRoom {
		return errNoRoom
	}
	j.step("save", size)
	f, err := os.OpenFile(importBefore(j.p.Token), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, _ := gzip.NewWriterLevel(f, gzip.BestSpeed)
	dump := mysqlDumper(ctx, j.p.Name, "--events")
	stderr := &limitedBuffer{max: 16 << 10}
	dump.Stderr = stderr
	dump.Stdout = countWriter{gz, &j.done}
	if err := dump.Run(); err != nil {
		return fmt.Errorf("save the database first: %v: %s", err, strings.TrimSpace(stderr.String()))
	}
	if err := gz.Close(); err != nil {
		return err
	}
	return f.Sync()
}

type countWriter struct {
	w io.Writer
	n *atomic.Int64
}

func (c countWriter) Write(b []byte) (int, error) {
	n, err := c.w.Write(b)
	c.n.Add(int64(n))
	return n, err
}

// undo puts a MySQL database back as it was before the import.
func (j *importJob) undo(ctx context.Context) error {
	token := j.p.Token
	b, err := os.ReadFile(importPending(token))
	if err != nil {
		return err
	}
	var info importPendingInfo
	if err := json.Unmarshal(b, &info); err != nil || info.Name != j.p.Name || !strings.HasPrefix(info.TempUser, importUserPre) {
		return fmt.Errorf("%w: its record is unreadable", errUndo)
	}
	j.step("undo", 0)
	for try := 0; ; try++ {
		if err = j.undoOnce(ctx, info); err == nil {
			return j.settled()
		}
		if try == 5 || ctx.Err() != nil {
			break
		}
		// The server itself may have stopped: give it time to come back.
		select {
		case <-ctx.Done():
		case <-time.After(10 * time.Second):
		}
	}
	if ctx.Err() != nil {
		return ctx.Err() // the next start goes on with it
	}
	// Out of reach of the clean-up, for the administrator.
	where := ""
	if info.HadData {
		dir := filepath.Join(BackupRoot, time.Now().Format("20060102-150405")+"-import-"+info.Name)
		if os.MkdirAll(dir, 0o700) == nil && os.Rename(importBefore(token), dir+"/mysql-"+info.Name+".sql.gz") == nil {
			_ = os.Remove(importPending(token))
			where = "; its copy is kept in " + dir
		}
	}
	return fmt.Errorf("%w: %v%s", errUndo, err, where)
}

func (j *importJob) undoOnce(ctx context.Context, info importPendingInfo) error {
	lower, err := raiseMySQLLimits(ctx)
	if err != nil {
		return err
	}
	defer lower()
	if _, err := mysqlExec(ctx, "DROP USER IF EXISTS '"+info.TempUser+"'@'localhost';\n"); err != nil {
		return err
	}
	// Its statement may still be running on the server.
	ids, err := mysqlExec(ctx, "SELECT ID FROM information_schema.PROCESSLIST WHERE USER = '"+info.TempUser+"';\n")
	if err != nil {
		return err
	}
	for _, id := range strings.Fields(ids) {
		_, _ = mysqlExec(ctx, "KILL "+id+";\n")
	}
	if err := recreateMySQL(ctx, info.Name); err != nil {
		return err
	}
	if !info.HadData {
		return nil
	}
	f, err := os.Open(importBefore(j.p.Token))
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(bufio.NewReaderSize(f, sqlWindow))
	if err != nil {
		return err
	}
	// Our own dump, loaded like any restore.
	load, _ := mysqlLoader(ctx, info.Name)
	load.Stdin = gz
	if out, err := load.CombinedOutput(); err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// recreateMySQL empties a database: rights on it stay, they go by its name.
func recreateMySQL(ctx context.Context, name string) error {
	out, err := mysqlExec(ctx, fmt.Sprintf("SELECT DEFAULT_CHARACTER_SET_NAME, DEFAULT_COLLATION_NAME FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = '%s';\n", name))
	if err != nil {
		return err
	}
	cs := strings.Fields(out)
	if len(cs) != 2 || !dbNameRe.MatchString(cs[0]) || !dbNameRe.MatchString(cs[1]) {
		cs = []string{"utf8mb4", "utf8mb4_unicode_ci"}
	}
	_, err = mysqlExec(ctx, fmt.Sprintf("DROP DATABASE IF EXISTS `%[1]s`;\nCREATE DATABASE `%[1]s` CHARACTER SET %[2]s COLLATE %[3]s;\n", name, cs[0], cs[1]))
	return err
}

// raiseMySQLLimits lets large rows in, and triggers where the binary log is
// on, until the returned function is called. What to set back is written down:
// the agent may not live to do it, and then lowerMySQLLimits does at its start.
func raiseMySQLLimits(ctx context.Context) (func(), error) {
	if err := lowerMySQLLimits(ctx); err != nil {
		return nil, err
	}
	out, err := mysqlExec(ctx, "SELECT @@GLOBAL.max_allowed_packet, @@GLOBAL.log_bin, @@GLOBAL.log_bin_trust_function_creators;\n")
	if err != nil {
		return nil, err
	}
	f := strings.Fields(out)
	if len(f) != 3 {
		return nil, errors.New("the server's settings are unreadable")
	}
	var up, back string
	const most = 1 << 30
	if n, err := strconv.ParseInt(f[0], 10, 64); err == nil && n < most {
		up += fmt.Sprintf("SET GLOBAL max_allowed_packet = %d;\n", most)
		back += fmt.Sprintf("SET GLOBAL max_allowed_packet = %d;\n", n)
	}
	if f[1] == "1" && f[2] == "0" {
		up += "SET GLOBAL log_bin_trust_function_creators = 1;\n"
		back += "SET GLOBAL log_bin_trust_function_creators = 0;\n"
	}
	if up == "" {
		return func() {}, nil
	}
	if err := writeSynced(importLimits(), []byte(back)); err != nil {
		return nil, err
	}
	if _, err := mysqlExec(ctx, up); err != nil {
		return nil, err
	}
	return func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		_ = lowerMySQLLimits(ctx)
	}, nil
}

func importLimits() string { return filepath.Join(ImportRoot, "limits.sql") }

func lowerMySQLLimits(ctx context.Context) error {
	back, err := os.ReadFile(importLimits())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := mysqlExec(ctx, string(back)); err != nil {
		return err
	}
	return os.Remove(importLimits())
}

// giveDefiners hands what the throw-away account made to the database's
// user: a view or a trigger whose definer is gone does not work.
func giveDefiners(ctx context.Context, name, from, host, to string) error {
	out, err := mysqlExec(ctx, fmt.Sprintf("SELECT HEX(TABLE_NAME), HEX(VIEW_DEFINITION), SECURITY_TYPE, CHECK_OPTION FROM information_schema.VIEWS WHERE TABLE_SCHEMA = '%s' AND DEFINER = '%s@%s';\n", name, from, host))
	if err != nil {
		return err
	}
	var sql strings.Builder
	fmt.Fprintf(&sql, "USE `%s`;\n", name)
	views := false
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Split(l, "\t")
		if len(f) != 4 {
			continue
		}
		view, err := unhex(f[0])
		if err != nil {
			return err
		}
		def, err := unhex(f[1])
		if err != nil {
			return err
		}
		security := "DEFINER"
		if f[2] == "INVOKER" {
			security = f[2]
		}
		check := ""
		if f[3] == "LOCAL" || f[3] == "CASCADED" {
			check = " WITH " + f[3] + " CHECK OPTION"
		}
		views = true
		fmt.Fprintf(&sql, "ALTER DEFINER = '%s'@'localhost' SQL SECURITY %s VIEW `%s` AS %s%s;\n", to, security, strings.ReplaceAll(view, "`", "``"), def, check)
	}
	if views {
		load, safe := mysqlLoader(ctx, name)
		if !safe {
			return errors.New("this MariaDB client has no --sandbox")
		}
		load.Stdin = strings.NewReader(sql.String())
		if out, err := load.CombinedOutput(); err != nil {
			return fmt.Errorf("views: %s", strings.TrimSpace(string(out)))
		}
	}
	n, err := mysqlExec(ctx, fmt.Sprintf("SELECT (SELECT COUNT(*) FROM information_schema.TRIGGERS WHERE TRIGGER_SCHEMA = '%[1]s' AND DEFINER = '%[2]s@%[3]s') + (SELECT COUNT(*) FROM information_schema.ROUTINES WHERE ROUTINE_SCHEMA = '%[1]s' AND DEFINER = '%[2]s@%[3]s') + (SELECT COUNT(*) FROM information_schema.EVENTS WHERE EVENT_SCHEMA = '%[1]s' AND DEFINER = '%[2]s@%[3]s');\n", name, from, host))
	if err != nil || strings.TrimSpace(n) == "0" {
		return err
	}
	// The server writes them out itself; only the name is replaced.
	dump := mysqlDumper(ctx, name, "--events", "--no-data", "--no-create-info", "--add-drop-trigger")
	var text bytes.Buffer
	stderr := &limitedBuffer{max: 16 << 10}
	dump.Stdout, dump.Stderr = &text, stderr
	if err := dump.Run(); err != nil {
		return fmt.Errorf("triggers and procedures: %s", strings.TrimSpace(stderr.String()))
	}
	load, safe := mysqlLoader(ctx, name)
	if !safe {
		return errors.New("this MariaDB client has no --sandbox")
	}
	load.Stdin = bytes.NewReader(bytes.ReplaceAll(text.Bytes(), []byte("`"+from+"`@`"+host+"`"), []byte("`"+to+"`@`localhost`")))
	if out, err := load.CombinedOutput(); err != nil {
		return fmt.Errorf("triggers and procedures: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

// ---------------------------------------------------------------- PostgreSQL

func pgIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// pgExecIn is pgExec inside one database.
func pgExecIn(ctx context.Context, db, sql string) (string, error) {
	return pgExec(ctx, "\\c "+pgIdent(db)+"\n"+sql)
}

func (j *importJob) pgsql(ctx context.Context, src *dumpSource) error {
	p := j.p
	// psql can run programs and read files by commands in its input. Since
	// the 2025 updates \restrict turns them all off until a secret word.
	if _, err := pgExec(ctx, "\\restrict probe\n\\unrestrict probe\n"); err != nil {
		return errors.New("this PostgreSQL client cannot import safely (no \\restrict): update PostgreSQL")
	}
	// What is imported belongs to whoever owns the database or, for a user
	// with several, its public schema.
	out, err := pgExecIn(ctx, p.Name, `SELECT r.rolname FROM pg_roles r WHERE NOT r.rolsuper AND r.oid IN
  ((SELECT datdba FROM pg_database WHERE datname = current_database()), (SELECT nspowner FROM pg_namespace WHERE nspname = 'public'))
  ORDER BY r.oid = (SELECT datdba FROM pg_database WHERE datname = current_database()) DESC LIMIT 1;
SELECT '--';
SELECT nspname FROM pg_namespace WHERE nspname !~ '^pg_' AND nspname <> 'information_schema';
SELECT '--';
SHOW port;
`)
	if err != nil {
		return err
	}
	part := strings.Split(out, "--\n")
	if len(part) != 3 {
		return errors.New("PostgreSQL: unreadable answer")
	}
	owner, port := strings.TrimSpace(part[0]), strings.TrimSpace(part[2])
	if !ValidDBUser(owner) {
		return errors.New("cannot find the database's owner")
	}
	before := ""
	if p.Empty {
		// In the import's transaction: a failure brings it all back.
		for _, n := range strings.Split(strings.TrimSpace(part[1]), "\n") {
			if n != "" {
				before += "DROP SCHEMA " + pgIdent(n) + " CASCADE;\n"
			}
		}
		before += "CREATE SCHEMA public;\n"
	}
	tmp, pass := importUserPre+p.Run, randomHex(24)
	drop := func(ctx context.Context) error {
		here, err := dbUserExists(ctx, "pgsql", tmp)
		if err != nil || !here {
			return err
		}
		_, err = pgExecIn(ctx, p.Name, fmt.Sprintf("SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename = '%[1]s';\nREASSIGN OWNED BY \"%[1]s\" TO \"%[2]s\";\nDROP OWNED BY \"%[1]s\";\nDROP ROLE \"%[1]s\";\n", tmp, owner))
		return err
	}
	if err := drop(ctx); err != nil { // of a run cut off
		return err
	}
	if _, err := pgExec(ctx, fmt.Sprintf("CREATE ROLE \"%[1]s\" LOGIN PASSWORD %[2]s IN ROLE \"%[3]s\";\nALTER ROLE \"%[1]s\" IN DATABASE \"%[4]s\" SET role = '%[3]s';\n", tmp, pgLit(pass), owner, p.Name)); err != nil {
		return err
	}
	client := func(ctx context.Context) *exec.Cmd {
		return asImporter(exec.CommandContext(ctx, "psql", "-X", "-q", "-A", "-t", "-v", "ON_ERROR_STOP=1", "--single-transaction",
			"-h", "127.0.0.1", "-p", port, "-U", tmp, "-d", p.Name, "-f", "-"), "PGPASSWORD="+pass, "PGOPTIONS=-c client_min_messages=warning")
	}
	filter := func(in io.Reader, out io.Writer) error {
		if _, err := io.WriteString(out, "\\restrict "+randomHex(24)+"\n"+before); err != nil {
			return err
		}
		return filterPg(in, out)
	}
	err = j.load(ctx, src, client, filter, "PostgreSQL")
	if err == nil {
		j.step("finish", 0)
	}
	clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
	defer cancel()
	if derr := drop(clean); err == nil && derr != nil {
		err = derr
	}
	if err != nil {
		return err
	}
	// Clearing took the other users' rights along with the schema.
	var sql strings.Builder
	for _, u := range p.Users {
		if u != owner {
			sql.WriteString(pgUserGrants(owner, u))
		}
	}
	if sql.Len() > 0 {
		if _, err := pgExecIn(clean, p.Name, sql.String()); err != nil {
			return err
		}
	}
	_, _ = pgExecIn(clean, p.Name, "ANALYZE;\n")
	return nil
}
