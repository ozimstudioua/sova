package agent

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Backups. Every run is a directory of archives:
//
//	site-<domain>.tar.gz     the site's folder www/<domain>
//	mysql-<db>.sql.gz        mariadb-dump, mysqldump on MySQL
//	pgsql-<db>.dump          pg_dump custom format
//	mail-<domain>.tar.gz     the domain's mailboxes (Maildirs)
//	docker-<app>.tar         a copy of a Docker app (dockercopy.go)
//
// made in BackupRoot and then, for remote storage, pushed away and removed
// locally. Restores fetch the archive back first.
const BackupRoot = "/var/backups/sova"

var (
	runRe      = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}-[a-z0-9-]{1,40}$`)
	backFileRe = regexp.MustCompile(`^(site-[a-z0-9.-]{1,253}\.tar\.gz|mail-[a-z0-9.-]{1,253}\.tar\.gz|docker-[a-z][a-z0-9-]{1,30}\.tar|mysql-[a-z][a-z0-9_]{0,62}\.sql\.gz|pgsql-[a-z][a-z0-9_]{0,62}\.dump|pull-[a-z0-9-]{1,90}\.tar\.gz|dir-[a-z0-9-]{1,90}\.tar\.gz|pull-mysql-[A-Za-z0-9_-]{1,64}\.sql\.gz|pull-pgsql-[A-Za-z0-9_-]{1,64}\.dump)(\.age)?$`)
)

func ValidRun(r string) bool        { return runRe.MatchString(r) }
func ValidBackupFile(f string) bool { return backFileRe.MatchString(f) && !strings.Contains(f, "..") }

func runDir(run string) string { return BackupRoot + "/" + run }

func ensureRunDir(run string) (string, error) {
	if !ValidRun(run) {
		return "", errors.New("invalid backup name")
	}
	if err := os.MkdirAll(BackupRoot, 0o700); err != nil {
		return "", err
	}
	_ = os.Chmod(BackupRoot, 0o700)
	d := runDir(run)
	if err := os.MkdirAll(d, 0o700); err != nil {
		return "", err
	}
	return d, nil
}

type BackupItem struct {
	File string `json:"file"`
	Size int64  `json:"size"`
	// SHA256 of the archive as made: a restore takes only that very file.
	SHA256 string `json:"sha256,omitempty"`
	// AppID: which installation of a Docker app it was.
	AppID string `json:"app_id,omitempty"`
	// An incremental copy: Snap names it in the repository, Size is what it
	// added to the storage, Full what it holds in Files files.
	Snap  string `json:"snap,omitempty"`
	Full  int64  `json:"full,omitempty"`
	Files int64  `json:"files,omitempty"`
	// Excluded: made with exclusions, so not all that was there is in it.
	Excluded bool `json:"excluded,omitempty"`
	// Missing: the site has no folder, so there was nothing to copy.
	Missing bool `json:"missing,omitempty"`
	// Quiet: databases of containers copied at a standstill; Live: those that
	// were copied while they worked, and why.
	Quiet []string `json:"quiet,omitempty"`
	Live  []string `json:"live,omitempty"`
}

func finishItem(path string) (*BackupItem, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	sum, err := fileSHA256(path)
	if err != nil {
		return nil, err
	}
	return &BackupItem{File: filepath.Base(path), Size: st.Size(), SHA256: sum}, nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ---------------------------------------------------------------- create

type BackupSiteParams struct {
	Run    string `json:"run"`
	Owner  string `json:"owner"`
	Domain string `json:"domain"`
	// Dir: the site's folder in data/www (the first part of its document
	// root). Empty: the domain, as it was before sites could have another.
	Dir string `json:"dir,omitempty"`
	// SkipMissing: a removed folder is not an error but BackupItem.Missing.
	SkipMissing bool `json:"skip_missing,omitempty"`
}

// siteFolder is the folder of a site in data/www that its archive holds.
func siteFolder(dir, domain string) (string, error) {
	if dir == "" {
		return domain, nil
	}
	if strings.ContainsAny(dir, "/\\\x00") || dir == "." || dir == ".." || strings.HasPrefix(dir, ".") || !ValidDocRoot(dir) {
		return "", errors.New("invalid site folder")
	}
	return dir, nil
}

// siteThere tells whether the site's folder can be copied. missing: it was
// removed and the caller takes that for an answer. Anything else that keeps it
// from being read, the owner's whole folder being away too, is an error.
func siteThere(base, folder string, skip bool) (missing bool, err error) {
	st, err := os.Lstat(base + "/" + folder)
	if err == nil && st.IsDir() {
		return false, nil
	}
	if skip && errors.Is(err, os.ErrNotExist) {
		if st, err := os.Lstat(base); err == nil && st.IsDir() {
			return true, nil
		}
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("the site folder: %w", err)
	}
	return false, fmt.Errorf("the site folder %s/%s is missing", base, folder)
}

func siteDir(owner, domain string) (string, error) {
	if _, _, _, err := ownerAccount(owner); err != nil {
		return "", err
	}
	if !ValidDomain(domain) {
		return "", errors.New("invalid domain")
	}
	return WWWRoot + "/" + owner + "/data/www", nil
}

func handleBackupSite(ctx context.Context, params json.RawMessage) (any, error) {
	var p BackupSiteParams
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
	dir, err := ensureRunDir(p.Run)
	if err != nil {
		return nil, err
	}
	out := dir + "/site-" + p.Domain + ".tar.gz"
	// tar stores symlinks as links and never follows them.
	cmd := exec.CommandContext(ctx, "tar", "--create", "--gzip", "--file", out, "--directory", base,
		"--warning=no-file-changed", "--warning=no-file-removed", "--", folder)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C", "GZIP=-6"}
	if b, err := cmd.CombinedOutput(); err != nil {
		// Exit 1 means files changed while being read: the archive is still usable.
		var ee *exec.ExitError
		if !(errors.As(err, &ee) && ee.ExitCode() == 1) {
			_ = os.Remove(out)
			return nil, fmt.Errorf("tar: %s", strings.TrimSpace(string(b)))
		}
	}
	return finishItem(out)
}

type BackupDBParams struct {
	Run    string `json:"run"`
	Engine string `json:"engine"`
	Name   string `json:"name"`
}

func handleBackupDB(ctx context.Context, params json.RawMessage) (any, error) {
	var p BackupDBParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if !ValidEngine(p.Engine) || !ValidDBName(p.Name) {
		return nil, errors.New("invalid database")
	}
	dir, err := ensureRunDir(p.Run)
	if err != nil {
		return nil, err
	}
	var out string
	var cmd *exec.Cmd
	if p.Engine == "mysql" {
		out = dir + "/mysql-" + p.Name + ".sql.gz"
		cmd = mysqlDumper(ctx, p.Name, "--events")
	} else {
		out = dir + "/pgsql-" + p.Name + ".dump"
		cmd = exec.CommandContext(ctx, "runuser", "-u", "postgres", "--", "pg_dump", "--format=custom", "--compress=6", "--", p.Name)
		cmd.Dir = "/"
	}
	f, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, err
	}
	var w io.WriteCloser = f
	var gz *gzip.Writer
	if p.Engine == "mysql" {
		gz, _ = gzip.NewWriterLevel(f, 6)
		w = gz
	}
	var stderr strings.Builder
	cmd.Stdout = w
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	if gz != nil {
		if err := gz.Close(); runErr == nil {
			runErr = err
		}
	}
	if err := f.Close(); runErr == nil {
		runErr = err
	}
	if runErr != nil {
		_ = os.Remove(out)
		return nil, fmt.Errorf("dump %s: %s", p.Name, strings.TrimSpace(stderr.String()))
	}
	return finishItem(out)
}

// ---------------------------------------------------------------- storage

type BackupTarget struct {
	Type string `json:"type"` // local | sftp | s3 | dropbox | gdrive
	// sftp
	Host     string `json:"host,omitempty"`
	Port     int    `json:"port,omitempty"`
	User     string `json:"user,omitempty"`
	Password string `json:"password,omitempty"`
	Key      string `json:"key,omitempty"` // private key, PEM
	HostKey  string `json:"host_key,omitempty"`
	Path     string `json:"path,omitempty"`
	// s3
	Endpoint  string `json:"endpoint,omitempty"`
	Region    string `json:"region,omitempty"`
	Bucket    string `json:"bucket,omitempty"`
	AccessKey string `json:"access_key,omitempty"`
	SecretKey string `json:"secret_key,omitempty"`
	Prefix    string `json:"prefix,omitempty"`
	PathStyle bool   `json:"path_style,omitempty"`
	// dropbox, gdrive (Path: this server's folder there)
	ClientID     string `json:"client_id,omitempty"`
	ClientSecret string `json:"client_secret,omitempty"`
	RefreshToken string `json:"refresh_token,omitempty"`
	AccountID    string `json:"account_id,omitempty"`
	Account      string `json:"account,omitempty"` // how the account is shown
	// PublicOnly: set for a client's storage, which must be on the internet.
	PublicOnly bool `json:"public_only,omitempty"`
	// a server backups are pulled from: run commands through sudo
	Sudo bool `json:"sudo,omitempty"`
	// its MySQL login, when root cannot sign in without a password
	DBUser     string `json:"db_user,omitempty"`
	DBPassword string `json:"db_password,omitempty"`
	DBHost     string `json:"db_host,omitempty"`
	DBPort     int    `json:"db_port,omitempty"`
}

// remote is a backup destination other than this server's disk.
type remote interface {
	Put(ctx context.Context, key string, r io.Reader, size int64) error
	Get(ctx context.Context, key string, w io.Writer) error
	DeleteRun(ctx context.Context, run string) error
	Close() error
}

func openRemote(ctx context.Context, t BackupTarget) (remote, error) {
	switch t.Type {
	case "sftp":
		return openSFTP(ctx, t)
	case "s3":
		return openS3(t)
	case "dropbox":
		return openDropbox(t)
	case "gdrive":
		return openGDrive(t)
	}
	return nil, errors.New("unknown storage type")
}

type BackupPushParams struct {
	Run    string       `json:"run"`
	Target BackupTarget `json:"target"`
	// Files: exactly the archives to send, the ones the run made. Encrypted:
	// each must be an encrypted one, so a plain archive left by a failure
	// never leaves the server.
	Files     []string `json:"files"`
	Encrypted bool     `json:"encrypted,omitempty"`
}

// handleBackupPush sends a finished run to remote storage and removes the local copy.
func handleBackupPush(ctx context.Context, params json.RawMessage) (any, error) {
	var p BackupPushParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if !ValidRun(p.Run) {
		return nil, errors.New("invalid backup name")
	}
	if p.Target.Type == "local" {
		return nil, nil
	}
	rm, err := openRemote(ctx, p.Target)
	if err != nil {
		return nil, err
	}
	defer rm.Close()
	for _, name := range p.Files {
		if !ValidBackupFile(name) {
			return nil, fmt.Errorf("invalid backup file %q", name)
		}
		if p.Encrypted && !strings.HasSuffix(name, encSuffix) {
			return nil, fmt.Errorf("%s is not encrypted: not sent", name)
		}
	}
	for _, name := range p.Files {
		f, err := os.Open(runDir(p.Run) + "/" + name)
		if err != nil {
			return nil, err
		}
		st, err := f.Stat()
		if err != nil || !st.Mode().IsRegular() {
			f.Close()
			return nil, fmt.Errorf("%s is not a file", name)
		}
		err = rm.Put(ctx, p.Run+"/"+name, f, st.Size())
		f.Close()
		if err != nil {
			return nil, fmt.Errorf("upload %s: %w", name, err)
		}
	}
	return nil, os.RemoveAll(runDir(p.Run))
}

type BackupFileParams struct {
	Run      string       `json:"run"`
	File     string       `json:"file"`
	Target   BackupTarget `json:"target"`
	Password string       `json:"password,omitempty"` // for encrypted archives
	Decrypt  bool         `json:"decrypt,omitempty"`  // download: send the plain archive
	// What the archive was when it was made (nothing for old copies). The
	// storage may be in someone else's hands: no more than Size is taken
	// from it, and a restore refuses a file with another sum.
	Size   int64  `json:"size,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
	// An incremental copy: its repository and its name there.
	Repo string `json:"repo,omitempty"`
	Snap string `json:"snap,omitempty"`
}

