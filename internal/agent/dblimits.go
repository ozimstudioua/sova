package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
)

// What one database user may take: connections at a time and seconds a
// query. The servers keep both with the account, so programs, sites and
// phpMyAdmin are held to them; root, and with it backups and imports, is not.
// MySQL (not MariaDB) has no time limit of an account.

type DBLimit struct {
	Engine      string `json:"engine"`
	User        string `json:"user"`
	Connections int    `json:"connections"` // 0 = no limit
	Seconds     int    `json:"seconds"`     // 0 = no limit
}

// DBLimitsParams name every account the panel has.
type DBLimitsParams struct {
	Limits []DBLimit `json:"limits"`
}

var (
	dbLimitsState = "/var/lib/sova-agent/db-limits.json"
	dbLimitsMu    sync.Mutex
)

func (p *DBLimitsParams) check() error {
	for _, l := range p.Limits {
		if !ValidEngine(l.Engine) || !ValidDBUser(l.User) || l.Connections < 0 || l.Connections > 10000 || l.Seconds < 0 || l.Seconds > 86400 {
			return errors.New("invalid database limits")
		}
	}
	return nil
}

// dbAccount is an account as the server has it.
type dbAccount struct {
	user, host string
	conns      int
	time       string
}

// handleDBLimits sets the limits. An account the panel never limited keeps
// what somebody set by hand.
func handleDBLimits(ctx context.Context, params json.RawMessage) (any, error) {
	var p DBLimitsParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if err := p.check(); err != nil {
		return nil, err
	}
	dbLimitsMu.Lock()
	defer dbLimitsMu.Unlock()
	ours := map[string]bool{}
	if b, err := os.ReadFile(dbLimitsState); err == nil {
		_ = json.Unmarshal(b, &ours)
	}
	want := map[string]map[string]DBLimit{"mysql": {}, "pgsql": {}}
	next, all := map[string]bool{}, map[string]bool{}
	for k := range ours {
		all[k] = true
	}
	for _, l := range p.Limits {
		k := l.Engine + ":" + l.User
		if l.Connections > 0 || l.Seconds > 0 {
			next[k], all[k] = true, true
		} else if !ours[k] {
			continue
		}
		want[l.Engine][l.User] = l
	}
	if len(all) == 0 {
		return nil, nil
	}
	// Written down first: a limit half set is still ours to take off.
	if err := saveDBLimits(all); err != nil {
		return nil, err
	}
	var errs []error
	if len(want["mysql"]) > 0 {
		errs = append(errs, mysqlLimits(ctx, want["mysql"]))
	}
	if len(want["pgsql"]) > 0 {
		errs = append(errs, pgLimits(ctx, want["pgsql"]))
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return nil, saveDBLimits(next)
}

func saveDBLimits(m map[string]bool) error {
	b, _ := json.Marshal(m)
	if err := os.WriteFile(dbLimitsState+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(dbLimitsState+".tmp", dbLimitsState)
}

func mysqlLimits(ctx context.Context, want map[string]DBLimit) error {
	timed := !isMySQL()
	col := "0"
	if timed {
		col = "max_statement_time"
	}
	out, err := mysqlExec(ctx, "SELECT HEX(User), HEX(Host), max_user_connections, "+col+" FROM mysql.user;\n")
	if err != nil {
		return err
	}
	var have []dbAccount
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Split(l, "\t")
		if len(f) != 4 {
			continue
		}
		user, err1 := unhex(f[0])
		host, err2 := unhex(f[1])
		n, err3 := strconv.Atoi(f[2])
		if err1 == nil && err2 == nil && err3 == nil && host != "" { // a role has no host
			have = append(have, dbAccount{user, host, n, f[3]})
		}
	}
	if sql := mysqlLimitSQL(have, want, timed); sql != "" {
		_, err = mysqlExec(ctx, sql)
	}
	return err
}

func mysqlLimitSQL(have []dbAccount, want map[string]DBLimit, timed bool) string {
	var sql strings.Builder
	for _, a := range have {
		w, ok := want[a.user]
		if !ok {
			continue
		}
		t, _ := strconv.ParseFloat(a.time, 64)
		if a.conns == w.Connections && (!timed || t == float64(w.Seconds)) {
			continue
		}
		fmt.Fprintf(&sql, "ALTER USER %s@%s WITH MAX_USER_CONNECTIONS %d", myLit(a.user), myLit(a.host), w.Connections)
		if timed {
			fmt.Fprintf(&sql, " MAX_STATEMENT_TIME %d", w.Seconds)
		}
		sql.WriteString(";\n")
	}
	return sql.String()
}

func pgLimits(ctx context.Context, want map[string]DBLimit) error {
	out, err := pgExec(ctx, `SELECT rolname, rolconnlimit, coalesce((SELECT substr(c, 19) FROM unnest(rolconfig) c WHERE c LIKE 'statement\_timeout=%'), '') FROM pg_roles WHERE NOT rolsuper;`+"\n")
	if err != nil {
		return err
	}
	var have []dbAccount
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Split(l, "|")
		if len(f) != 3 {
			continue
		}
		if n, err := strconv.Atoi(f[1]); err == nil {
			have = append(have, dbAccount{user: f[0], conns: n, time: f[2]})
		}
	}
	if sql := pgLimitSQL(have, want); sql != "" {
		_, err = pgExec(ctx, sql)
	}
	return err
}

func pgLimitSQL(have []dbAccount, want map[string]DBLimit) string {
	var sql strings.Builder
	for _, a := range have {
		w, ok := want[a.user]
		if !ok {
			continue
		}
		n, t := -1, ""
		if w.Connections > 0 {
			n = w.Connections
		}
		if w.Seconds > 0 {
			t = strconv.Itoa(w.Seconds) + "s"
		}
		if a.conns != n {
			fmt.Fprintf(&sql, "ALTER ROLE \"%s\" CONNECTION LIMIT %d;\n", a.user, n)
		}
		switch {
		case a.time == t:
		case t == "":
			fmt.Fprintf(&sql, "ALTER ROLE \"%s\" RESET statement_timeout;\n", a.user)
		default:
			fmt.Fprintf(&sql, "ALTER ROLE \"%s\" SET statement_timeout = '%s';\n", a.user, t)
		}
	}
	return sql.String()
}
