package panel

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"strconv"
	"time"

	"sova/internal/agent"
)

// Databases: MariaDB/MySQL and PostgreSQL. Passwords are generated when not
// given, shown once and never stored by the panel.

type Database struct {
	Gen        string     `json:"-"`
	ID         int64      `json:"id"`
	Engine     string     `json:"engine"`
	Name       string     `json:"name"`
	UserID     *int64     `json:"user_id"`
	SiteID     *int64     `json:"site_id"`
	SiteDomain string     `json:"site_domain"`
	Comment    string     `json:"comment"`
	Size       int64      `json:"size"`
	CreatedAt  int64      `json:"created_at"`
	Importing  bool       `json:"importing"`
	Users      []DBUser   `json:"users"`
	Shared     bool       `json:"shared,omitempty"` // of a site shared with the one who asks
	Remote     []dbRemote `json:"remote"`           // addresses it may be used from
}

type DBUser struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

func genPassword() string {
	const abc = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"
	b := make([]byte, 20)
	for i := range b {
		n, _ := rand.Int(rand.Reader, big.NewInt(int64(len(abc))))
		b[i] = abc[n.Int64()]
	}
	return string(b)
}

func (s *Server) dbStatus(ctx context.Context) agent.DBStatus {
	var st agent.DBStatus
	_ = s.agent.Call(ctx, "db.status", nil, &st)
	return st
}

func engineInstalled(st agent.DBStatus, engine string) bool {
	if engine == "mysql" {
		return st.MySQL.Installed
	}
	return st.PgSQL.Installed
}

const dbCols = `d.id, d.engine, d.name, d.user_id, d.site_id, COALESCE(s.domain, ''), d.comment, d.created_at, d.gen
	FROM databases d LEFT JOIN sites s ON s.id = d.site_id `

func scanDB(row interface{ Scan(...any) error }) (*Database, error) {
	var d Database
	var uid, sid sql.NullInt64
	if err := row.Scan(&d.ID, &d.Engine, &d.Name, &uid, &sid, &d.SiteDomain, &d.Comment, &d.CreatedAt, &d.Gen); err != nil {
		return nil, err
	}
	if uid.Valid {
		d.UserID = &uid.Int64
	}
	if sid.Valid {
		d.SiteID = &sid.Int64
	}
	d.Users = []DBUser{}
	return &d, nil
}

func (s *Server) loadDBUsers(d *Database) {
	rows, err := s.db.Query(`SELECT id, name FROM db_users WHERE database_id = ? ORDER BY id`, d.ID)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var u DBUser
		if rows.Scan(&u.ID, &u.Name) == nil {
			d.Users = append(d.Users, u)
		}
	}
}

// dbFor loads a database the user may manage.
func (s *Server) dbFor(w http.ResponseWriter, r *http.Request) (*Database, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err == nil {
		d, err := scanDB(s.db.QueryRow(`SELECT `+dbCols+`WHERE d.id = ? AND d.trashed = 0`, id))
		u := userFrom(r)
		if err == nil && (u.IsAdmin() || (d.UserID != nil && *d.UserID == u.ID)) {
			s.loadDBUsers(d)
			return d, true
		}
	}
	apiError(w, 404, "not_found")
	return nil, false
}

func (s *Server) handleDatabases(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	ctx := r.Context()
	q := `SELECT ` + dbCols + `WHERE d.trashed = 0 `
	args := []any{}
	shared := s.sharedWith(u)
	if !u.IsAdmin() {
		q += `AND (d.user_id = ? `
		args = append(args, u.ID)
		if r.URL.Query().Get("shared") == "1" {
			for id, g := range shared {
				if g.Databases {
					q += `OR d.site_id = ? `
					args = append(args, id)
				}
			}
		}
		q += `) `
	}
	rows, err := s.db.Query(q+`ORDER BY d.name`, args...)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	list := []*Database{}
	for rows.Next() {
		if d, err := scanDB(rows); err == nil {
			list = append(list, d)
		}
	}
	rows.Close()
	st := s.dbStatus(ctx)
	sizes := s.dbSizes(ctx, st)
	importing, remote := s.importingDBs(), s.remoteLists()
	for _, d := range list {
		s.loadDBUsers(d)
		d.Shared = !u.IsAdmin() && (d.UserID == nil || *d.UserID != u.ID)
		d.Importing = importing[d.ID]
		d.Remote = append([]dbRemote{}, remote[d.ID]...)
		d.Size = sizes[d.Engine][d.Name]
	}
	host, v6 := detectIPs()
	if host == "" {
		host = v6
	}
	var installing []string
	trows, _ := s.db.Query(`SELECT params FROM tasks WHERE kind = 'db.install' AND status IN ('queued','running')`)
	for trows != nil && trows.Next() {
		var p string
		var x agent.DBInstallParams
		if trows.Scan(&p) == nil && json.Unmarshal([]byte(p), &x) == nil {
			installing = append(installing, x.Engine)
		}
	}
	if trows != nil {
		trows.Close()
	}
	writeJSON(w, 200, map[string]any{"status": st, "databases": list, "installing": installing,
		"remote": s.remoteSettings(), "client_ip": clientIP(r), "host": host})
}