const fetchPrefix = ".fetch-"

// cleanFetched removes what a stopped agent left of fetched archives.
func cleanFetched() {
	old, _ := filepath.Glob(BackupRoot + "/" + fetchPrefix + "*")
	for _, d := range old {
		_ = os.RemoveAll(d)
	}
}

// fetchDir is a folder for one use of an archive, so two at once do not
// write over each other's.
func fetchDir() (string, error) {
	if err := os.MkdirAll(BackupRoot, 0o700); err != nil {
		return "", err
	}
	return os.MkdirTemp(BackupRoot, fetchPrefix)
}

type cappedWriter struct {
	w    io.Writer
	left int64
}

func (c *cappedWriter) Write(b []byte) (int, error) {
	if int64(len(b)) > c.left {
		return 0, errors.New("the file in the storage is bigger than the archive made: it was changed")
	}
	c.left -= int64(len(b))
	return c.w.Write(b)
}

// fetch makes sure the archive is on local disk; done removes it if it was
// downloaded for the occasion.
func fetch(ctx context.Context, p BackupFileParams) (path string, done func(), err error) {
	if !ValidRun(p.Run) || !ValidBackupFile(p.File) {
		return "", nil, errors.New("invalid backup file")
	}
	path = runDir(p.Run) + "/" + p.File
	if _, err := os.Stat(path); err == nil || p.Target.Type == "local" {
		return path, func() {}, err
	}
	rm, err := openRemote(ctx, p.Target)
	if err != nil {
		return "", nil, err
	}
	defer rm.Close()
	dir, err := fetchDir()
	if err != nil {
		return "", nil, err
	}
	done = func() { _ = os.RemoveAll(dir) }
	path = dir + "/" + p.File
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		done()
		return "", nil, err
	}
	var w io.Writer = f
	if p.Size > 0 {
		w = &cappedWriter{f, p.Size}
	}
	err = rm.Get(ctx, p.Run+"/"+p.File, w)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		done()
		return "", nil, fmt.Errorf("download %s: %w", p.File, err)
	}
	return path, done, nil
}

