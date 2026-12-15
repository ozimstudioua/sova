package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
)

// SOVA installs MariaDB. A server that already runs Oracle's MySQL keeps it:
// the panel works with that server and never replaces it, because the two
// packages exclude each other and installing one removes the other, taking
// down whatever uses it. This file holds what differs between them.

const (
	flavorMariaDB = "mariadb"
	flavorMySQL   = "mysql"
)

var (
	mariadbdPath = "/usr/sbin/mariadbd"
	mysqldPath   = "/usr/sbin/mysqld"
	// Where root's login is when the socket alone is not enough: the
	// administrator's own file, then the one Debian's scripts use.
	mysqlLoginFiles = []string{"/root/.my.cnf", "/etc/mysql/debian.cnf"}
)

// mysqlFlavor tells which server is installed, "" when none. MariaDB first:
// it also ships a mysqld name for its own server.
func mysqlFlavor() string {
	if _, err := os.Stat(mariadbdPath); err == nil {
		return flavorMariaDB
	}
	if _, err := os.Stat(mysqldPath); err == nil {
		return flavorMySQL
	}
	return ""
}

func isMySQL() bool { return mysqlFlavor() == flavorMySQL }

var errKeepMySQL = errors.New("this server already runs MySQL: SOVA works with it and does not replace it with MariaDB")

var mysqlLogin struct {
	sync.Mutex
	args  []string
	until time.Time
}

// mysqlLoginArgs finds how root signs in to MySQL. These go first on the
// command line (--defaults-file must).
func mysqlLoginArgs(ctx context.Context) []string {
	mysqlLogin.Lock()
	defer mysqlLogin.Unlock()
	if time.Now().Before(mysqlLogin.until) {
		return mysqlLogin.args
	}
	socket := []string{"--protocol=socket", "--user=root"}
	tries := [][]string{socket}
	for _, f := range mysqlLoginFiles {
		if _, err := os.Stat(f); err == nil {
			tries = append(tries, []string{"--defaults-file=" + f, "--protocol=socket"})
		}
	}
	for _, args := range tries {
		// CREATE USER is what an ordinary account in those files would lack.
		cmd := exec.CommandContext(ctx, "mysql", append(args[:len(args):len(args)], "--batch", "--skip-column-names", "-e",
			"SELECT 1 FROM mysql.user LIMIT 1")...)
		if cmd.Run() == nil {
			mysqlLogin.args, mysqlLogin.until = args, time.Now().Add(time.Minute)
			return args
		}
	}
	return socket // its error says what is wrong
}

// mysqlClient is the command-line client of the installed server, signed in
// as the superuser.
func mysqlClient(ctx context.Context, args ...string) *exec.Cmd {
	if isMySQL() {
		return exec.CommandContext(ctx, "mysql", append(append([]string{}, mysqlLoginArgs(ctx)...), args...)...)
	}
	return exec.CommandContext(ctx, "mariadb", append([]string{"--protocol=socket", "--user=root"}, args...)...)
}

// mysqlDumper dumps one database of the installed server.
func mysqlDumper(ctx context.Context, name string, args ...string) *exec.Cmd {
	args = append([]string{"--single-transaction", "--quick", "--routines", "--triggers", "--hex-blob", "--default-character-set=utf8mb4", "--max-allowed-packet=512M"}, args...)
	tool := "mariadb-dump"
	first := []string{"--protocol=socket", "--user=root"}
	if isMySQL() {
		tool, first = "mysqldump", mysqlLoginArgs(ctx)
		// Without its GTID lines the dump loads into any server.
		args = append(args, "--set-gtid-purged=OFF")
	}
	return exec.CommandContext(ctx, tool, append(append(append([]string{}, first...), args...), "--", name)...)
}

// mysqlLoader reads a dump into a database. A dump is data: client commands
// in it, such as \! that would run a shell as root, must not work. safe is
// false when the client cannot promise that.
func mysqlLoader(ctx context.Context, name string) (cmd *exec.Cmd, safe bool) {
	args := []string{"--default-character-set=utf8mb4", "--max-allowed-packet=512M"}
	if isMySQL() {
		// For piped input --binary-mode turns every client command off
		// except \C and DELIMITER, which dumps with triggers need.
		args, safe = append(args, "--binary-mode"), true
	} else if safe = mariadbSandbox(ctx); safe {
		args = append(args, "--sandbox")
	}
	return mysqlClient(ctx, append(args, "--", name)...), safe
}

