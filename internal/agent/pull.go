package agent

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// Pulling backups from another server over SSH: folders as tar archives and
// databases as dumps, made on that server and streamed into a run here. The
// other server needs nothing but SSH, tar, gzip and the database's dump tool.

var (
	pullPathRe    = regexp.MustCompile(`^/[A-Za-z0-9._@+ /-]{0,255}$`)
	pullExcludeRe = regexp.MustCompile(`^[A-Za-z0-9._@+*?\[\] /-]{1,255}$`)
	pullDBRe      = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
)

func ValidPullPath(p string) bool {
	if !pullPathRe.MatchString(p) {
		return false
	}
	for _, s := range strings.Split(p, "/") {
		if s == ".." || s == "." {
			return false
		}
	}
	return true
}

func ValidPullExclude(p string) bool {
	return pullExcludeRe.MatchString(p) && !strings.Contains(p, "..")
}

// trimExclude: "/a/b/" means the folder /a/b, but tar and du match nothing by
// a pattern with a slash at the end.
func trimExclude(e string) string {
	if t := strings.TrimRight(e, "/"); t != "" {
		return t
	}
	return e
}

func ValidPullDB(n string) bool { return pullDBRe.MatchString(n) }

// shq quotes s for a POSIX shell.
func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// pullFile names a folder's archive: a readable slug and a short hash, so
// two paths never share a file.
func pullFile(path string) string {
	slug := strings.Trim(regexp.MustCompile(`[^a-z0-9]+`).ReplaceAllString(strings.ToLower(path), "-"), "-")
	if len(slug) > 60 {
		slug = slug[len(slug)-60:]
		slug = strings.TrimLeft(slug, "-")
	}
	if slug == "" {
		slug = "root"
	}
	h := sha1.Sum([]byte(path))
	return "pull-dir-" + slug + "-" + hex.EncodeToString(h[:3]) + ".tar.gz"
}

// remoteRun runs one command on the other server: stdout goes to out,
// stderr (the last few KB) comes back for messages.
func remoteRun(ctx context.Context, c *ssh.Client, cmd string, out io.Writer) (string, int, error) {
	return remoteRunIn(ctx, c, cmd, "", out)
}

// remoteRunIn is remoteRun with text on the command's standard input.
func remoteRunIn(ctx context.Context, c *ssh.Client, cmd, stdin string, out io.Writer) (string, int, error) {
	sess, err := c.NewSession()
	if err != nil {
		return "", -1, err
	}
	defer sess.Close()
	errb := tailBuffer{max: 4096}
	sess.Stdout = out
	sess.Stderr = &errb
	if stdin != "" {
		sess.Stdin = strings.NewReader(stdin)
	}
	done := make(chan error, 1)
	go func() { done <- sess.Run(cmd) }()
	select {
	case <-ctx.Done():
		_ = sess.Signal(ssh.SIGTERM)
		sess.Close()
		return errb.String(), -1, ctx.Err()
	case err = <-done:
	}
	if err != nil {
		var ee *ssh.ExitError
		if errors.As(err, &ee) {
			return errb.String(), ee.ExitStatus(), nil
		}
		return errb.String(), -1, err
	}
	return errb.String(), 0, nil
}

// asRoot prefixes a command with sudo when the source says so.
func asRoot(t BackupTarget, cmd string) string {
	if t.Sudo && t.User != "root" {
		return "sudo -n " + cmd
	}
	return cmd
}

// mysqlCmd starts a MySQL client program; with a database login set on the
// source, the login goes in an option file read from standard input, so the
// password is never on a command line.
func mysqlCmd(t BackupTarget, prog string) (cmd, stdin string) {
	if t.DBUser == "" {
		return asRoot(t, prog), ""
	}
	q := func(v string) string { return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(v) + `"` }
	var b strings.Builder
	b.WriteString("[client]\nuser=" + q(t.DBUser) + "\npassword=" + q(t.DBPassword) + "\n")
	if t.DBHost != "" {
		b.WriteString("host=" + q(t.DBHost) + "\n")
	}
	if t.DBPort > 0 {
		b.WriteString("port=" + strconv.Itoa(t.DBPort) + "\n")
	}
	return prog + " --defaults-extra-file=/dev/stdin", b.String()
}