type BackupDeleteParams struct {
	Run    string       `json:"run"`
	Target BackupTarget `json:"target"`
}

func handleBackupDelete(ctx context.Context, params json.RawMessage) (any, error) {
	var p BackupDeleteParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if !ValidRun(p.Run) {
		return nil, errors.New("invalid backup name")
	}
	if p.Target.Type != "local" {
		rm, err := openRemote(ctx, p.Target)
		if err != nil {
			return nil, err
		}
		defer rm.Close()
		if err := rm.DeleteRun(ctx, p.Run); err != nil {
			return nil, err
		}
	}
	return nil, os.RemoveAll(runDir(p.Run))
}

// handleBackupTest writes and removes a small file to prove the storage works.
func handleBackupTest(ctx context.Context, params json.RawMessage) (any, error) {
	var t BackupTarget
	if err := decode(params, &t); err != nil {
		return nil, err
	}
	if t.Type == "local" {
		_, err := ensureRunDir("19700101-000000-test")
		_ = os.RemoveAll(runDir("19700101-000000-test"))
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	rm, err := openRemote(ctx, t)
	if err != nil {
		return nil, err
	}
	defer rm.Close()
	run := "19700101-000000-sova-test"
	body := "SOVA storage test\n"
	if err := rm.Put(ctx, run+"/test.txt", strings.NewReader(body), int64(len(body))); err != nil {
		return nil, fmt.Errorf("write: %w", err)
	}
	var sb strings.Builder
	if err := rm.Get(ctx, run+"/test.txt", &sb); err != nil || sb.String() != body {
		return nil, fmt.Errorf("read back: %v", err)
	}
	if err := rm.DeleteRun(ctx, run); err != nil {
		return nil, fmt.Errorf("delete: %w", err)
	}
	return nil, nil
}

// ---------------------------------------------------------------- restore

type BackupRestoreSiteParams struct {
	BackupFileParams
	Owner  string `json:"owner"`
	Domain string `json:"domain"`
	Dir    string `json:"dir,omitempty"` // as in BackupSiteParams
	// KeepOld: the copy does not hold everything, so the folder that was
	// there stays beside.
	KeepOld bool `json:"keep_old,omitempty"`
}

// handleRestoreSite unpacks as the owner into a fresh folder, then swaps it
// in place of the current one; the old folder is removed only on success.
func handleRestoreSite(ctx context.Context, params json.RawMessage) (any, error) {
	var p BackupRestoreSiteParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	base, err := siteDir(p.Owner, p.Domain)
	if err != nil {
		return nil, err
	}
	if plainName(p.File) != "site-"+p.Domain+".tar.gz" {
		return nil, errors.New("this archive belongs to another site")
	}
	folder, err := siteFolder(p.Dir, p.Domain)
	if err != nil {
		return nil, err
	}
	uid, gid, _, err := ownerAccount(p.Owner)
	if err != nil {
		return nil, err
	}
	if uid < 1000 || gid < 1 {
		return nil, errors.New("not a site owner")
	}
	archive, done, err := openBackup(ctx, p.BackupFileParams)
	if err != nil {
		return nil, err
	}
	defer done()

	// Everything in base (the owner's www, which the owner can change at any
	// moment) is done as the owner: root never follows a name there.
	su := &sysUser{Name: p.Owner, UID: uid, GID: gid}
	stamp := strconv.FormatInt(time.Now().UnixNano(), 36)
	stage := base + "/.sova-restore-" + stamp
	if out, err := asUser(ctx, su, nil, "mkdir", "-m", "0750", "--", stage); err != nil {
		return nil, fmt.Errorf("mkdir: %s", strings.TrimSpace(string(out)))
	}
	defer os.RemoveAll(stage) // does not follow symlinks

	f, err := os.Open(archive)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	// As the owner: the archive cannot create anything the owner could not.
	// The archive holds one folder: the site's at the time, which may have
	// had another name (archives before a site could choose its folder hold
	// the domain's).
	// Modes as they were: without the option the agent's umask would take
	// everything from "others", and 0644 would come back as 0640.
	cmd := exec.CommandContext(ctx, "tar", "--extract", "--gzip", "--directory", stage, "--no-same-owner", "--preserve-permissions")
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
	cmd.Dir = "/"
	cmd.Stdin = bufio.NewReaderSize(f, 1<<20)
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid), Groups: []uint32{uint32(gid)}}}
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("tar: %s", strings.TrimSpace(string(out)))
	}
	entries, err := os.ReadDir(stage)
	if err != nil || len(entries) != 1 || !entries[0].Type().IsDir() {
		return nil, errors.New("the archive does not contain the site folder")
	}
	restored := stage + "/" + entries[0].Name()
	cur := base + "/" + folder
	old := base + "/.sova-old-" + stamp
	if _, err := os.Lstat(cur); err == nil {
		if out, err := asUser(ctx, su, nil, "mv", "-T", "--", cur, old); err != nil {
			return nil, fmt.Errorf("mv: %s", strings.TrimSpace(string(out)))
		}
	}
	if out, err := asUser(ctx, su, nil, "mv", "-T", "--", restored, cur); err != nil {
		if _, statErr := os.Lstat(old); statErr == nil {
			if _, backErr := asUser(context.WithoutCancel(ctx), su, nil, "mv", "-T", "--", old, cur); backErr != nil {
				return nil, fmt.Errorf("site restore failed, previous files at %s: %w", old, backErr)
			}
		}
		return nil, fmt.Errorf("mv: %s", strings.TrimSpace(string(out)))
	}
	if p.KeepOld {
		if _, err := os.Lstat(old); err != nil {
			return nil, nil // there was nothing
		}
		keep := base + "/" + folder + ".before-" + time.Now().Format("20060102-150405")
		if _, err := asUser(ctx, su, nil, "mv", "-T", "-n", "--", old, keep); err != nil {
			keep = old
		}
		return RestoredDir{Path: keep}, nil
	}
	_ = os.RemoveAll(old)
	return nil, nil
}

