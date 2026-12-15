package panel

import (
	"context"
	"strings"
	"testing"

	"sova/internal/agent"
)

func TestDBRemote(t *testing.T) {
	s := testServer(t,
		`INSERT INTO users (id, login, role, password_hash) VALUES (7, 'olena', 'user', 'x'), (8, 'other', 'user', 'x')`,
		`INSERT INTO databases (id, engine, name, user_id) VALUES (10, 'mysql', 'shop', 7), (11, 'pgsql', 'blog', 7)`,
		`INSERT INTO db_users (database_id, engine, name) VALUES (10, 'mysql', 'shop')`)
	f := withAgent(t, s)
	f.data = map[string]any{"db.status": agent.DBStatus{MySQL: agent.DBEngineStatus{Installed: true, Active: true}},
		"db.remote": agent.DBRemoteStatus{MySQL: agent.DBRemoteEngine{On: true, Port: 3307}}}
	add := func(u *User, src, want string, code int) {
		t.Helper()
		if c, v := as(s.handleDBRemoteAdd, u, "POST", `{"source": "`+src+`"}`, "id", "10"); c != code || want != "" && v["error"] != want {
			t.Error(src, c, v)
		}
	}
	add(payUser, "203.0.113.7", "db_remote_off", 409)
	if _, err := s.syncRemote(context.Background(), false); err != nil || len(f.all("db.remote")) != 0 {
		t.Error("the agent is asked though it was never on", err)
	}
	if c, v := as(s.handleDBRemoteSwitch, payUser, "PUT", `{"engine": "mysql", "on": true}`); c != 200 {
		t.Fatal(c, v)
	}
	if st := s.remoteSettings(); !st.MySQL || st.PgSQL || st.MySQLPort != 3307 || !s.fwSpec(FWSettings{}, nil).DBRemote {
		t.Error(st)
	}
	add(payUser, "0.0.0.0/0", "invalid_db_source", 400)
	add(payOther, "203.0.113.7", "not_found", 404)
	add(payUser, "203.0.113.7", "", 201)
	add(payUser, "203.0.113.7/32", "", 201) // the same one
	last := func() string { l := f.all("db.remote"); return l[len(l)-1] }
	if want := `"access":[{"engine":"mysql","name":"shop","users":["shop"],"sources":["203.0.113.7"]}]`; !strings.Contains(last(), want) || strings.Contains(last(), "restart") {
		t.Error(last())
	}
	s.must(t, `UPDATE users SET status = 'disabled' WHERE id = 7`)
	s.accessChanged(context.Background())
	if !strings.Contains(last(), `"access":[]`) {
		t.Error("a switched off client gets in", last())
	}
	s.must(t, `UPDATE users SET status = 'active' WHERE id = 7`)
	s.must(t, `UPDATE databases SET trashed = 1 WHERE id = 10`)
	if p, err := s.remoteWanted(s.remoteSettings()); err != nil || len(p.Access) != 0 {
		t.Error("a database in the trash", p, err)
	}
	// One that could not be switched on is not shown as on.
	f.mu.Lock()
	f.data["db.remote"] = agent.DBRemoteStatus{PgSQL: agent.DBRemoteEngine{Error: "no TLS"}}
	f.data["db.status"] = agent.DBStatus{PgSQL: agent.DBEngineStatus{Installed: true, Active: true}}
	f.mu.Unlock()
	if c, _ := as(s.handleDBRemoteSwitch, payUser, "PUT", `{"engine": "pgsql", "on": true}`); c != 500 || s.remoteSettings().PgSQL {
		t.Error(c, s.remoteSettings())
	}
}

func TestRemoteSwitchRetry(t *testing.T) {
	for _, engine := range []string{"mysql", "pgsql"} {
		t.Run(engine, func(t *testing.T) {
			s := testServer(t)
			f := withAgent(t, s)
			if err := s.setSetting("db_remote", remoteSettings{MySQL: true, PgSQL: true}); err != nil {
				t.Fatal(err)
			}
			st := agent.DBEngineStatus{Installed: true, Active: true}
			f.data = map[string]any{"db.status": agent.DBStatus{MySQL: st, PgSQL: st}}
			for _, result := range []agent.DBRemoteEngine{
				{Error: "status unavailable"},
				{Port: 5432, Error: "change failed"},
				{}, // successful retry
			} {
				resp := agent.DBRemoteStatus{}
				if engine == "mysql" {
					resp.MySQL = result
				} else {
					resp.PgSQL = result
				}
				f.mu.Lock()
				f.data["db.remote"] = resp
				f.mu.Unlock()
				c, v := as(s.handleDBRemoteSwitch, payAdmin, "PUT", `{"engine":"`+engine+`","on":false}`)
				cfg := s.remoteSettings()
				pending, on := cfg.MySQLPending, cfg.MySQL
				if engine == "pgsql" {
					pending, on = cfg.PgSQLPending, cfg.PgSQL
				}
				want := 200
				if result.Error != "" {
					want = 500
				}
				if on || pending != (result.Error != "") || c != want {
					t.Fatal(result, c, v, cfg)
				}
			}
		})
	}
}
