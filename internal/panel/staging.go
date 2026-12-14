package panel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"sova/internal/agent"
)

// Test copies. A copy is a site of the same owner on a subdomain
// (test.example.com), closed with a password, with its own copies of the
// production site's databases (name_stg). Work happens on the copy: by hand,
// over FTP/SFTP, from Git; "push" then carries it to production, which is
// saved first in the owner's data/sova-snapshots and can be put back.

var stageLabelRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$`)

// ---- the password on a site ----

func (s *Server) handleSiteAuth(w http.ResponseWriter, r *http.Request) {
	x, ok := s.siteFor(w, r)
	if !ok {
		return
	}
	var in struct {
		User     string `json:"user"`
		Password string `json:"password"`
		Off      bool   `json:"off"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	u := userFrom(r)
	user, hash := "", ""
	if !in.Off {
		in.User = strings.TrimSpace(in.User)
		if !regexp.MustCompile(`^[A-Za-z0-9_.-]{1,32}$`).MatchString(in.User) {
			apiError(w, 400, "auth_invalid", "user")
			return
		}
		if len(in.Password) < 6 || len(in.Password) > 72 || strings.ContainsAny(in.Password, ":\r\n") {
			apiError(w, 400, "auth_invalid", "password")
			return
		}
		h, err := bcrypt.GenerateFromPassword([]byte(in.Password), 10)
		if err != nil {
			apiError(w, 500, "internal")
			return
		}
		user, hash = in.User, string(h)
	}
	if _, err := s.db.Exec(`UPDATE sites SET auth_user = ?, auth_hash = ?, updated_at = unixepoch() WHERE id = ?`, user, hash, x.ID); err != nil {
		apiError(w, 500, "internal")
		return
	}
	_, _ = s.enqueue("site.apply", &x.ID, u, x.Domain, nil)
	s.audit(r, u, "site.auth", x.Domain, true, map[bool]string{true: "off", false: "user " + user}[in.Off])
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// ---- pairs ----

// stagingPair finds production and its copy from either of them.
func (s *Server) stagingPair(x *Site) (prod, copy *Site) {
	load := func(q string, arg any) *Site {
		y, err := scanSite(s.db.QueryRow(`SELECT `+siteCols+siteFrom+q, arg))
		if err != nil {
			return nil
		}
		return y
	}
	if x.StagingOf != nil {
		return load(`WHERE s.id = ?`, *x.StagingOf), x
	}
	return x, load(`WHERE s.staging_of = ? ORDER BY s.id LIMIT 1`, x.ID)
}

type siteDB struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	User string `json:"user"`
}