type BackupRestoreDBParams struct {
	BackupFileParams
	Engine string `json:"engine"`
	Name   string `json:"name"`
}

// Check the complete stream before the first SQL statement is applied.
func checkDump(f *os.File) error {
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	n, err := io.Copy(io.Discard, gz)
	if err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	if n == 0 {
		return errors.New("empty database dump")
	}
	_, err = f.Seek(0, io.SeekStart)
	return err
}

func handleRestoreDB(ctx context.Context, params json.RawMessage) (any, error) {
	var p BackupRestoreDBParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if !ValidEngine(p.Engine) || !ValidDBName(p.Name) {
		return nil, errors.New("invalid database")
	}
	want := "mysql-" + p.Name + ".sql.gz"
	if p.Engine == "pgsql" {
		want = "pgsql-" + p.Name + ".dump"
	}
	if plainName(p.File) != want {
		return nil, errors.New("this archive belongs to another database")
	}
	if ok, err := dbExists(ctx, p.Engine, p.Name); err != nil || !ok {
		return nil, errors.New("the database does not exist; create it first")
	}
	archive, done, err := openBackup(ctx, p.BackupFileParams)
	if err != nil {
		return nil, err
	}
	defer done()
	f, err := os.Open(archive)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var cmd *exec.Cmd
	regrant := "" // PostgreSQL: the other users' rights
	var recovery string
	if p.Engine == "mysql" {
		if err := checkDump(f); err != nil {
			return nil, fmt.Errorf("check restore archive: %w", err)
		}
		gz, err := gzip.NewReader(bufio.NewReaderSize(f, 1<<20))
		if err != nil {
			return nil, err
		}
		defer gz.Close()
		// A dump is data, never client commands such as \! that would run a
		// shell as root (dumps from older mariadb-dump versions could carry
		// them in object names).
		load, safe := mysqlLoader(ctx, p.Name)
		if !safe {
			return nil, errors.New("this MariaDB client cannot restore safely (no --sandbox): update MariaDB")
		}
		// A failed import may have committed DDL. Keep a private recovery
		// dump on failure, outside the rotation of ordinary backup plans.
		if err := os.MkdirAll(BackupRoot, 0700); err != nil {
			return nil, err
		}
		dir, err := os.MkdirTemp(BackupRoot, time.Now().Format("20060102-150405")+"-restore-")
		if err != nil {
			return nil, err
		}
		before, _ := json.Marshal(BackupDBParams{Run: filepath.Base(dir), Engine: p.Engine, Name: p.Name})
		recovery = filepath.Join(dir, want)
		if _, err := handleBackupDB(ctx, before); err != nil {
			_ = os.RemoveAll(dir)
			return nil, fmt.Errorf("pre-restore dump: %w", err)
		}
		saved, err := os.Open(recovery)
		if err == nil {
			err = checkDump(saved)
			saved.Close()
		}
		if err != nil {
			_ = os.RemoveAll(dir)
			return nil, fmt.Errorf("check recovery dump: %w", err)
		}
		cmd = load
		cmd.Stdin = gz
	} else {
		// As the database's owner, not the superuser: a dump cannot run
		// programs (COPY ... PROGRAM) or touch other databases.
		args := []string{"-u", "postgres", "--", "pg_restore", "--clean", "--if-exists", "--single-transaction", "--no-owner", "--no-privileges"}
		out, err := pgExec(ctx, fmt.Sprintf("SELECT pg_catalog.pg_get_userbyid(datdba) FROM pg_database WHERE datname = %s;\n", pgLit(p.Name)))
		owner := strings.TrimSpace(out)
		if err != nil || owner == "" {
			return nil, errors.New("cannot find the database's owner")
		}
		if owner != "postgres" {
			args = append(args, "--role", owner)
			// The owner can replace only its own tables, and may not repeat
			// the rights in the dump, whose users may be gone: the other
			// users get theirs anew below.
			others, err := pgOthers(ctx, p.Name, owner)
			if err != nil {
				return nil, err
			}
			sql := ""
			for _, u := range others {
				sql += pgHandOver(u)
				regrant += pgUserGrants(owner, u)
			}
			if sql != "" {
				if _, err := pgExecIn(ctx, p.Name, sql); err != nil {
					return nil, err
				}
			}
		}
		cmd = exec.CommandContext(ctx, "runuser", append(args, "--dbname", p.Name)...)
		cmd.Dir = "/"
		cmd.Stdin = bufio.NewReaderSize(f, 1<<20)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		msg := strings.TrimSpace(string(out))
		if len(msg) > 1500 {
			msg = msg[len(msg)-1500:]
		}
		if recovery != "" {
			return nil, fmt.Errorf("restore failed (%w), recovery dump retained at %s: %s", err, recovery, msg)
		}
		return nil, fmt.Errorf("restore: %s", msg)
	}
	if regrant != "" {
		if _, err := pgExecIn(ctx, p.Name, regrant); err != nil {
			return nil, fmt.Errorf("restored, but the other users have no rights: %w", err)
		}
	}
	if recovery != "" {
		if err := os.RemoveAll(filepath.Dir(recovery)); err != nil {
			return nil, fmt.Errorf("restored, remove recovery dump %s: %w", recovery, err)
		}
	}
	return nil, nil
}

