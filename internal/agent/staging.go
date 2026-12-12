package agent

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Test copies of sites. "site.stage" copies one site of an owner onto
// another of the same owner: files, then each MySQL database through a dump
// whose addresses are rewritten (PHP-serialized values keep their lengths).
// Towards a test copy the CMS's config files are rewritten to use the
// copy's databases; towards production they are left as they are, and the
// production site is saved first in a snapshot that "site.restore" puts back.

type StageDB struct {
	From     string `json:"from"`
	To       string `json:"to"`
	FromUser string `json:"from_user"` // the test copy's user logs in like this one
	ToUser   string `json:"to_user"`
}

type StageParams struct {
	Owner      string    `json:"owner"`
	FromDir    string    `json:"from_dir"` // document roots under www/
	ToDir      string    `json:"to_dir"`
	FromDomain string    `json:"from_domain"`
	ToDomain   string    `json:"to_domain"`
	FromHTTPS  bool      `json:"from_https"`
	ToHTTPS    bool      `json:"to_https"`
	Files      bool      `json:"files"`
	DBs        []StageDB `json:"dbs"`
	Push       bool      `json:"push"` // onto production: snapshot first, keep its config
}

type StageResult struct {
	Steps    []string `json:"steps"`
	Snapshot string   `json:"snapshot,omitempty"`
}

// cmsConfigs are the files that tie a site to its database and address.
var cmsConfigs = []string{"wp-config.php", "configuration.php", "config.php", "admin/config.php",
	"app/config/parameters.php", "sites/default/settings.php", ".env"}

// Folders of caches that must not travel between the copies.
var stageSkip = []string{"wp-content/cache/", "var/cache/", "cache/", "system/storage/cache/", "storage/framework/cache/"}

const snapshotsKeep = 3

func (p *StageParams) validate() error {
	if !ValidSysUser(p.Owner) || !ValidDocRoot(p.FromDir) || !ValidDocRoot(p.ToDir) || p.FromDir == p.ToDir ||
		!ValidDomain(p.FromDomain) || !ValidDomain(p.ToDomain) {
		return errors.New("invalid sites")
	}
	// One folder inside the other would copy into itself.
	if strings.HasPrefix(p.FromDir+"/", p.ToDir+"/") || strings.HasPrefix(p.ToDir+"/", p.FromDir+"/") {
		return errors.New("one site's folder is inside the other's")
	}
	for _, d := range p.DBs {
		if !ValidDBName(d.From) || !ValidDBName(d.To) || d.From == d.To || !ValidDBUser(d.FromUser) || !ValidDBUser(d.ToUser) {
			return errors.New("invalid database")
		}
	}
	return nil
}

func handleSiteStage(ctx context.Context, raw json.RawMessage) (any, error) {
	var p StageParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if err := p.validate(); err != nil {
		return nil, err
	}
	uid, gid, home, err := ownerAccount(p.Owner)
	if err != nil {
		return nil, err
	}
	su := &sysUser{Name: p.Owner, UID: uid, GID: gid}
	www := home + "/data/www/"
	from, to := www+p.FromDir, www+p.ToDir
	res := &StageResult{}
	logf := func(f string, a ...any) { res.Steps = append(res.Steps, fmt.Sprintf(f, a...)) }
	rw := newURLRewriter(p.FromDomain, p.ToDomain, p.FromHTTPS, p.ToHTTPS)

	if p.Push {
		name, err := snapshot(ctx, su, home, p.ToDomain, to, p.DBs, logf)
		if err != nil {
			return res, fmt.Errorf("saving the site before the change: %w", err)
		}
		res.Snapshot = name
	}
	if p.Files {
		if err := ensureRsync(ctx); err != nil {
			return res, err
		}
		args := []string{"-a", "--no-specials", "--no-devices"}
		for _, c := range stageSkip {
			args = append(args, "--exclude=/"+c+"**")
		}
		if p.Push {
			// Production keeps its own settings, and files only it has
			// (uploads made since the copy) stay.
			for _, c := range cmsConfigs {
				args = append(args, "--exclude=/"+c)
			}
		} else {
			args = append(args, "--delete")
		}
		args = append(args, "--", from+"/", to+"/")
		if out, err := asUserFor(ctx, 2*time.Hour, su, nil, "/usr/bin/rsync", args...); err != nil {
			return res, fmt.Errorf("copying files: %s", lastLines(strings.TrimSpace(string(out)), 6))
		}
		logf("files copied from %s to %s", p.FromDomain, p.ToDomain)
		if !p.Push {
			if err := rewriteConfigs(ctx, su, to, p, rw, logf); err != nil {
				return res, err
			}
		}
	}
	for _, d := range p.DBs {
		if !p.Push {
			if err := stageDatabase(ctx, d); err != nil {
				return res, err
			}
		}
		if err := copyDatabase(ctx, d.From, d.To, rw); err != nil {
			return res, fmt.Errorf("copying database %s: %w", d.From, err)
		}
		logf("database %s copied into %s", d.From, d.To)
	}
	return res, nil
}

