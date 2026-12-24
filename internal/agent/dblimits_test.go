package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDBLimitSQL(t *testing.T) {
	have := []dbAccount{{"shop", "localhost", 0, "0.000000"}, {"shop", "10.0.0.%", 20, "30.000000"}, {"root", "localhost", 0, "0"}, {"free", "localhost", 9, "5.000000"}}
	want := map[string]DBLimit{"shop": {Connections: 20, Seconds: 30}, "free": {}}
	if got := mysqlLimitSQL(have, want, true); got != "ALTER USER 'shop'@'localhost' WITH MAX_USER_CONNECTIONS 20 MAX_STATEMENT_TIME 30;\nALTER USER 'free'@'localhost' WITH MAX_USER_CONNECTIONS 0 MAX_STATEMENT_TIME 0;\n" {
		t.Error(got)
	}
	if got := mysqlLimitSQL(have, map[string]DBLimit{"shop": {Connections: 20, Seconds: 30}}, false); got != "ALTER USER 'shop'@'localhost' WITH MAX_USER_CONNECTIONS 20;\n" {
		t.Error(got)
	}
	pg := []dbAccount{{user: "a", conns: -1}, {user: "b", conns: 20, time: "30s"}, {user: "c", conns: 5, time: "9s"}}
	if got := pgLimitSQL(pg, map[string]DBLimit{"a": {Connections: 20, Seconds: 30}, "b": {Connections: 20, Seconds: 30}, "c": {}}); got != "ALTER ROLE \"a\" CONNECTION LIMIT 20;\nALTER ROLE \"a\" SET statement_timeout = '30s';\nALTER ROLE \"c\" CONNECTION LIMIT -1;\nALTER ROLE \"c\" RESET statement_timeout;\n" {
		t.Error(got)
	}
	if (&DBLimitsParams{Limits: []DBLimit{{Engine: "mysql", User: "root", Connections: 1}}}).check() == nil {
		t.Error("root limited")
	}
}

// With SOVA_TEST_DBLIMITS=mysql,pgsql as root on a test server.
func TestDBLimitsLive(t *testing.T) {
	engines := os.Getenv("SOVA_TEST_DBLIMITS")
	if engines == "" {
		t.Skip("set SOVA_TEST_DBLIMITS as root on a test server")
	}
	ctx := context.Background()
	dbLimitsState = filepath.Join(t.TempDir(), "l.json")
	must := func(f func(context.Context, json.RawMessage) (any, error), p any) {
		t.Helper()
		b, _ := json.Marshal(p)
		if _, err := f(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	for _, e := range strings.Split(engines, ",") {
		const u = "t_lim"
		must(handleDBCreate, DBCreateParams{Engine: e, Name: u, User: u, Password: "Test-password-1"})
		defer must(handleDBDrop, DBDropParams{Engine: e, Name: u, Users: []string{u}})
		show := func() string {
			var out string
			var err error
			if e == "pgsql" {
				out, err = pgExec(ctx, "SELECT rolconnlimit, rolconfig FROM pg_roles WHERE rolname = 't_lim';\n")
			} else {
				out, err = mysqlExec(ctx, "SHOW CREATE USER t_lim@localhost;\n")
			}
			if err != nil {
				t.Fatal(err)
			}
			return strings.TrimSpace(out)
		}
		none := show()
		must(handleDBLimits, DBLimitsParams{Limits: []DBLimit{{Engine: e, User: u}}})
		if show() != none {
			t.Error("touched without a limit", show())
		}
		must(handleDBLimits, DBLimitsParams{Limits: []DBLimit{{Engine: e, User: u, Connections: 7, Seconds: 2}}})
		t.Log(e, show())
		if s := show(); !strings.Contains(s, "7") || !isMySQL() && !strings.Contains(s, "2") {
			t.Error("not set", s)
		}
		// A new password keeps the limits.
		set := show()
		must(handleDBUserPassword, DBParams{Engine: e, User: u, Password: "Test-password-1"})
		if e == "pgsql" && show() != set || !strings.Contains(show(), "7") {
			t.Error("lost with the password", show())
		}
		must(handleDBLimits, DBLimitsParams{Limits: []DBLimit{{Engine: e, User: u}}})
		if s := show(); strings.Contains(s, "MAX_") || e == "pgsql" && s != none {
			t.Error("not taken off", s)
		}
	}
}