// streamBackupDownload sends a local archive.
func streamBackupDownload(ctx context.Context, params json.RawMessage, _ io.Reader, out io.Writer) error {
	var p BackupFileParams
	if err := decode(params, &p); err != nil {
		writeResponse(out, nil, err)
		return err
	}
	get := fetch
	if p.Repo != "" {
		get = incArchive
	}
	path, done, err := get(ctx, p)
	if err != nil {
		writeResponse(out, nil, err)
		return err
	}
	defer done()
	f, err := os.Open(path)
	if err != nil {
		writeResponse(out, nil, err)
		return err
	}
	defer f.Close()
	st, _ := f.Stat()
	var src io.Reader = f
	info := BackupItem{File: p.File, Size: st.Size()}
	if p.Decrypt && strings.HasSuffix(p.File, encSuffix) {
		// The password is checked before anything is sent; the size is unknown.
		if src, err = DecryptStream(bufio.NewReaderSize(f, 1<<20), p.Password); err != nil {
			writeResponse(out, nil, err)
			return err
		}
		info = BackupItem{File: plainName(p.File), Size: -1}
	}
	writeResponse(out, info, nil)
	bw := bufio.NewWriterSize(out, 256<<10)
	if _, err := io.Copy(bw, src); err != nil {
		return err
	}
	return bw.Flush()
}