func ensureRsync(ctx context.Context) error {
	if _, err := os.Stat("/usr/bin/rsync"); err == nil {
		return nil
	}
	configMu.Lock()
	defer configMu.Unlock()
	return installQuietly(ctx, []string{"rsync"})
}

// rewriteConfigs points the copy's config files at its own databases and address.
func rewriteConfigs(ctx context.Context, su *sysUser, dir string, p StageParams, rw *urlRewriter, logf func(string, ...any)) error {
	var pairs []string
	for _, d := range p.DBs {
		for _, q := range []string{`'`, `"`, `=`} {
			end := q
			if q == "=" {
				end = "\n" // .env: DB_DATABASE=name
			}
			pairs = append(pairs, q+d.From+end, q+d.To+end, q+d.FromUser+end, q+d.ToUser+end)
		}
	}
	// Drupal's trusted_host_patterns.
	pairs = append(pairs, "^"+regexp.QuoteMeta(p.FromDomain)+"$", "^"+regexp.QuoteMeta(p.ToDomain)+"$")
	names := strings.NewReplacer(pairs...)
	for _, c := range cmsConfigs {
		path := dir + "/" + c
		old, err := asUser(ctx, su, nil, "/bin/cat", "--", path)
		if err != nil || len(old) > 1<<20 {
			continue
		}
		text := rw.replace(names.Replace(string(old)))
		if text == string(old) {
			continue
		}
		if out, err := asUser(ctx, su, []byte(text), "/usr/bin/dd", "of="+path, "status=none"); err != nil {
			return fmt.Errorf("writing %s: %s", c, strings.TrimSpace(string(out)))
		}
		logf("%s now points at the copy", c)
	}
	return nil
}

// stageDatabase makes the copy's database, its user logging in with the
// same password as production's (the config file keeps it).
func stageDatabase(ctx context.Context, d StageDB) error {
	out, err := mysqlExec(ctx, fmt.Sprintf("SELECT IFNULL(JSON_VALUE(Priv, '$.plugin'), ''), IFNULL(JSON_VALUE(Priv, '$.authentication_string'), '') FROM mysql.global_priv WHERE User = '%s' AND Host = 'localhost';\n", d.FromUser))
	if err != nil {
		return err
	}
	f := strings.Split(strings.TrimSpace(out), "\t")
	if len(f) != 2 || !validDBAuth("mysql", DBAuth{Plugin: f[0], Hash: f[1]}) {
		return fmt.Errorf("the password of database user %s cannot be copied", d.FromUser)
	}
	u := fmt.Sprintf("'%s'@'localhost'", d.ToUser)
	sql := fmt.Sprintf("CREATE DATABASE IF NOT EXISTS `%s` CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;\n", d.To) +
		fmt.Sprintf("CREATE USER IF NOT EXISTS %s IDENTIFIED VIA %s USING %s;\n", u, f[0], myLit(f[1])) +
		fmt.Sprintf("ALTER USER %s IDENTIFIED VIA %s USING %s;\n", u, f[0], myLit(f[1])) +
		fmt.Sprintf("GRANT ALL PRIVILEGES ON `%s`.* TO %s;\n", myGrantName(d.To), u)
	_, err = mysqlExec(ctx, sql)
	return err
}

func mysqlDump(ctx context.Context, name string) *exec.Cmd {
	return exec.CommandContext(ctx, "mariadb-dump", "--protocol=socket", "--user=root", "--single-transaction", "--quick",
		"--routines", "--triggers", "--hex-blob", "--skip-comments", "--no-tablespaces", "--default-character-set=utf8mb4", "--", name)
}

