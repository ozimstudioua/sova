package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// A database in the trash is closed: its data and its users stay, but nobody
// can work with it. What its users had there is written down first and given
// back exactly when it is opened.

var closedDir = "/var/lib/sova-agent/closed-db" // replaced in tests

type DBCloseParams struct {
	Engine string `json:"engine"`
	Name   string `json:"name"`
}

func (p *DBCloseParams) check() error {
	if !ValidEngine(p.Engine) || !ValidDBName(p.Name) {
		return errors.New("invalid database")
	}
	return nil
}

func (p *DBCloseParams) file() string { return filepath.Join(closedDir, p.Engine+"-"+p.Name) }

func (p *DBCloseParams) save(text string) error {
	if err := os.MkdirAll(closedDir, 0o700); err != nil {
		return err
	}
	tmp := p.file() + ".tmp"
	if err := os.WriteFile(tmp, []byte(text), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p.file())
}

// grantsOn picks the lines of SHOW GRANTS that give rights on a whole
// database, under any of the names a grant may carry.
func grantsOn(show string, names ...string) []string {
	var out []string
	for _, l := range strings.Split(show, "\n") {
		l = strings.TrimSpace(l)
		for _, n := range names {
			if strings.HasPrefix(l, "GRANT ") && strings.Contains(l, " ON `"+n+"`.* TO ") {
				out = append(out, l)
				break
			}
		}
	}
	return out
}

// mergeLines adds the lines that text lacks: closing again after a half-done
// try must not forget what the first one took away.
func mergeLines(text string, lines []string) string {
	have := map[string]bool{}
	var b strings.Builder
	for _, l := range append(strings.Split(text, "\n"), lines...) {
		if l = strings.TrimSpace(l); l != "" && !have[l] {
			have[l] = true
			b.WriteString(l + "\n")
		}
	}
	return b.String()
}

type dbGrantee struct{ user, host, db string }

// mysqlGrantees lists the accounts with rights on the whole database.
func mysqlGrantees(ctx context.Context, names ...string) ([]dbGrantee, error) {
	var in []string
	for _, n := range names {
		in = append(in, myLit(n))
	}
	// HEX: the client's batch output escapes backslashes.
	out, err := mysqlExec(ctx, "SELECT HEX(User), HEX(Host), HEX(Db) FROM mysql.db WHERE Db IN ("+strings.Join(in, ", ")+");\n")
	if err != nil {
		return nil, err
	}
	var list []dbGrantee
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Split(l, "\t")
		if len(f) != 3 {
			continue
		}
		var v [3]string
		for i, x := range f {
			if v[i], err = unhex(x); err != nil {
				return nil, err
			}
		}
		list = append(list, dbGrantee{v[0], v[1], v[2]})
	}
	return list, nil
}

func unhex(s string) (string, error) {
	var b strings.Builder
	for i := 0; i+1 < len(s); i += 2 {
		n, err := strconv.ParseUint(s[i:i+2], 16, 8)
		if err != nil {
			return "", err
		}
		b.WriteByte(byte(n))
	}
	return b.String(), nil
}

func handleDBClose(ctx context.Context, params json.RawMessage) (any, error) {
	var p DBCloseParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if err := p.check(); err != nil {
		return nil, err
	}
	here, err := dbExists(ctx, p.Engine, p.Name)
	if err != nil || !here {
		return nil, err // someone removed it by hand: nothing to close
	}
	had, err := os.ReadFile(p.file())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	if p.Engine == "pgsql" {
		// Zero connections for everyone but the superuser.
		out, err := pgExec(ctx, fmt.Sprintf("SELECT datconnlimit FROM pg_database WHERE datname = '%s';\n", p.Name))
		if err != nil {
			return nil, err
		}
		if limit := strings.TrimSpace(out); len(had) == 0 && limit != "0" {
			if err := p.save(limit + "\n"); err != nil {
				return nil, err
			}
		}
		_, err = pgExec(ctx, fmt.Sprintf("ALTER DATABASE \"%s\" CONNECTION LIMIT 0;\nSELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = '%s' AND pid <> pg_backend_pid();\n", p.Name, p.Name))
		return nil, err
	}

	if err := dropRemoteOf(ctx, p.Name); err != nil {
		return nil, err
	}
	who, err := mysqlGrantees(ctx, p.Name, myGrantName(p.Name))
	if err != nil {
		return nil, err
	}
	var grants []string
	var sql strings.Builder
	for _, w := range who {
		at := myLit(w.user) + "@" + myLit(w.host)
		// --raw: the statement as it is, not escaped for a table.
		show, err := mysqlRaw(ctx, "SHOW GRANTS FOR "+at+";\n")
		if err != nil {
			return nil, err
		}
		mine := grantsOn(show, w.db)
		if len(mine) == 0 {
			return nil, fmt.Errorf("the rights of %s on %s could not be read", w.user, p.Name)
		}
		grants = append(grants, mine...)
		fmt.Fprintf(&sql, "REVOKE ALL PRIVILEGES ON `%s`.* FROM %s;\n", w.db, at)
	}
	if len(grants) > 0 {
		if err := p.save(mergeLines(string(had), grants)); err != nil {
			return nil, err
		}
		if _, err := mysqlExec(ctx, sql.String()); err != nil {
			return nil, err
		}
	}
	// A connection keeps the rights it had on the database it is in.
	ids, err := mysqlExec(ctx, fmt.Sprintf("SELECT ID FROM information_schema.PROCESSLIST WHERE DB = %s AND ID <> CONNECTION_ID();\n", myLit(p.Name)))
	if err != nil {
		return nil, err
	}
	for _, id := range strings.Fields(ids) {
		if _, err := strconv.ParseUint(id, 10, 64); err == nil {
			_, _ = mysqlExec(ctx, "KILL "+id+";\n") // it may be gone already
		}
	}
	return nil, nil
}

func handleDBOpen(ctx context.Context, params json.RawMessage) (any, error) {
	var p DBCloseParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if err := p.check(); err != nil {
		return nil, err
	}
	here, err := dbExists(ctx, p.Engine, p.Name)
	if err != nil {
		return nil, err
	}
	if !here {
		return nil, errors.New("the database is no longer on the server: restore it from a backup")
	}
	had, err := os.ReadFile(p.file())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil // it was never closed
	}
	if err != nil {
		return nil, err
	}
	if p.Engine == "pgsql" {
		limit, err := strconv.Atoi(strings.TrimSpace(string(had)))
		if err != nil || limit < -1 {
			limit = -1
		}
		_, err = pgExec(ctx, fmt.Sprintf("ALTER DATABASE \"%s\" CONNECTION LIMIT %d;\n", p.Name, limit))
		if err != nil {
			return nil, err
		}
		return nil, os.Remove(p.file())
	}
	var sql strings.Builder
	for _, l := range strings.Split(string(had), "\n") {
		if l != "" {
			sql.WriteString(strings.TrimSuffix(l, ";") + ";\n")
		}
	}
	if _, err := mysqlExec(ctx, sql.String()); err != nil {
		return nil, err
	}
	return nil, os.Remove(p.file())
}

// forgetClosed drops the record of a database that is gone: a later one of
// the same name has rights of its own.
func forgetClosed(engine, name string) {
	_ = os.Remove((&DBCloseParams{Engine: engine, Name: name}).file())
}