// ---------------------------------------------------------------- mail

type BackupMailParams struct {
	Run    string `json:"run"`
	Domain string `json:"domain"`
}

func handleBackupMail(ctx context.Context, params json.RawMessage) (any, error) {
	var p BackupMailParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if !ValidDomain(p.Domain) {
		return nil, errors.New("invalid domain")
	}
	dir, err := ensureRunDir(p.Run)
	if err != nil {
		return nil, err
	}
	if st, err := os.Lstat(MailRoot + "/" + p.Domain); err != nil || !st.IsDir() {
		if err := os.MkdirAll(MailRoot+"/"+p.Domain, 0o700); err != nil { // no mail yet: an empty archive
			return nil, err
		}
	}
	out := dir + "/mail-" + p.Domain + ".tar.gz"
	cmd := exec.CommandContext(ctx, "tar", "--create", "--gzip", "--file", out, "--directory", MailRoot,
		"--warning=no-file-changed", "--warning=no-file-removed", "--warning=no-file-ignored", "--", p.Domain)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C", "GZIP=-6"}
	if b, err := cmd.CombinedOutput(); err != nil {
		var ee *exec.ExitError
		if !(errors.As(err, &ee) && ee.ExitCode() == 1) {
			_ = os.Remove(out)
			return nil, fmt.Errorf("tar: %s", strings.TrimSpace(string(b)))
		}
	}
	return finishItem(out)
}