func mysqlLoad(ctx context.Context, name string) *exec.Cmd {
	args := []string{"--protocol=socket", "--user=root", "--default-character-set=utf8mb4"}
	if mariadbSandbox(ctx) { // a dump is data, never client commands
		args = append(args, "--sandbox")
	}
	return exec.CommandContext(ctx, "mariadb", append(args, "--", name)...)
}

// copyDatabase pipes a dump of one database, its addresses rewritten, into another.
func copyDatabase(ctx context.Context, from, to string, rw *urlRewriter) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Hour)
	defer cancel()
	dump, load := mysqlDump(ctx, from), mysqlLoad(ctx, to)
	dumpErr, loadErr := &limitedBuffer{max: 64 << 10}, &limitedBuffer{max: 64 << 10}
	dump.Stderr, load.Stderr = dumpErr, loadErr
	out, err := dump.StdoutPipe()
	if err != nil {
		return err
	}
	in, err := load.StdinPipe()
	if err != nil {
		return err
	}
	if err := load.Start(); err != nil {
		return err
	}
	if err := dump.Start(); err != nil {
		in.Close()
		_ = load.Wait()
		return err
	}
	ferr := rw.filterSQL(out, in)
	in.Close()
	if ferr != nil {
		// The dump must not wait on a reader that has gone.
		_, _ = io.Copy(io.Discard, out)
	}
	derr, lerr := dump.Wait(), load.Wait()
	switch {
	case derr != nil:
		return fmt.Errorf("dump: %v: %s", derr, strings.TrimSpace(string(dumpErr.Bytes())))
	case lerr != nil:
		return fmt.Errorf("load: %v: %s", lerr, strings.TrimSpace(string(loadErr.Bytes())))
	}
	return ferr
}

// ---- snapshots of production ----

