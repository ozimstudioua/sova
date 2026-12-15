package panel

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"sova/internal/agent"
)

// Databases used from other computers. An administrator lets a database
// server listen at all; whoever has a database names the addresses. The
// agent is told the whole state each time (agent/dbremote.go).

const remotePerDB = 30

type remoteSettings struct {
	MySQLPending bool `json:"mysql_pending,omitempty"`
	PgSQLPending bool `json:"pgsql_pending,omitempty"`
	MySQL        bool `json:"mysql"`
	PgSQL        bool `json:"pgsql"`
	// Where the servers listen, to show in the connection details.
	MySQLPort int `json:"mysql_port"`
	PgSQLPort int `json:"pgsql_port"`
}

type dbRemote struct {
	ID      int64  `json:"id"`
	Source  string `json:"source"`
	Comment string `json:"comment"`
}

func (s *Server) remoteSettings() (st remoteSettings) {
	s.getSetting("db_remote", &st)
	return st
}

// remoteLists gives every database's addresses.
func (s *Server) remoteLists() map[int64][]dbRemote {
	m := map[int64][]dbRemote{}
	rows, err := s.db.Query(`SELECT database_id, id, source, comment FROM db_remote ORDER BY id`)
	if err != nil {
		return m
	}
	defer rows.Close()
	for rows.Next() {
		var d int64
		var x dbRemote
		if rows.Scan(&d, &x.ID, &x.Source, &x.Comment) == nil {
			m[d] = append(m[d], x)
		}
	}
	return m
}

// remoteWanted: databases in the trash and those of switched off users have
// no way in from outside.
func (s *Server) remoteWanted(st remoteSettings) (agent.DBRemoteParams, error) {
	p := agent.DBRemoteParams{MySQL: st.MySQL, PgSQL: st.PgSQL, Access: []agent.DBRemoteAccess{}}
	rows, err := s.db.Query(`SELECT d.id, d.engine, d.name, r.source FROM db_remote r JOIN databases d ON d.id = r.database_id LEFT JOIN users u ON u.id = d.user_id
		WHERE d.trashed = 0 AND (d.user_id IS NULL OR u.status = 'active' AND u.trashed = 0) ORDER BY d.id, r.id`)
	if err != nil {
		return p, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		var x agent.DBRemoteAccess
		var source string
		if err := rows.Scan(&id, &x.Engine, &x.Name, &source); err != nil {
			rows.Close()
			return p, err
		}
		if n := len(ids); n == 0 || ids[n-1] != id {
			ids = append(ids, id)
			p.Access = append(p.Access, x)
		}
		last := &p.Access[len(p.Access)-1]
		last.Sources = append(last.Sources, source)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return p, err
	}
	for i, id := range ids {
		if p.Access[i].Users, err = s.column(`SELECT name FROM db_users WHERE database_id = ? ORDER BY id`, id); err != nil {
			return p, err
		}
	}
	return p, nil
}

// syncRemote makes the server as the panel's records say.
func (s *Server) syncRemote(ctx context.Context, restart bool) (agent.DBRemoteStatus, error) {
	var res agent.DBRemoteStatus
	s.remoteMu.Lock()
	defer s.remoteMu.Unlock()
	var used bool
	if s.getSetting("db_remote_used", &used); !used && !restart {
		return res, nil // never switched on
	}
	p, err := s.remoteWanted(s.remoteSettings())
	if err != nil {
		return res, err
	}
	p.Restart = restart
	err = s.agent.CallTimeout(ctx, 15*time.Minute, "db.remote", p, &res)
	if err == nil {
		err = errors.Join(remoteProblem(res.MySQL.Error), remoteProblem(res.PgSQL.Error))
	}
	if err != nil {
		s.log.Warn("remote access to databases", "err", err)
	}
	return res, err
}

func remoteProblem(text string) error {
	if text == "" {
		return nil
	}
	return errors.New(text)
}