type BackupRestoreMailParams struct {
	BackupFileParams
	Domain string `json:"domain"`
}

// handleRestoreMail merges archived mail back: messages deleted since come
// back, messages that arrived since stay. Dovecot's indexes are not
// restored; it rebuilds them and gives restored messages new UIDs.
func handleRestoreMail(ctx context.Context, params json.RawMessage) (any, error) {
	var p BackupRestoreMailParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if !ValidDomain(p.Domain) || plainName(p.File) != "mail-"+p.Domain+".tar.gz" {
		return nil, errors.New("this archive belongs to another domain")
	}
	uid, gid, err := lookupIDs(mailUser)
	if err != nil {
		return nil, errors.New("the mail server is not installed")
	}
	archive, done, err := openBackup(ctx, p.BackupFileParams)
	if err != nil {
		return nil, err
	}
	defer done()
	f, err := os.Open(archive)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if err := os.MkdirAll(MailRoot, 0o750); err != nil {
		return nil, err
	}
	// As vmail: the archive cannot write outside what vmail owns.
	have, err := lettersNow(MailRoot, p.Domain)
	if err != nil {
		return nil, err
	}
	gz, err := gzip.NewReader(bufio.NewReaderSize(f, 1<<20))
	if err != nil {
		return nil, err
	}
	pr, pw := io.Pipe()
	defer pr.Close()
	go func() { pw.CloseWithError(missingLetters(pw, gz, have)) }()
	cmd := exec.CommandContext(ctx, "tar", "--extract", "--directory", MailRoot, "--no-same-owner", "--skip-old-files",
		"--exclude=dovecot.index*", "--exclude=dovecot-uidlist", "--exclude=dovecot.list.index*", "--exclude=dovecot-uidvalidity*",
		"--exclude=.dovecot.lda-dupes*", "--", p.Domain)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
	cmd.Dir = "/"
	cmd.Stdin = pr
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid), Groups: []uint32{uint32(gid)}}}
	if fi, err := os.Stat(MailRoot + "/" + p.Domain); err == nil && fi.IsDir() {
		_ = os.Chown(MailRoot+"/"+p.Domain, uid, gid)
	} else if err := os.Mkdir(MailRoot+"/"+p.Domain, 0o700); err == nil {
		_ = os.Chown(MailRoot+"/"+p.Domain, uid, gid)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("tar: %s", strings.TrimSpace(string(out)))
	}
	if _, err := run(ctx, 10*time.Minute, "doveadm", "quota", "recalc", "-A"); err != nil {
		return nil, fmt.Errorf("mail restored, quota recalculation failed: %w", err)
	}
	return nil, nil
}