var snapNameRe = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}$`)

// snapPartial starts the name of a snapshot still being made.
const snapPartial = ".partial-"

func snapshotDir(home, domain string) string { return home + "/data/sova-snapshots/" + domain }

// ownerWrite streams into a new file as the owner.
func ownerWrite(ctx context.Context, su *sysUser, path string, r io.Reader) error {
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", `set -C; exec cat > "$1"`, "sh", path)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(su.UID), Gid: uint32(su.GID), Groups: []uint32{uint32(su.GID)}}}
	cmd.Stdin = r
	out := limitedBuffer{max: 64 << 10}
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out.Bytes())))
	}
	return nil
}

// snapshot saves a site's files and databases in the owner's folder.
// It gets its name only when whole: one cut short is never listed, restored
// or counted among those kept.
func snapshot(ctx context.Context, su *sysUser, home, domain, dir string, dbs []StageDB, logf func(string, ...any)) (_ string, err error) {
	name := time.Now().In(localZone()).Format("20060102-150405")
	// data/ is root's: the snapshots folder is made for the owner, like tmp.
	if err := ensureRealDir(home+"/data/sova-snapshots", su.UID, su.GID, 0o700); err != nil {
		return "", err
	}
	base := snapshotDir(home, domain)
	path := base + "/" + snapPartial + name
	defer func() {
		if err != nil {
			_, _ = asUserFor(context.WithoutCancel(ctx), 10*time.Minute, su, nil, "/bin/rm", "-rf", "--", path)
		}
	}()
	if out, err := asUser(ctx, su, nil, "/bin/mkdir", "-p", "-m", "0700", "--", path); err != nil {
		return "", errors.New(strings.TrimSpace(string(out)))
	}
	if out, err := asUserFor(ctx, 2*time.Hour, su, nil, "/bin/tar", "-czf", path+"/files.tar.gz", "-C", dir, "."); err != nil {
		return "", fmt.Errorf("files: %s", lastLines(strings.TrimSpace(string(out)), 4))
	}
	for _, d := range dbs {
		if err := dumpInto(ctx, su, d.To, path+"/db-"+d.To+".sql.gz"); err != nil {
			return "", fmt.Errorf("database %s: %w", d.To, err)
		}
	}
	if out, err := asUser(ctx, su, nil, "/bin/mv", "-T", "-n", "--", path, base+"/"+name); err != nil {
		return "", errors.New(strings.TrimSpace(string(out)))
	}
	if _, err := os.Lstat(path); err == nil {
		return "", fmt.Errorf("a saved version %s is already there", name)
	}
	logf("production saved first: data/sova-snapshots/%s/%s", domain, name)
	pruneSnapshots(ctx, su, base)
	return name, nil
}

func dumpInto(ctx context.Context, su *sysUser, db, path string) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Hour)
	defer cancel()
	dump := mysqlDump(ctx, db)
	errBuf := &limitedBuffer{max: 64 << 10}
	dump.Stderr = errBuf
	out, err := dump.StdoutPipe()
	if err != nil {
		return err
	}
	if err := dump.Start(); err != nil {
		return err
	}
	pr, pw := io.Pipe()
	go func() {
		zw := gzip.NewWriter(pw)
		_, err := io.Copy(zw, out)
		if err == nil {
			err = zw.Close()
		}
		pw.CloseWithError(err)
	}()
	werr := ownerWrite(ctx, su, path, pr)
	pr.Close()
	if err := dump.Wait(); err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(errBuf.Bytes())))
	}
	return werr
}

func pruneSnapshots(ctx context.Context, su *sysUser, base string) {
	entries, _ := os.ReadDir(base)
	var names []string
	for _, e := range entries {
		if snapNameRe.MatchString(e.Name()) {
			names = append(names, e.Name())
		}
		// Left by an agent that was stopped in the middle.
		if i, err := e.Info(); strings.HasPrefix(e.Name(), snapPartial) && err == nil && time.Since(i.ModTime()) > 24*time.Hour {
			_, _ = asUser(ctx, su, nil, "/bin/rm", "-rf", "--", base+"/"+e.Name())
		}
	}
	sort.Strings(names)
	for len(names) > snapshotsKeep {
		_, _ = asUser(ctx, su, nil, "/bin/rm", "-rf", "--", base+"/"+names[0])
		names = names[1:]
	}
}

type SnapshotParams struct {
	Owner  string   `json:"owner"`
	Domain string   `json:"domain"`
	Dir    string   `json:"dir"`  // the site's document root under www/
	Name   string   `json:"name"` // restore: which snapshot
	DBs    []string `json:"dbs"`  // restore: the site's databases
}

type Snapshot struct {
	Name   string `json:"name"`
	SizeMB int64  `json:"size_mb"`
}

func (p *SnapshotParams) owner() (*sysUser, string, error) {
	if !ValidDomain(p.Domain) {
		return nil, "", errors.New("invalid site")
	}
	uid, gid, home, err := ownerAccount(p.Owner)
	if err != nil {
		return nil, "", err
	}
	return &sysUser{Name: p.Owner, UID: uid, GID: gid}, home, nil
}

func handleSnapshots(ctx context.Context, raw json.RawMessage) (any, error) {
	var p SnapshotParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	_, home, err := p.owner()
	if err != nil {
		return nil, err
	}
	base := snapshotDir(home, p.Domain)
	entries, _ := os.ReadDir(base)
	list := []Snapshot{}
	for _, e := range entries {
		if !snapNameRe.MatchString(e.Name()) || !e.IsDir() {
			continue
		}
		var size int64
		files, _ := os.ReadDir(base + "/" + e.Name())
		for _, f := range files {
			if i, err := f.Info(); err == nil && i.Mode().IsRegular() {
				size += i.Size()
			}
		}
		list = append(list, Snapshot{Name: e.Name(), SizeMB: (size + 1<<20 - 1) >> 20})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name > list[j].Name })
	return list, nil
}

// handleRestore puts a snapshot back: the folder becomes what was saved
// (files added since are removed) and each saved database is loaded.
func handleRestore(ctx context.Context, raw json.RawMessage) (any, error) {
	var p SnapshotParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	su, home, err := p.owner()
	if err != nil {
		return nil, err
	}
	if !snapNameRe.MatchString(p.Name) || !ValidDocRoot(p.Dir) {
		return nil, errors.New("invalid snapshot")
	}
	for _, d := range p.DBs {
		if !ValidDBName(d) {
			return nil, errors.New("invalid database")
		}
	}
	path := snapshotDir(home, p.Domain) + "/" + p.Name
	if _, err := os.Stat(path + "/files.tar.gz"); err != nil {
		return nil, errors.New("no such snapshot")
	}
	if err := ensureRsync(ctx); err != nil {
		return nil, err
	}
	tmp := fmt.Sprintf("%s/data/tmp/sova-restore-%s", home, randHex(6))
	if out, err := asUser(ctx, su, nil, "/bin/mkdir", "-m", "0700", "--", tmp); err != nil {
		return nil, errors.New(strings.TrimSpace(string(out)))
	}
	defer func() { _, _ = asUserFor(context.Background(), 30*time.Minute, su, nil, "/bin/rm", "-rf", "--", tmp) }()
	if out, err := asUserFor(ctx, 2*time.Hour, su, nil, "/bin/tar", "-xzf", path+"/files.tar.gz", "-C", tmp, "--no-same-owner", "--no-same-permissions"); err != nil {
		return nil, fmt.Errorf("unpacking: %s", lastLines(strings.TrimSpace(string(out)), 4))
	}
	dir := home + "/data/www/" + p.Dir
	if out, err := asUserFor(ctx, 2*time.Hour, su, nil, "/usr/bin/rsync", "-a", "--delete", "--no-specials", "--no-devices", "--", tmp+"/", dir+"/"); err != nil {
		return nil, fmt.Errorf("restoring files: %s", lastLines(strings.TrimSpace(string(out)), 4))
	}
	steps := []string{"files restored from " + p.Name}
	for _, d := range p.DBs {
		f := path + "/db-" + d + ".sql.gz"
		// Looked at as the owner: the snapshot folder is theirs.
		if _, err := asUser(ctx, su, nil, "/bin/test", "-f", f); err != nil {
			continue
		}
		if err := loadDump(ctx, su, f, d); err != nil {
			return map[string]any{"steps": steps}, fmt.Errorf("database %s: %w", d, err)
		}
		steps = append(steps, "database "+d+" restored")
	}
	return map[string]any{"steps": steps}, nil
}

// loadDump reads a gzipped dump as the owner and loads it as root.
func loadDump(ctx context.Context, su *sysUser, path, db string) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Hour)
	defer cancel()
	read := exec.CommandContext(ctx, "/bin/gzip", "-dc", "--", path)
	read.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
	read.Dir = "/"
	read.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(su.UID), Gid: uint32(su.GID), Groups: []uint32{uint32(su.GID)}}}
	rerr := &limitedBuffer{max: 64 << 10}
	read.Stderr = rerr
	load := mysqlLoad(ctx, db)
	lerr := &limitedBuffer{max: 64 << 10}
	load.Stderr = lerr
	pipe, err := read.StdoutPipe()
	if err != nil {
		return err
	}
	load.Stdin = pipe
	if err := read.Start(); err != nil {
		return err
	}
	if err := load.Run(); err != nil {
		_ = read.Wait()
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(lerr.Bytes())))
	}
	if err := read.Wait(); err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(rerr.Bytes())))
	}
	return nil
}

// ---- rewriting addresses ----

// urlRewriter turns one site's addresses into the other's: http and https,
// with or without www, plain or JSON-escaped (https:\/\/). A match must end
// where the host ends, so example.com never rewrites example.com.ua.
type urlRewriter struct {
	from   []string
	to     []string
	needle string // a cheap test before any work
}

func newURLRewriter(fromDomain, toDomain string, fromHTTPS, toHTTPS bool) *urlRewriter {
	scheme := func(https bool) string {
		if https {
			return "https"
		}
		return "http"
	}
	rw := &urlRewriter{needle: fromDomain}
	for _, sep := range []string{"://", `:\/\/`} {
		target := scheme(toHTTPS) + sep + toDomain
		for _, sch := range []string{"https", "http"} {
			for _, www := range []string{"www.", ""} {
				rw.from = append(rw.from, sch+sep+www+fromDomain)
				rw.to = append(rw.to, target)
			}
		}
		// Protocol-relative links.
		rw.from = append(rw.from, sep[1:]+fromDomain)
		rw.to = append(rw.to, sep[1:]+toDomain)
	}
	return rw
}

func hostChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '_'
}

// replace rewrites plain text.
func (rw *urlRewriter) replace(s string) string {
	if !strings.Contains(s, rw.needle) {
		return s
	}
	var b strings.Builder
	i := 0
	for i < len(s) {
		matched := false
		for k, f := range rw.from {
			if strings.HasPrefix(s[i:], f) {
				end := i + len(f)
				// The host must end here: example.com. at the end of a sentence still counts.
				if end < len(s) && hostChar(s[end]) && !(s[end] == '.' && (end+1 == len(s) || !hostChar(s[end+1]))) {
					continue
				}
				// And begin here: //sub.example.com is a different host
				// (for the protocol-relative form only; the others start with a scheme).
				if (f[0] == '/' || f[0] == '\\') && i > 0 && (s[i-1] == ':' || hostChar(s[i-1])) {
					continue
				}
				b.WriteString(rw.to[k])
				i = end
				matched = true
				break
			}
		}
		if !matched {
			b.WriteByte(s[i])
			i++
		}
	}
	return b.String()
}

var serialStrRe = regexp.MustCompile(`s:([0-9]+):"`)