var pullDBUserRe = regexp.MustCompile(`^[A-Za-z0-9._@-]{1,80}$`)

// ValidPullDBLogin checks a source's database login.
func ValidPullDBLogin(t BackupTarget) error {
	if t.DBUser == "" {
		return nil
	}
	if !pullDBUserRe.MatchString(t.DBUser) || len(t.DBPassword) > 256 || strings.ContainsAny(t.DBPassword, "\r\n\x00") {
		return errors.New("invalid database login")
	}
	if t.DBHost != "" && !(ValidDomain(t.DBHost) || net.ParseIP(t.DBHost) != nil || t.DBHost == "localhost") {
		return errors.New("invalid database host")
	}
	if t.DBPort < 0 || t.DBPort > 65535 {
		return errors.New("invalid database port")
	}
	return nil
}

// ---------------------------------------------------------------- probe

type PullDB struct {
	Engine string `json:"engine"`
	Name   string `json:"name"`
	SizeMB int64  `json:"size_mb"`
}

type PullProbe struct {
	User     string   `json:"user"`
	Hostname string   `json:"hostname"`
	OS       string   `json:"os"`
	Root     bool     `json:"root"` // commands run as root (directly or by sudo)
	Paths    []string `json:"paths"`
	DBs      []PullDB `json:"dbs"`
	DBError  string   `json:"db_error,omitempty"`
}

// System schemas are never offered.
var pullSystemDBs = map[string]bool{"information_schema": true, "performance_schema": true, "mysql": true, "sys": true,
	"template0": true, "template1": true}

func pullDBs(ctx context.Context, c *ssh.Client, t BackupTarget) ([]PullDB, string) {
	var list []PullDB
	var msgs []string
	var out bytes.Buffer
	q := "SELECT table_schema, ROUND(SUM(data_length+index_length)/1048576) FROM information_schema.tables GROUP BY table_schema"
	// Schemas without tables have no rows above, so list them too.
	cmd, in := mysqlCmd(t, "mysql")
	cmd += " -N -B -e " + shq(q+"; SELECT schema_name, 0 FROM information_schema.schemata")
	if msg, code, err := remoteRunIn(ctx, c, cmd, in, &out); err == nil && code == 0 {
		seen := map[string]bool{}
		sc := bufio.NewScanner(&out)
		for sc.Scan() {
			f := strings.Split(sc.Text(), "\t")
			if len(f) != 2 || seen[f[0]] || pullSystemDBs[f[0]] || !ValidPullDB(f[0]) {
				continue
			}
			seen[f[0]] = true
			n, _ := strconv.ParseInt(f[1], 10, 64)
			list = append(list, PullDB{Engine: "mysql", Name: f[0], SizeMB: n})
		}
	} else if !strings.Contains(msg, "not found") {
		msgs = append(msgs, "MySQL: "+firstLine(msg))
	}
	out.Reset()
	pg := "psql -At -c " + shq("SELECT datname, pg_database_size(datname)/1048576 FROM pg_database WHERE NOT datistemplate")
	if t.User == "root" {
		pg = "runuser -u postgres -- " + pg
	} else if t.Sudo {
		pg = "sudo -n -u postgres " + pg
	}
	if msg, code, err := remoteRun(ctx, c, pg, &out); err == nil && code == 0 {
		sc := bufio.NewScanner(&out)
		for sc.Scan() {
			f := strings.Split(sc.Text(), "|")
			if len(f) != 2 || f[0] == "postgres" || pullSystemDBs[f[0]] || !ValidPullDB(f[0]) {
				continue
			}
			n, _ := strconv.ParseInt(f[1], 10, 64)
			list = append(list, PullDB{Engine: "pgsql", Name: f[0], SizeMB: n})
		}
	} else if msg != "" && !strings.Contains(msg, "not found") && !strings.Contains(msg, "does not exist") {
		msgs = append(msgs, "PostgreSQL: "+firstLine(msg))
	}
	sort.Slice(list, func(i, j int) bool { return list[i].SizeMB > list[j].SizeMB })
	return list, strings.Join(msgs, "; ")
}