// shaHashRe: a caching_sha2_password hash, which has unprintable bytes, as
// a hexadecimal literal.
var shaHashRe = regexp.MustCompile(`^0x[0-9A-F]{20,400}$`)

// mysqlUserAuth reads a local user's plugin and password hash.
func mysqlUserAuth(ctx context.Context, name string) (DBAuth, error) {
	q := "SELECT IFNULL(JSON_VALUE(Priv, '$.plugin'), ''), IFNULL(JSON_VALUE(Priv, '$.authentication_string'), '') FROM mysql.global_priv WHERE User = '%s' AND Host = 'localhost';\n"
	if isMySQL() {
		q = "SELECT plugin, IF(plugin = 'caching_sha2_password', CONCAT('0x', HEX(authentication_string)), IFNULL(authentication_string, '')) FROM mysql.user WHERE User = '%s' AND Host = 'localhost';\n"
	}
	out, err := mysqlExec(ctx, fmt.Sprintf(q, name))
	if err != nil {
		return DBAuth{}, err
	}
	plugin, hash, _ := strings.Cut(strings.TrimSpace(out), "\t")
	return DBAuth{Plugin: plugin, Hash: hash}, nil
}

// identifiedBy is the clause that gives a user an existing password hash.
func identifiedBy(flavor string, a DBAuth) (string, error) {
	if flavor != flavorMySQL {
		if !validDBAuth("mysql", a) {
			return "", errors.New("this password hash cannot be used here")
		}
		return fmt.Sprintf("IDENTIFIED VIA %s USING %s", a.Plugin, myLit(a.Hash)), nil
	}
	switch {
	case a.Plugin == "mysql_native_password" && validDBAuth("mysql", a):
		return "IDENTIFIED WITH mysql_native_password AS " + myLit(a.Hash), nil
	case a.Plugin == "caching_sha2_password" && shaHashRe.MatchString(a.Hash):
		return "IDENTIFIED WITH caching_sha2_password AS " + a.Hash, nil
	}
	return "", fmt.Errorf("MySQL cannot take over a password of type %q", a.Plugin)
}

// grantName is a database's name as a GRANT or REVOKE must spell it. MySQL
// with partial_revokes on reads it literally, wildcards and escapes alike.
func grantName(ctx context.Context, name string) (string, error) {
	if isMySQL() && strings.ContainsAny(name, "_%") {
		out, err := mysqlExec(ctx, "SHOW GLOBAL VARIABLES LIKE 'partial_revokes';\n")
		if err != nil {
			return "", err
		}
		if strings.HasSuffix(strings.TrimSpace(out), "\tON") {
			return name, nil
		}
	}
	return myGrantName(name), nil
}

// ---------------------------------------------------------------- apt

// dbServerPkgs: packages whose removal takes a database server away, by the
// server they hold. An upgrade may swap one for another of the same server.
var dbServerPkgs = []struct {
	name string
	re   *regexp.Regexp
}{
	{"MySQL", regexp.MustCompile(`^(mysql-(community-)?server|percona-server-server)(-core)?(-[0-9.]+)?$`)},
	{"MariaDB", regexp.MustCompile(`^mariadb-server(-core)?(-[0-9.]+)?$`)},
	{"PostgreSQL", regexp.MustCompile(`^postgresql-[0-9.]+$`)},
}

// lostDBServers reads the output of "apt-get -s" and names the database
// servers that would be gone afterwards.
func lostDBServers(sim string) []string {
	removed, added := map[string]bool{}, map[string]bool{}
	for _, l := range strings.Split(sim, "\n") {
		f := strings.Fields(l)
		if len(f) < 2 || f[0] != "Remv" && f[0] != "Inst" {
			continue
		}
		pkg, _, _ := strings.Cut(f[1], ":")
		for _, s := range dbServerPkgs {
			if s.re.MatchString(pkg) {
				if f[0] == "Remv" {
					removed[s.name] = true
				} else {
					added[s.name] = true
				}
			}
		}
	}
	var lost []string
	for _, s := range dbServerPkgs {
		if removed[s.name] && !added[s.name] {
			lost = append(lost, s.name)
		}
	}
	return lost
}