// handleDBInstall queues installation of mysql, pgsql or phpmyadmin.
func (s *Server) handleDBInstall(w http.ResponseWriter, r *http.Request) {
	var in agent.DBInstallParams
	if !readJSON(w, r, &in) {
		return
	}
	if !agent.ValidEngine(in.Engine) && in.Engine != "phpmyadmin" {
		apiError(w, 400, "bad_request")
		return
	}
	// The agent refuses too; here the answer comes at once.
	if in.Engine == "mysql" && s.dbStatus(r.Context()).MySQL.Flavor == "mysql" {
		apiError(w, 409, "mysql_already_here")
		return
	}
	u := userFrom(r)
	id, err := s.enqueue("db.install", nil, u, in.Engine, in)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, u, "db.install", in.Engine, true, "")
	writeJSON(w, 202, map[string]int64{"task_id": id})
}

func (s *Server) taskDBInstall(ctx context.Context, params string, logf func(string, ...any)) error {
	var p agent.DBInstallParams
	if err := json.Unmarshal([]byte(params), &p); err != nil {
		return err
	}
	logf("installing %s", p.Engine)
	if p.Engine == "phpmyadmin" {
		return s.agent.CallTimeout(ctx, 30*time.Minute, "pma.install", nil, nil)
	}
	return s.agent.CallTimeout(ctx, 30*time.Minute, "db.install", p, nil)
}

type dbCreateInput struct {
	Engine   string `json:"engine"`
	Name     string `json:"name"`
	User     string `json:"user"`
	Password string `json:"password"`
	SiteID   *int64 `json:"site_id"`
	Comment  string `json:"comment"`
}

// agentDBError turns the agent's answer into an API error.
func agentDBError(w http.ResponseWriter, err error) {
	switch err.Error() {
	case agent.ErrDBExists.Error():
		apiError(w, 409, "db_exists")
	case agent.ErrDBUserExists.Error():
		apiError(w, 409, "dbuser_exists")
	default:
		apiError(w, 500, "agent_error", err.Error())
	}
}

// dbUserShared: the user has a database other than this one.
// Not knowing is an error, never "no": the user would be dropped with the
// other databases' access. The caller holds dbUsersMu until it has acted.
func (s *Server) dbUserShared(engine, user string, dbID int64) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM db_users WHERE engine = ? AND name = ? AND database_id <> ?`, engine, user, dbID).Scan(&n)
	return n > 0, err
}

// dbDropParams: users with other databases lose only this one.
func (s *Server) dbDropParams(engine, name string, dbID int64, users []string) (agent.DBDropParams, error) {
	p := agent.DBDropParams{Engine: engine, Name: name}
	for _, u := range users {
		shared, err := s.dbUserShared(engine, u, dbID)
		if err != nil {
			return p, err
		}
		if shared {
			p.Revoke = append(p.Revoke, u)
		} else {
			p.Users = append(p.Users, u)
		}
	}
	return p, nil
}

// makeDB has the engine create a database and its user. An answer that was
// lost leaves it unknown whether they were made: then what was made is
// removed again, or, where that fails too, unsure says the panel's record
// must stay. Neither name may be in the engine before, so nothing that is
// not ours is ever removed.
func (s *Server) makeDB(ctx context.Context, p agent.DBCreateParams) (unsure bool, err error) {
	var had agent.DBExistsResult
	if err := s.agent.CallTimeout(ctx, time.Minute, "db.exists", agent.DBParams{Engine: p.Engine, Name: p.Name, User: p.User}, &had); err != nil {
		return false, err
	}
	if had.Database {
		return false, agent.ErrDBExists
	}
	if had.User {
		return false, agent.ErrDBUserExists
	}
	err = s.agent.CallTimeout(ctx, 2*time.Minute, "db.create", p, nil)
	if err == nil || err.Error() == agent.ErrDBExists.Error() || err.Error() == agent.ErrDBUserExists.Error() {
		return false, err
	}
	back := context.Background()
	for try := 0; ; try++ {
		if s.agent.CallTimeout(back, time.Minute, "db.drop", agent.DBDropParams{Engine: p.Engine, Name: p.Name, Users: []string{p.User}}, nil) == nil {
			return false, err
		}
		if try == 2 {
			return true, err
		}
		time.Sleep(3 * time.Second)
	}
}

func (s *Server) dbNamesFree(engine, db, user string) string {
	var n int
	if db != "" {
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM databases WHERE engine = ? AND name = ? AND trashed = 1`, engine, db).Scan(&n)
		if n > 0 {
			return "name_in_trash"
		}
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM databases WHERE engine = ? AND name = ?`, engine, db).Scan(&n)
		if n > 0 {
			return "db_exists"
		}
	}
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM db_users WHERE engine = ? AND name = ?`, engine, user).Scan(&n)
	if n > 0 {
		return "dbuser_exists"
	}
	return ""
}