func handlePullProbe(ctx context.Context, params json.RawMessage) (any, error) {
	var t BackupTarget
	if err := decode(params, &t); err != nil {
		return nil, err
	}
	if err := ValidPullDBLogin(t); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	c, err := sshDial(ctx, t)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	p := PullProbe{User: t.User}
	var out bytes.Buffer
	script := `hostname; . /etc/os-release 2>/dev/null; echo "$PRETTY_NAME"; ` + asRoot(t, "id -u") +
		`; for d in /var/www /home /etc /root /opt /srv /var/lib/docker/volumes /var/spool/cron /var/mail /var/vmail; do [ -d "$d" ] && echo "D $d"; done`
	msg, _, err := remoteRun(ctx, c, script, &out)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) < 3 {
		return nil, fmt.Errorf("unexpected answer: %s", firstLine(msg))
	}
	p.Hostname, p.OS = lines[0], lines[1]
	p.Root = strings.TrimSpace(lines[2]) == "0"
	if t.Sudo && !p.Root {
		return nil, fmt.Errorf("sudo without a password does not work for %s: %s", t.User, firstLine(msg))
	}
	for _, l := range lines[3:] {
		if d, ok := strings.CutPrefix(l, "D "); ok {
			p.Paths = append(p.Paths, d)
		}
	}
	p.DBs, p.DBError = pullDBs(ctx, c, t)
	return p, nil
}

// ---------------------------------------------------------------- sizes

type PullSizeParams struct {
	Target   BackupTarget `json:"target"`
	Paths    []string     `json:"paths"`
	Excludes []string     `json:"excludes"`
}