// value rewrites a database value, keeping PHP-serialized strings valid:
// s:N:"..."; has its N recounted, and serialized data inside a serialized
// string is handled too.
func (rw *urlRewriter) value(s string) string {
	if !strings.Contains(s, rw.needle) {
		return s
	}
	if !strings.Contains(s, `:"`) {
		return rw.replace(s)
	}
	var b strings.Builder
	last := 0
	for _, m := range serialStrRe.FindAllStringSubmatchIndex(s, -1) {
		if m[0] < last {
			continue
		}
		n, err := strconv.Atoi(s[m[2]:m[3]])
		start := m[1]
		end := start + n
		if err != nil || end+2 > len(s) || s[end:end+2] != `";` {
			continue
		}
		b.WriteString(rw.replace(s[last:m[0]]))
		inner := rw.value(s[start:end])
		b.WriteString("s:" + strconv.Itoa(len(inner)) + `:"` + inner + `";`)
		last = end + 2
	}
	b.WriteString(rw.replace(s[last:]))
	return b.String()
}

// filterSQL copies a mysqldump, rewriting the addresses inside its string
// literals ('...' with backslash escapes).
func (rw *urlRewriter) filterSQL(r io.Reader, w io.Writer) error {
	in := bufio.NewReaderSize(r, 1<<20)
	out := bufio.NewWriterSize(w, 1<<20)
	var lit []byte
	for {
		c, err := in.ReadByte()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if c != '\'' {
			if err := out.WriteByte(c); err != nil {
				return err
			}
			continue
		}
		// A literal: read it raw up to the closing quote.
		lit = lit[:0]
		for {
			c, err := in.ReadByte()
			if err != nil {
				return errors.New("the dump ends inside a string")
			}
			if c == '\\' {
				n, err := in.ReadByte()
				if err != nil {
					return errors.New("the dump ends inside a string")
				}
				lit = append(lit, c, n)
				continue
			}
			if c == '\'' {
				if n, err := in.Peek(1); err == nil && n[0] == '\'' {
					_, _ = in.ReadByte()
					lit = append(lit, '\\', '\'')
					continue
				}
				break
			}
			lit = append(lit, c)
		}
		out.WriteByte('\'')
		if bytes.Contains(lit, []byte(rw.needle)) {
			v := rw.value(sqlUnescape(lit))
			out.WriteString(sqlEscape(v))
		} else {
			out.Write(lit)
		}
		if err := out.WriteByte('\''); err != nil {
			return err
		}
	}
	return out.Flush()
}

func sqlUnescape(b []byte) string {
	var s strings.Builder
	for i := 0; i < len(b); i++ {
		c := b[i]
		if c != '\\' || i+1 == len(b) {
			s.WriteByte(c)
			continue
		}
		i++
		switch b[i] {
		case '0':
			s.WriteByte(0)
		case 'n':
			s.WriteByte('\n')
		case 'r':
			s.WriteByte('\r')
		case 't':
			s.WriteByte('\t')
		case 'b':
			s.WriteByte('\b')
		case 'Z':
			s.WriteByte(26)
		default:
			s.WriteByte(b[i])
		}
	}
	return s.String()
}

func sqlEscape(v string) string {
	var s strings.Builder
	for i := 0; i < len(v); i++ {
		switch c := v[i]; c {
		case 0:
			s.WriteString(`\0`)
		case '\n':
			s.WriteString(`\n`)
		case '\r':
			s.WriteString(`\r`)
		case 26:
			s.WriteString(`\Z`)
		case '\'', '"', '\\':
			s.WriteByte('\\')
			s.WriteByte(c)
		default:
			s.WriteByte(c)
		}
	}
	return s.String()
}