func (s *Server) handleDBCreate(w http.ResponseWriter, r *http.Request) {
	var in dbCreateInput
	if !readJSON(w, r, &in) {
		return
	}
	if err := s.checkLimit(userFrom(r), "databases"); err != nil {
		limitError(w, err)
		return
	}
	u := userFrom(r)
	ctx := r.Context()
	if in.User == "" {
		in.User = in.Name
	}
	switch {
	case !agent.ValidEngine(in.Engine):
		apiError(w, 400, "bad_request")
		return
	case !agent.ValidDBName(in.Name):
		apiError(w, 400, "invalid_db_name")
		return
	case !agent.ValidDBUser(in.User):
		apiError(w, 400, "invalid_db_user")
		return
	case in.Password != "" && !agent.ValidDBPassword(in.Password):
		apiError(w, 400, "invalid_db_password")
		return
	case len(in.Comment) > 200:
		apiError(w, 400, "bad_request")
		return
	}
	if in.SiteID != nil && !s.canSeeSite(u, *in.SiteID) {
		apiError(w, 400, "bad_request")
		return
	}
	if !engineInstalled(s.dbStatus(ctx), in.Engine) {
		apiError(w, 409, "engine_not_installed")
		return
	}
	if code := s.dbNamesFree(in.Engine, in.Name, in.User); code != "" {
		apiError(w, 409, code)
		return
	}
	pass := in.Password
	if pass == "" {
		pass = genPassword()
	}
	var owner any
	if !u.IsAdmin() {
		owner = u.ID
	} else if in.SiteID != nil {
		// A database made for a site belongs to whoever manages the site.
		var pu sql.NullInt64
		_ = s.db.QueryRow(`SELECT u.panel_user_id `+siteFrom+`WHERE s.id = ?`, *in.SiteID).Scan(&pu)
		if pu.Valid {
			owner = pu.Int64
		}
	}
	// The panel records the database first, then the engine makes it: a
	// database never exists in the engine without the panel knowing, and the
	// record holds the names against a second create meanwhile. When the
	// engine fails, the record goes again.
	id, err := s.recordDB(in, owner)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	p := agent.DBCreateParams{Engine: in.Engine, Name: in.Name, User: in.User, Password: pass}
	if unsure, err := s.makeDB(ctx, p); err != nil {
		if !unsure {
			_, _ = s.db.Exec(`DELETE FROM databases WHERE id = ?`, id)
		}
		s.audit(r, u, "db.create", in.Engine+":"+in.Name, false, err.Error())
		agentDBError(w, err)
		return
	}
	go s.applyDBLimits(context.WithoutCancel(ctx))
	s.audit(r, u, "db.create", in.Engine+":"+in.Name, true, "user "+in.User)
	writeJSON(w, 201, map[string]any{"id": id, "user": in.User, "password": pass})
}