// handlePullSize measures folders (with the exclusions) in up to two minutes.
func handlePullSize(ctx context.Context, params json.RawMessage) (any, error) {
	var p PullSizeParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if len(p.Paths) == 0 || len(p.Paths) > 50 {
		return nil, errors.New("choose 1 to 50 folders")
	}
	args := []string{"timeout 110 du -sb"}
	for _, e := range p.Excludes {
		if !ValidPullExclude(e) {
			return nil, fmt.Errorf("invalid exclusion %q", e)
		}
		args = append(args, "--exclude="+shq(trimExclude(e)))
	}
	args = append(args, "--")
	for _, d := range p.Paths {
		if !ValidPullPath(d) {
			return nil, fmt.Errorf("invalid folder %q", d)
		}
		args = append(args, shq(d))
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	c, err := sshDial(ctx, p.Target)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	var out bytes.Buffer
	msg, code, err := remoteRun(ctx, c, asRoot(p.Target, strings.Join(args, " ")), &out)
	if err != nil {
		return nil, err
	}
	if code == 124 {
		return nil, errors.New("the folders are too big to measure in two minutes")
	}
	sizes := map[string]int64{}
	sc := bufio.NewScanner(&out)
	for sc.Scan() {
		if n, path, ok := strings.Cut(sc.Text(), "\t"); ok {
			v, _ := strconv.ParseInt(n, 10, 64)
			sizes[path] = v
		}
	}
	if len(sizes) == 0 {
		return nil, fmt.Errorf("du: %s", firstLine(msg))
	}
	return sizes, nil
}

// ---------------------------------------------------------------- pull

type PullPathParams struct {
	Run      string       `json:"run"`
	Target   BackupTarget `json:"target"`
	Path     string       `json:"path"`
	Excludes []string     `json:"excludes"`
}

// pullInto streams a remote command's output into a new file of the run.
func pullInto(ctx context.Context, t BackupTarget, run, file, cmd, stdin string, okCodes ...int) (*BackupItem, error) {
	dir, err := ensureRunDir(run)
	if err != nil {
		return nil, err
	}
	if !ValidBackupFile(file) {
		return nil, errors.New("invalid file name")
	}
	c, err := sshDial(ctx, t)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	path := dir + "/" + file
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	w := bufio.NewWriterSize(f, 1<<20)
	msg, code, err := remoteRunIn(ctx, c, cmd, stdin, w)
	if ferr := w.Flush(); err == nil {
		err = ferr
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	ok := code == 0
	for _, x := range okCodes {
		ok = ok || code == x
	}
	if err == nil && !ok {
		err = fmt.Errorf("exit %d: %s", code, firstLine(msg))
	}
	if err != nil {
		_ = os.Remove(path)
		return nil, err
	}
	return finishItem(path)
}

func handlePullPath(ctx context.Context, params json.RawMessage) (any, error) {
	var p PullPathParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	cmd, err := pullTar(p.Target, p.Path, p.Excludes)
	if err != nil {
		return nil, err
	}
	// Exit 1: files changed while read; the archive is still good.
	return pullInto(ctx, p.Target, p.Run, pullFile(p.Path), cmd, "", 1)
}

// pullTar is the command that packs a folder of the other server.
func pullTar(t BackupTarget, folder string, excludes []string, extra ...string) (string, error) {
	if !ValidPullPath(folder) {
		return "", errors.New("invalid folder")
	}
	args := append([]string{"tar --create --gzip --file - --directory / --warning=no-file-changed --warning=no-file-removed --ignore-failed-read"}, extra...)
	for _, e := range excludes {
		if !ValidPullExclude(e) {
			return "", fmt.Errorf("invalid exclusion %q", e)
		}
		args = append(args, "--exclude="+shq(strings.TrimPrefix(trimExclude(e), "/")))
	}
	rel := strings.TrimPrefix(strings.TrimRight(folder, "/"), "/")
	if rel == "" {
		rel = "."
	}
	args = append(args, "--", shq(rel))
	return asRoot(t, strings.Join(args, " ")), nil
}

type PullDBParams struct {
	Run    string       `json:"run"`
	Target BackupTarget `json:"target"`
	Engine string       `json:"engine"`
	Name   string       `json:"name"`
}

func handlePullDB(ctx context.Context, params json.RawMessage) (any, error) {
	var p PullDBParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	file, cmd, in, err := pullDump(p.Target, p.Engine, p.Name, false)
	if err != nil {
		return nil, err
	}
	return pullInto(ctx, p.Target, p.Run, file, cmd, in)
}

// pullDump is the command that dumps a database of the other server, what it
// reads from standard input, and the name of the copy. bare: the dump itself
// is not packed nor dated, and gzip is put over it for the way.
func pullDump(t BackupTarget, engine, name string, bare bool) (file, cmd, stdin string, err error) {
	if !ValidPullDB(name) {
		return "", "", "", errors.New("invalid database name")
	}
	if err := ValidPullDBLogin(t); err != nil {
		return "", "", "", err
	}
	switch engine {
	case "mysql":
		dump, in := mysqlCmd(t, "mysqldump")
		dump += " --single-transaction --quick --routines --events --triggers --hex-blob"
		if bare {
			dump += " --skip-dump-date"
		}
		dump += " --databases " + shq(name)
		return "pull-mysql-" + name + ".sql.gz", "bash -o pipefail -c " + shq(dump+" | gzip -6"), in, nil
	case "pgsql":
		dump := "pg_dump -Fc "
		if bare {
			dump += "-Z0 "
		}
		dump += shq(name)
		if t.User == "root" {
			dump = "runuser -u postgres -- " + dump
		} else if t.Sudo {
			dump = "sudo -n -u postgres " + dump
		}
		if bare {
			dump = "bash -o pipefail -c " + shq(dump+" | gzip -6")
		}
		return "pull-pgsql-" + name + ".dump", dump, "", nil
	}
	return "", "", "", errors.New("unknown engine")
}