// letter tells whose mailbox a file of the mail folder is in and the letter's
// name there. Its flags follow the name, and moved to another folder it keeps
// the name, so the letter is known whatever was done to it since.
func letter(path string) (box, name string, ok bool) {
	part := strings.Split(strings.TrimPrefix(path, "./"), "/")
	n := len(part)
	if n < 4 || (part[n-2] != "cur" && part[n-2] != "new") {
		return "", "", false
	}
	name, _, _ = strings.Cut(part[n-1], ":")
	return part[0] + "/" + part[1], name, name != ""
}

// lettersNow are the letters the domain's mailboxes have.
func lettersNow(root, domain string) (map[string]bool, error) {
	have := map[string]bool{}
	err := filepath.WalkDir(root+"/"+domain, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) { // moved or deleted just now
				return nil
			}
			return err
		}
		if !d.IsDir() {
			if box, name, ok := letter(strings.TrimPrefix(p, root+"/")); ok {
				have[box+"/"+name] = true
			}
		}
		return nil
	})
	return have, err
}

// missingLetters passes a tar of mail on without the letters that are still
// there: a letter read or moved since the copy does not come back as a double.
func missingLetters(w io.Writer, r io.Reader, have map[string]bool) error {
	tr, tw := tar.NewReader(r), tar.NewWriter(w)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return tw.Close()
		}
		if err != nil {
			return err
		}
		if box, name, ok := letter(h.Name); ok && h.Typeflag == tar.TypeReg && have[box+"/"+name] {
			continue
		}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if _, err := io.Copy(tw, tr); err != nil {
			return err
		}
	}
}

var sandboxOnce struct {
	sync.Once
	ok bool
}

// mariadbSandbox tells whether the mariadb client has --sandbox (10.5.25,
// 10.6.18, 10.11.8, 11.0.6 and later).
func mariadbSandbox(_ context.Context) bool {
	sandboxOnce.Do(func() {
		out, _ := exec.Command("mariadb", "--help").Output()
		sandboxOnce.ok = bytes.Contains(out, []byte("--sandbox"))
	})
	return sandboxOnce.ok
}