func (s *Server) recordDB(in dbCreateInput, owner any) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO databases (engine, name, user_id, site_id, comment) VALUES (?,?,?,?,?)`, in.Engine, in.Name, owner, in.SiteID, in.Comment)
	if err != nil {
		return 0, err
	}
	id, _ := res.LastInsertId()
	if _, err := tx.Exec(`INSERT INTO db_users (database_id, engine, name) VALUES (?,?,?)`, id, in.Engine, in.User); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

func (s *Server) handleDBUpdate(w http.ResponseWriter, r *http.Request) {
	d, ok := s.dbFor(w, r)
	if !ok {
		return
	}
	var in struct {
		SiteID  *int64  `json:"site_id"`
		Comment *string `json:"comment"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	u := userFrom(r)
	if in.SiteID != nil {
		if *in.SiteID == 0 {
			_, _ = s.db.Exec(`UPDATE databases SET site_id = NULL WHERE id = ?`, d.ID)
		} else if s.canSeeSite(u, *in.SiteID) {
			_, _ = s.db.Exec(`UPDATE databases SET site_id = ? WHERE id = ?`, *in.SiteID, d.ID)
		} else {
			apiError(w, 400, "bad_request")
			return
		}
	}
	if in.Comment != nil {
		if len(*in.Comment) > 200 {
			apiError(w, 400, "bad_request")
			return
		}
		_, _ = s.db.Exec(`UPDATE databases SET comment = ? WHERE id = ?`, *in.Comment, d.ID)
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleDBUserAdd(w http.ResponseWriter, r *http.Request) {
	d, ok := s.dbFor(w, r)
	if !ok {
		return
	}
	var in struct {
		Name     string `json:"name"`
		Password string `json:"password"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if !agent.ValidDBUser(in.Name) {
		apiError(w, 400, "invalid_db_user")
		return
	}
	if in.Password != "" && !agent.ValidDBPassword(in.Password) {
		apiError(w, 400, "invalid_db_password")
		return
	}
	if code := s.dbNamesFree(d.Engine, "", in.Name); code != "" {
		apiError(w, 409, code)
		return
	}
	pass := in.Password
	if pass == "" {
		pass = genPassword()
	}
	p := agent.DBCreateParams{Engine: d.Engine, Name: d.Name, User: in.Name, Password: pass, AddUser: true}
	if len(d.Users) > 0 {
		p.Owner = d.Users[0].Name
	}
	u := userFrom(r)
	if err := s.agent.CallTimeout(r.Context(), 2*time.Minute, "db.create", p, nil); err != nil {
		s.audit(r, u, "db.user_add", d.Name, false, err.Error())
		agentDBError(w, err)
		return
	}
	res, err := s.db.Exec(`INSERT INTO db_users (database_id, engine, name) VALUES (?,?,?)`, d.ID, d.Engine, in.Name)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	id, _ := res.LastInsertId()
	_, _ = s.syncRemote(context.WithoutCancel(r.Context()), false)
	go s.applyDBLimits(context.WithoutCancel(r.Context()))
	s.audit(r, u, "db.user_add", d.Name, true, "user "+in.Name)
	writeJSON(w, 201, map[string]any{"id": id, "user": in.Name, "password": pass})
}

func (s *Server) dbUserFor(w http.ResponseWriter, r *http.Request, d *Database) (*DBUser, bool) {
	uid, _ := strconv.ParseInt(r.PathValue("uid"), 10, 64)
	for i := range d.Users {
		if d.Users[i].ID == uid {
			return &d.Users[i], true
		}
	}
	apiError(w, 404, "not_found")
	return nil, false
}

func (s *Server) handleDBUserPassword(w http.ResponseWriter, r *http.Request) {
	d, ok := s.dbFor(w, r)
	if !ok {
		return
	}
	x, ok := s.dbUserFor(w, r, d)
	if !ok {
		return
	}
	var in struct {
		Password string `json:"password"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Password != "" && !agent.ValidDBPassword(in.Password) {
		apiError(w, 400, "invalid_db_password")
		return
	}
	pass := in.Password
	if pass == "" {
		pass = genPassword()
	}
	u := userFrom(r)
	if err := s.agent.CallTimeout(r.Context(), time.Minute, "db.password", agent.DBParams{Engine: d.Engine, User: x.Name, Password: pass}, nil); err != nil {
		s.audit(r, u, "db.user_password", x.Name, false, err.Error())
		agentDBError(w, err)
		return
	}
	// The old password must not go on working from outside.
	_, _ = s.syncRemote(context.WithoutCancel(r.Context()), false)
	s.audit(r, u, "db.user_password", x.Name, true, "")
	writeJSON(w, 200, map[string]any{"user": x.Name, "password": pass})
}

func (s *Server) handleDBUserDelete(w http.ResponseWriter, r *http.Request) {
	d, ok := s.dbFor(w, r)
	if !ok {
		return
	}
	x, ok := s.dbUserFor(w, r, d)
	if !ok {
		return
	}
	u := userFrom(r)
	action := "db.user_drop"
	s.dbUsersMu.Lock()
	defer s.dbUsersMu.Unlock()
	shared, err := s.dbUserShared(d.Engine, x.Name, d.ID)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	if shared {
		action = "db.revoke" // it keeps its other databases
	}
	if err := s.agent.CallTimeout(r.Context(), 5*time.Minute, action, agent.DBParams{Engine: d.Engine, Name: d.Name, User: x.Name}, nil); err != nil {
		s.audit(r, u, "db.user_delete", x.Name, false, err.Error())
		agentDBError(w, err)
		return
	}
	if _, err := s.db.Exec(`DELETE FROM db_users WHERE id = ?`, x.ID); err != nil {
		apiError(w, 500, "internal")
		return
	}
	_, _ = s.syncRemote(context.WithoutCancel(r.Context()), false)
	s.audit(r, u, "db.user_delete", x.Name, true, fmt.Sprintf("database %s", d.Name))
	writeJSON(w, 200, map[string]bool{"ok": true})
}