// handleDBRemoteSwitch lets a database server listen to other computers, or
// stops it. The server restarts, which takes a few seconds.
func (s *Server) handleDBRemoteSwitch(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Engine string `json:"engine"`
		On     bool   `json:"on"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if !agent.ValidEngine(in.Engine) {
		apiError(w, 400, "bad_request")
		return
	}
	ctx := context.WithoutCancel(r.Context())
	if !engineInstalled(s.dbStatus(ctx), in.Engine) {
		apiError(w, 409, "engine_not_installed")
		return
	}
	for id := range s.importingDBs() {
		var engine string
		if s.db.QueryRow(`SELECT engine FROM databases WHERE id = ?`, id).Scan(&engine) == nil && engine == in.Engine {
			apiError(w, 409, "db_importing")
			return
		}
	}
	u := userFrom(r)
	s.remoteSwitchMu.Lock()
	defer s.remoteSwitchMu.Unlock()
	was := s.remoteSettings()
	st := was
	if in.Engine == "mysql" {
		st.MySQL, st.MySQLPending = in.On, true
	} else {
		st.PgSQL, st.PgSQLPending = in.On, true
	}
	if s.setSetting("db_remote_used", true) != nil || s.setSetting("db_remote", st) != nil {
		apiError(w, 500, "internal")
		return
	}
	longTransfer(w)
	res, err := s.syncRemote(ctx, true)
	got := res.MySQL
	if in.Engine == "pgsql" {
		got = res.PgSQL
	}
	what := in.Engine + " off"
	if in.On {
		what = in.Engine + " on"
	}
	// A failed shutdown must remain requested. Do not re-enable it on the next sync.
	if got.Error != "" {
		err = errors.New(got.Error)
	}
	if got.On != in.On && err == nil {
		err = errors.New("database server did not confirm the requested state")
	}
	if err != nil && (got.Error != "" || got.On != in.On || got.Port == 0) {
		if in.On && !got.On {
			_ = s.setSetting("db_remote", was)
			_, _ = s.syncRemote(ctx, true)
		}
		s.audit(r, u, "db.remote_switch", what, false, err.Error())
		apiError(w, 500, "agent_error", err.Error())
		return
	}
	if in.Engine == "mysql" {
		st.MySQLPending = false
	} else {
		st.PgSQLPending = false
	}
	if res.MySQL.Port > 0 {
		st.MySQLPort = res.MySQL.Port
	}
	if res.PgSQL.Port > 0 {
		st.PgSQLPort = res.PgSQL.Port
	}
	if err := s.setSetting("db_remote", st); err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.fwReapply(ctx, func(f string, a ...any) { s.log.Warn("firewall", "err", f, "args", a) })
	s.audit(r, u, "db.remote_switch", what, true, "")
	writeJSON(w, 200, map[string]any{"status": res})
}

func (s *Server) handleDBRemoteAdd(w http.ResponseWriter, r *http.Request) {
	d, ok := s.dbFor(w, r)
	if !ok {
		return
	}
	var in struct {
		Source  string `json:"source"`
		Comment string `json:"comment"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	st := s.remoteSettings()
	if d.Engine == "mysql" && !st.MySQL || d.Engine == "pgsql" && !st.PgSQL {
		apiError(w, 409, "db_remote_off")
		return
	}
	p, err := agent.RemoteSource(in.Source)
	if err != nil {
		apiError(w, 400, "invalid_db_source", err.Error())
		return
	}
	in.Comment = strings.TrimSpace(in.Comment)
	if len(in.Comment) > 200 {
		apiError(w, 400, "bad_request")
		return
	}
	source := agent.SourceText(p)
	res, err := s.db.Exec(`INSERT INTO db_remote (database_id, source, comment) SELECT ?1, ?2, ?3
		WHERE (SELECT COUNT(*) FROM db_remote WHERE database_id = ?1) < ?4 ON CONFLICT(database_id, source) DO UPDATE SET comment = excluded.comment`, d.ID, source, in.Comment, remotePerDB)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		apiError(w, 409, "db_remote_many", strconv.Itoa(remotePerDB))
		return
	}
	_, err = s.syncRemote(context.WithoutCancel(r.Context()), false)
	s.audit(r, userFrom(r), "db.remote_add", d.Engine+":"+d.Name, err == nil, source)
	if err != nil {
		apiError(w, 500, "agent_error", err.Error())
		return
	}
	writeJSON(w, 201, map[string]string{"source": source})
}

func (s *Server) handleDBRemoteDelete(w http.ResponseWriter, r *http.Request) {
	d, ok := s.dbFor(w, r)
	if !ok {
		return
	}
	var source string
	err := s.db.QueryRow(`DELETE FROM db_remote WHERE id = ? AND database_id = ? RETURNING source`, r.PathValue("rid"), d.ID).Scan(&source)
	if errors.Is(err, sql.ErrNoRows) {
		apiError(w, 404, "not_found")
		return
	}
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	_, err = s.syncRemote(context.WithoutCancel(r.Context()), false)
	s.audit(r, userFrom(r), "db.remote_delete", d.Engine+":"+d.Name, err == nil, source)
	if err != nil {
		apiError(w, 500, "agent_error", err.Error())
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}