// siteDBs lists a site's MySQL databases with the user of each. A failed
// read is an error, never an empty list: a copy "without databases" would
// go on with the files alone.
func (s *Server) siteDBs(siteID int64) ([]siteDB, error) {
	rows, err := s.db.Query(`SELECT d.id, d.name, COALESCE((SELECT MIN(u.name) FROM db_users u WHERE u.database_id = d.id), '')
		FROM databases d WHERE d.site_id = ? AND d.trashed = 0 AND d.engine = 'mysql' ORDER BY d.name`, siteID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []siteDB{}
	for rows.Next() {
		var d siteDB
		if err := rows.Scan(&d.ID, &d.Name, &d.User); err != nil {
			return nil, err
		}
		if d.User != "" {
			list = append(list, d)
		}
	}
	return list, rows.Err()
}

func stagedName(name string, max int) string {
	if len(name)+4 > max {
		name = strings.TrimRight(name[:max-4], "_")
	}
	return name + "_stg"
}

func (s *Server) siteHTTPS(x *Site) bool {
	return x.SSLNotAfter > time.Now().Unix() && x.SSLStatus != "removing"
}

func (s *Server) handleStaging(w http.ResponseWriter, r *http.Request) {
	x, ok := s.siteFor(w, r)
	if !ok {
		return
	}
	prod, cp := s.stagingPair(x)
	u := userFrom(r)
	out := map[string]any{"is_copy": x.StagingOf != nil, "dbs": []siteDB{}, "snapshots": []agent.Snapshot{}}
	brief := func(y *Site) map[string]any {
		return map[string]any{"id": y.ID, "domain": y.Domain, "status": y.Status, "auth_user": y.AuthUser, "https": s.siteHTTPS(y)}
	}
	if prod != nil && s.canSeeSite(u, prod.ID) {
		out["production"] = brief(prod)
		dbs, err := s.siteDBs(prod.ID)
		if err != nil {
			apiError(w, 500, "internal")
			return
		}
		out["dbs"] = dbs
		var snaps []agent.Snapshot
		if err := s.agent.CallTimeout(r.Context(), 30*time.Second, "site.snapshots",
			agent.SnapshotParams{Owner: prod.Owner, Domain: prod.Domain}, &snaps); err == nil && snaps != nil {
			out["snapshots"] = snaps
		}
	}
	if cp != nil {
		out["copy"] = brief(cp)
	}
	var running int64
	ids := []any{x.ID, x.ID}
	if prod != nil {
		ids[0] = prod.ID
	}
	if cp != nil {
		ids[1] = cp.ID
	}
	_ = s.db.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM tasks WHERE site_id IN (?, ?) AND kind LIKE 'staging.%' AND status IN ('queued', 'running')`, ids...).Scan(&running)
	out["running"] = running
	writeJSON(w, 200, out)
}

// handleStagingCreate makes the copy of a production site.
func (s *Server) handleStagingCreate(w http.ResponseWriter, r *http.Request) {
	x, ok := s.siteFor(w, r)
	if !ok {
		return
	}
	var in struct {
		Label string `json:"label"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	u := userFrom(r)
	in.Label = strings.ToLower(strings.TrimSpace(in.Label))
	if in.Label == "" {
		in.Label = "test"
	}
	switch {
	case x.StagingOf != nil:
		apiError(w, 409, "staging_is_copy")
		return
	case x.Status != "active":
		apiError(w, 409, "cms_site_not_ready")
		return
	case !stageLabelRe.MatchString(in.Label):
		apiError(w, 400, "staging_invalid")
		return
	}
	if _, cp := s.stagingPair(x); cp != nil {
		apiError(w, 409, "staging_exists", cp.Domain)
		return
	}
	if err := s.checkLimit(u, "sites"); err != nil {
		limitError(w, err)
		return
	}
	dbs, err := s.siteDBs(x.ID)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	for _, d := range dbs {
		if code := s.dbNamesFree("mysql", stagedName(d.Name, 64), stagedName(d.User, 32)); code != "" {
			apiError(w, 409, code, stagedName(d.Name, 64))
			return
		}
	}
	domain := in.Label + "." + x.Domain
	c := *x
	c.ID, c.Domain, c.DocRoot, c.WWW, c.Aliases, c.Enabled = 0, domain, domain, "none", []string{}, true
	if code, err := s.applyInput(r.Context(), &c, &siteInput{}); err != nil {
		apiError(w, 400, code, err.Error())
		return
	}
	if !s.domainsFree(w, u, domain) {
		return
	}
	pass := genPassword()[:12]
	hash, _ := bcrypt.GenerateFromPassword([]byte(pass), 10)
	// The copy and the tasks that publish and fill it: together or not at all.
	var task int64
	err = s.inTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`INSERT INTO sites (domain, sysuser_id, doc_root, www, mode, php_version, proxy_port, enabled, max_body_mb,
		memory_limit, upload_max, max_exec_time, max_children, show_errors, created_by, php_extra, auth_user, auth_hash, staging_of)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			c.Domain, x.OwnerID, c.DocRoot, c.WWW, c.Mode, c.PHPVersion, c.ProxyPort, true, c.MaxBodyMB,
			c.MemoryLimit, c.UploadMax, c.MaxExecTime, c.MaxChildren, c.ShowErrors, u.ID, phpJSON(c.PHP), "test", string(hash), x.ID)
		if err != nil {
			return errChanged
		}
		c.ID, _ = res.LastInsertId()
		if _, err := enqueueTx(tx, "site.apply", &c.ID, u, c.Domain, nil); err != nil {
			return err
		}
		task, err = enqueueTx(tx, "staging.sync", &c.ID, u, c.Domain, stageTask{Prod: x.ID, Copy: c.ID, Files: true, DB: true})
		return err
	})
	if errors.Is(err, errChanged) {
		apiError(w, 409, "name_taken", domain)
		return
	}
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.wakeFor("site.apply")
	s.wakeFor("staging.sync")
	// Its name in this server's DNS when the zone is here.
	if _, _, _, ok := s.zoneOf(c.Domain); ok {
		s.siteDNS(&c, u)
	}
	s.audit(r, u, "staging.create", c.Domain, true, "copy of "+x.Domain)
	writeJSON(w, 201, map[string]any{"id": c.ID, "domain": c.Domain, "user": "test", "password": pass, "task": task})
}

type stageTask struct {
	Prod  int64 `json:"prod"`
	Copy  int64 `json:"copy"`
	Push  bool  `json:"push"`
	Files bool  `json:"files"`
	DB    bool  `json:"db"`
}

// handleStagingSync refreshes the copy from production, or pushes the copy
// onto production.
func (s *Server) handleStagingSync(w http.ResponseWriter, r *http.Request) {
	x, ok := s.siteFor(w, r)
	if !ok {
		return
	}
	var in struct {
		Push  bool `json:"push"`
		Files bool `json:"files"`
		DB    bool `json:"db"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	u := userFrom(r)
	prod, cp := s.stagingPair(x)
	switch {
	case prod == nil || cp == nil || !s.canSeeSite(u, prod.ID) || !s.canSeeSite(u, cp.ID):
		apiError(w, 404, "not_found")
		return
	case !in.Files && !in.DB:
		apiError(w, 400, "bad_request")
		return
	case prod.Status != "active" || cp.Status != "active":
		apiError(w, 409, "cms_site_not_ready")
		return
	}
	var busy int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM tasks WHERE site_id IN (?, ?) AND kind LIKE 'staging.%' AND status IN ('queued', 'running')`, prod.ID, cp.ID).Scan(&busy)
	if busy > 0 {
		apiError(w, 409, "staging_busy")
		return
	}
	target := cp
	if in.Push {
		target = prod
	}
	id, err := s.enqueue("staging.sync", &target.ID, u, target.Domain, stageTask{Prod: prod.ID, Copy: cp.ID, Push: in.Push, Files: in.Files, DB: in.DB})
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	what := map[bool]string{true: "push to " + prod.Domain, false: "refresh from " + prod.Domain}[in.Push]
	s.audit(r, u, "staging.sync", cp.Domain, true, fmt.Sprintf("%s (files %v, databases %v)", what, in.Files, in.DB))
	writeJSON(w, 202, map[string]any{"task": id})
}

func (s *Server) handleStagingRestore(w http.ResponseWriter, r *http.Request) {
	x, ok := s.siteFor(w, r)
	if !ok {
		return
	}
	var in struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	u := userFrom(r)
	prod, _ := s.stagingPair(x)
	if prod == nil || !s.canSeeSite(u, prod.ID) {
		apiError(w, 404, "not_found")
		return
	}
	if !regexp.MustCompile(`^[0-9]{8}-[0-9]{6}$`).MatchString(in.Name) {
		apiError(w, 400, "bad_request")
		return
	}
	id, err := s.enqueue("staging.restore", &prod.ID, u, prod.Domain, map[string]any{"site": prod.ID, "name": in.Name})
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, u, "staging.restore", prod.Domain, true, in.Name)
	writeJSON(w, 202, map[string]any{"task": id})
}

// handleStagingDelete removes the copy with its files and databases.
func (s *Server) handleStagingDelete(w http.ResponseWriter, r *http.Request) {
	x, ok := s.siteFor(w, r)
	if !ok {
		return
	}
	u := userFrom(r)
	_, cp := s.stagingPair(x)
	if cp == nil || !s.canSeeSite(u, cp.ID) {
		apiError(w, 404, "not_found")
		return
	}
	if other := s.docRootShared(cp.OwnerID, cp.ID, cp.DocRoot); other != "" {
		apiError(w, 409, "doc_root_shared", other)
		return
	}
	_, _ = s.db.Exec(`UPDATE sites SET status = 'deleting' WHERE id = ?`, cp.ID)
	_, _ = s.enqueue("staging.delete", &cp.ID, u, cp.Domain, nil)
	s.audit(r, u, "staging.delete", cp.Domain, true, "")
	writeJSON(w, 202, map[string]bool{"ok": true})
}

// ---- tasks ----

func (s *Server) taskStagingSync(ctx context.Context, params string, logf func(string, ...any)) error {
	var t stageTask
	if err := json.Unmarshal([]byte(params), &t); err != nil {
		return err
	}
	load := func(id int64) (*Site, error) {
		return scanSite(s.db.QueryRow(`SELECT `+siteCols+siteFrom+`WHERE s.id = ?`, id))
	}
	prod, err := load(t.Prod)
	if err != nil {
		return errors.New("the production site no longer exists")
	}
	cp, err := load(t.Copy)
	if err != nil || cp.StagingOf == nil || *cp.StagingOf != prod.ID {
		return errors.New("the test copy no longer exists")
	}
	if cp.OwnerID != prod.OwnerID {
		return errors.New("the copy and the site belong to different owners")
	}
	from, to := prod, cp
	if t.Push {
		from, to = cp, prod
	}
	p := agent.StageParams{
		Owner: prod.Owner, FromDir: from.DocRoot, ToDir: to.DocRoot, FromDomain: from.Domain, ToDomain: to.Domain,
		FromHTTPS: s.siteHTTPS(from), ToHTTPS: s.siteHTTPS(to), Files: t.Files, Push: t.Push,
	}
	type pair struct {
		prod siteDB
		name string
		user string
	}
	var pairs []pair
	if t.DB {
		copyDBs := map[string]bool{}
		cdbs, err := s.siteDBs(cp.ID)
		if err != nil {
			return fmt.Errorf("the copy's databases: %w", err)
		}
		for _, d := range cdbs {
			copyDBs[d.Name] = true
		}
		pdbs, err := s.siteDBs(prod.ID)
		if err != nil {
			return fmt.Errorf("the site's databases: %w", err)
		}
		for _, d := range pdbs {
			pr := pair{prod: d, name: stagedName(d.Name, 64), user: stagedName(d.User, 32)}
			if t.Push && !copyDBs[pr.name] {
				logf("database %s has no copy: left as it is", d.Name)
				continue
			}
			if !t.Push && !copyDBs[pr.name] {
				if code := s.dbNamesFree("mysql", pr.name, pr.user); code != "" {
					return fmt.Errorf("database %s: %s", pr.name, code)
				}
			}
			pairs = append(pairs, pr)
			if t.Push {
				p.DBs = append(p.DBs, agent.StageDB{From: pr.name, To: d.Name, FromUser: pr.user, ToUser: d.User})
			} else {
				p.DBs = append(p.DBs, agent.StageDB{From: d.Name, To: pr.name, FromUser: d.User, ToUser: pr.user})
			}
		}
		if len(p.DBs) == 0 {
			logf("no MySQL databases are linked to %s: only files are copied (link a database to the site under Databases)", prod.Domain)
		}
	}
	if !p.Files && len(p.DBs) == 0 {
		return errors.New("nothing to copy")
	}
	if t.Push {
		logf("carrying %s onto %s", cp.Domain, prod.Domain)
	} else {
		logf("copying %s into %s", prod.Domain, cp.Domain)
	}
	var res agent.StageResult
	var quiet *quietDir
	if p.Files {
		quiet = s.panelWriting(prod.Owner, "www/"+siteFolderOf(to.DocRoot, to.Domain), "staging")
	}
	err = s.agent.CallTimeout(ctx, 6*time.Hour, "site.stage", p, &res)
	s.panelWrote(prod.Owner, quiet, true)
	for _, st := range res.Steps {
		logf("%s", st)
	}
	if !t.Push {
		var owner sql.NullInt64
		_ = s.db.QueryRow(`SELECT panel_user_id FROM sysusers WHERE id = ?`, prod.OwnerID).Scan(&owner)
		for _, pr := range pairs {
			var n int
			_ = s.db.QueryRow(`SELECT COUNT(*) FROM databases WHERE engine = 'mysql' AND name = ?`, pr.name).Scan(&n)
			if n > 0 {
				continue
			}
			if err != nil {
				// A failed first copy leaves no databases behind.
				_ = s.agent.CallTimeout(context.Background(), 5*time.Minute, "db.drop", agent.DBDropParams{Engine: "mysql", Name: pr.name, Users: []string{pr.user}}, nil)
				continue
			}
			r, e := s.db.Exec(`INSERT INTO databases (engine, name, user_id, site_id, comment) VALUES ('mysql', ?, ?, ?, ?)`, pr.name, owner, cp.ID, "copy of "+pr.prod.Name)
			if e != nil {
				continue
			}
			id, _ := r.LastInsertId()
			_, _ = s.db.Exec(`INSERT INTO db_users (database_id, engine, name) VALUES (?, 'mysql', ?)`, id, pr.user)
		}
	}
	if err != nil {
		return err
	}
	if res.Snapshot != "" {
		logf("if something is wrong, put %s back as it was: Test copy → Saved versions → %s", prod.Domain, res.Snapshot)
	}
	return nil
}

func (s *Server) taskStagingRestore(ctx context.Context, params string, logf func(string, ...any)) error {
	var t struct {
		Site int64  `json:"site"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal([]byte(params), &t); err != nil {
		return err
	}
	x, err := scanSite(s.db.QueryRow(`SELECT `+siteCols+siteFrom+`WHERE s.id = ?`, t.Site))
	if err != nil {
		return errors.New("the site no longer exists")
	}
	var dbs []string
	list, err := s.siteDBs(x.ID)
	if err != nil {
		return fmt.Errorf("the site's databases: %w", err)
	}
	for _, d := range list {
		dbs = append(dbs, d.Name)
	}
	logf("putting %s back as it was at %s", x.Domain, t.Name)
	var res struct{ Steps []string }
	quiet := s.panelWriting(x.Owner, "www/"+siteFolderOf(x.DocRoot, x.Domain), "restore")
	err = s.agent.CallTimeout(ctx, 6*time.Hour, "site.restore", agent.SnapshotParams{Owner: x.Owner, Domain: x.Domain, Dir: x.DocRoot, Name: t.Name, DBs: dbs}, &res)
	s.panelWrote(x.Owner, quiet, true)
	for _, st := range res.Steps {
		logf("%s", st)
	}
	return err
}

func (s *Server) taskStagingDelete(ctx context.Context, siteID int64, logf func(string, ...any)) error {
	x, err := scanSite(s.db.QueryRow(`SELECT `+siteCols+siteFrom+`WHERE s.id = ?`, siteID))
	if err != nil {
		return nil
	}
	if x.StagingOf == nil {
		return errors.New("not a test copy")
	}
	sdbs, err := s.siteDBs(x.ID)
	if err != nil {
		return fmt.Errorf("the copy's databases: %w", err)
	}
	for _, d := range sdbs {
		var users []string
		rows, err := s.db.Query(`SELECT name FROM db_users WHERE database_id = ?`, d.ID)
		if err != nil {
			return fmt.Errorf("database %s: %w", d.Name, err)
		}
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				rows.Close()
				return fmt.Errorf("database %s: %w", d.Name, err)
			}
			users = append(users, n)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return fmt.Errorf("database %s: %w", d.Name, err)
		}
		if err := s.dropDB(ctx, d.Name, d.ID, users); err != nil {
			return fmt.Errorf("database %s: %w", d.Name, err)
		}
		logf("database %s removed", d.Name)
	}
	p, _ := json.Marshal(agent.SiteRemoveParams{ID: x.ID, Domain: x.Domain, User: x.Owner, DocRoot: x.DocRoot, RemoveFiles: true})
	return s.runSiteDelete(ctx, siteID, string(p), logf)
}

// dropDB removes a test copy's database, in the engine and from the list.
func (s *Server) dropDB(ctx context.Context, name string, id int64, users []string) error {
	s.dbUsersMu.Lock()
	defer s.dbUsersMu.Unlock()
	p, err := s.dbDropParams("mysql", name, id, users)
	if err != nil {
		return err
	}
	if err := s.agent.CallTimeout(ctx, 5*time.Minute, "db.drop", p, nil); err != nil {
		return err
	}
	_, err = s.db.Exec(`DELETE FROM databases WHERE id = ?`, id)
	return err
}
