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
	"sync"
	"time"

	"sova/internal/agent"
	"sova/internal/fsop"
)

// One-click CMS installs. The request checks the site and makes the
// administrator's password, which the page shows once; the task makes the
// database and runs the installer in the agent. Passwords never go into the
// task's stored parameters: they wait in memory under a random key.

var cmsShort = map[string]string{"wordpress": "wp", "joomla": "jml", "opencart": "oc", "drupal": "dr"}

type cmsSecret struct{ admin, db string }

var cmsSecrets sync.Map // key → cmsSecret

type cmsTask struct {
	SiteID int64  `json:"site_id"`
	Key    string `json:"key"`
	CMS    string `json:"cms"`
	Title  string `json:"title"`
	Lang   string `json:"lang"`
	Login  string `json:"login"`
	Email  string `json:"email"`
	DBName string `json:"db_name"`
}

var nonDBChars = regexp.MustCompile(`[^a-z0-9]+`)

// cmsDBName picks a free name like wp_shop_example_com.
func (s *Server) cmsDBName(cms, domain string) string {
	base := cmsShort[cms] + "_" + strings.Trim(nonDBChars.ReplaceAllString(strings.ToLower(domain), "_"), "_")
	if len(base) > 26 {
		base = strings.TrimRight(base[:26], "_")
	}
	name := base
	for i := 0; i < 20; i++ {
		if s.dbNamesFree("mysql", name, name) == "" {
			return name
		}
		name = base + "_" + randomSuffix(4)
	}
	return ""
}

func randomSuffix(n int) string {
	return strings.ToLower(genPassword()[:n])
}

func (s *Server) handleCMSInstall(w http.ResponseWriter, r *http.Request) {
	x, ok := s.siteFor(w, r)
	if !ok {
		return
	}
	var in struct {
		CMS   string `json:"cms"`
		Title string `json:"title"`
		Lang  string `json:"lang"`
		Login string `json:"login"`
		Email string `json:"email"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	u := userFrom(r)
	in.Title, in.Login, in.Email = strings.TrimSpace(in.Title), strings.TrimSpace(in.Login), strings.ToLower(strings.TrimSpace(in.Email))
	switch {
	case agent.CMSList[in.CMS] == nil:
		apiError(w, 400, "bad_request")
		return
	case x.Mode != "php_fpm" && x.Mode != "apache":
		apiError(w, 409, "cms_needs_php")
		return
	case x.Status != "active":
		apiError(w, 409, "cms_site_not_ready")
		return
	case in.Title == "" || len(in.Title) > 120 || strings.ContainsAny(in.Title, "\r\n"):
		apiError(w, 400, "cms_invalid", "title")
		return
	case !regexp.MustCompile(`^[A-Za-z0-9_.@-]{3,60}$`).MatchString(in.Login):
		apiError(w, 400, "cms_invalid", "login")
		return
	case !agent.ValidMailAddress(in.Email):
		apiError(w, 400, "cms_invalid", "email")
		return
	}
	if in.Lang != "en" {
		in.Lang = "uk"
	}
	if err := s.checkLimit(u, "databases"); err != nil {
		limitError(w, err)
		return
	}
	if !engineInstalled(s.dbStatus(r.Context()), "mysql") {
		apiError(w, 409, "cms_needs_mysql")
		return
	}
	var busy int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM tasks WHERE site_id = ? AND kind = 'cms.install' AND status IN ('queued', 'running')`, x.ID).Scan(&busy)
	if busy > 0 {
		apiError(w, 409, "cms_site_busy")
		return
	}
	name := s.cmsDBName(in.CMS, x.Domain)
	if name == "" {
		apiError(w, 409, "dbname_exists")
		return
	}
	adminPass, key := genPassword(), genPassword()
	cmsSecrets.Store(key, cmsSecret{admin: adminPass, db: genPassword()})
	t := cmsTask{SiteID: x.ID, Key: key, CMS: in.CMS, Title: in.Title, Lang: in.Lang, Login: in.Login, Email: in.Email, DBName: name}
	id, err := s.enqueue("cms.install", &x.ID, u, x.Domain, t)
	if err != nil {
		cmsSecrets.Delete(key)
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, u, "cms.install", x.Domain, true, in.CMS)
	writeJSON(w, 202, map[string]any{"task": id, "login": in.Login, "password": adminPass, "database": name})
}

func (s *Server) taskCMSInstall(ctx context.Context, siteID int64, params string, logf func(string, ...any)) error {
	var t cmsTask
	if err := json.Unmarshal([]byte(params), &t); err != nil {
		return err
	}
	v, ok := cmsSecrets.LoadAndDelete(t.Key)
	if !ok {
		return errors.New("the panel restarted before the install began: start it again")
	}
	sec := v.(cmsSecret)
	x, err := scanSite(s.db.QueryRow(`SELECT `+siteCols+siteFrom+`WHERE s.id = ?`, siteID))
	if err != nil {
		return err
	}
	// The database, linked to the site and to whoever manages it.
	if code := s.dbNamesFree("mysql", t.DBName, t.DBName); code != "" {
		return fmt.Errorf("database %s: %s", t.DBName, code)
	}
	// The panel's record first, then the database: a database is never made
	// that the panel does not know of.
	var owner sql.NullInt64
	_ = s.db.QueryRow(`SELECT u.panel_user_id `+siteFrom+`WHERE s.id = ?`, siteID).Scan(&owner)
	res, err := s.db.Exec(`INSERT INTO databases (engine, name, user_id, site_id, comment) VALUES ('mysql', ?, ?, ?, ?)`,
		t.DBName, owner, siteID, strings.ToUpper(t.CMS[:1])+t.CMS[1:])
	if err != nil {
		return err
	}
	dbID, _ := res.LastInsertId()
	// A database the panel does not know may sit under that name: take another.
	base := t.DBName
	for i := 0; ; i++ {
		logf("creating database %s", t.DBName)
		unsure, err := s.makeDB(ctx, agent.DBCreateParams{Engine: "mysql", Name: t.DBName, User: t.DBName, Password: sec.db})
		if err == nil {
			break
		}
		if unsure {
			// It may be there: it stays listed, with its user, to remove.
			_, _ = s.db.Exec(`INSERT INTO db_users (database_id, engine, name) VALUES (?, 'mysql', ?)`, dbID, t.DBName)
			logf("whether the database %s was made is not known: it stays listed under Databases", t.DBName)
			return err
		}
		if i == 3 || !strings.Contains(err.Error(), "already exists") {
			_, _ = s.db.Exec(`DELETE FROM databases WHERE id = ?`, dbID)
			return err
		}
		t.DBName = strings.TrimRight(base[:min(len(base), 26)], "_") + "_" + randomSuffix(4)
		if s.dbNamesFree("mysql", t.DBName, t.DBName) != "" {
			continue
		}
		if _, err := s.db.Exec(`UPDATE databases SET name = ? WHERE id = ?`, t.DBName, dbID); err != nil {
			_, _ = s.db.Exec(`DELETE FROM databases WHERE id = ?`, dbID)
			return err
		}
	}
	// Leave nothing half-made behind; what could not be removed stays in
	// the panel, to remove from the Databases page.
	undo := func() {
		if err := s.agent.CallTimeout(context.Background(), 2*time.Minute, "db.drop", agent.DBDropParams{Engine: "mysql", Name: t.DBName, Users: []string{t.DBName}}, nil); err != nil {
			logf("the database %s could not be removed (%v): it stays listed under Databases", t.DBName, err)
			return
		}
		_, _ = s.db.Exec(`DELETE FROM databases WHERE id = ?`, dbID)
	}
	if _, err := s.db.Exec(`INSERT INTO db_users (database_id, engine, name) VALUES (?, 'mysql', ?)`, dbID, t.DBName); err != nil {
		undo()
		return err
	}

	var cert int64
	_ = s.db.QueryRow(`SELECT COALESCE(not_after, 0) FROM certificates WHERE site_id = ?`, siteID).Scan(&cert)
	p := agent.CMSInstallParams{
		CMS: t.CMS, Owner: x.Owner, Domain: x.Domain, DocRoot: x.DocRoot, PHP: x.PHPVersion,
		HTTPS: cert > time.Now().Unix(), Lang: t.Lang, Title: t.Title,
		DBName: t.DBName, DBUser: t.DBName, DBPassword: sec.db,
		AdminLogin: t.Login, AdminEmail: t.Email, AdminPassword: sec.admin,
	}
	logf("installing %s (downloading, unpacking, running its installer)", t.CMS)
	var out agent.CMSInstallResult
	// Thousands of new files, all of them ours: not news for the file watch.
	quiet := s.panelWriting(x.Owner, "www/"+siteFolderOf(x.DocRoot, x.Domain), "cms:"+t.CMS)
	err = s.agent.CallTimeout(ctx, 40*time.Minute, "cms.install", p, &out)
	s.panelWrote(x.Owner, quiet, true)
	for _, st := range out.Steps {
		logf("%s", st)
	}
	if err != nil && strings.HasPrefix(err.Error(), "PHP_TOO_OLD ") {
		need, _, _ := strings.Cut(strings.TrimPrefix(err.Error(), "PHP_TOO_OLD "), ":")
		err = fmt.Errorf("%s needs PHP %s or newer, the site runs PHP %s: choose a newer PHP on the site's PHP tab and install again", cmsTitle(t.CMS), need, x.PHPVersion)
	}
	if err != nil {
		undo()
		return err
	}
	_, _ = s.db.Exec(`UPDATE databases SET comment = ? WHERE id = ?`, strings.TrimSpace(cmsTitle(t.CMS)+" "+out.Version), dbID)
	if out.WebDir != "" {
		// The CMS keeps its code beside the site: serve its web folder.
		_, _ = s.db.Exec(`UPDATE sites SET doc_root = ?, updated_at = unixepoch() WHERE id = ?`, x.DocRoot+"/"+out.WebDir, siteID)
		logf("the site is now served from %s/%s", x.DocRoot, out.WebDir)
		if err := s.taskSiteApply(ctx, siteID, logf); err != nil {
			return err
		}
	}
	if out.Finish {
		logf("finish the install in the browser: %s", out.AdminURL)
	} else {
		logf("administration: %s (login %s)", out.AdminURL, t.Login)
	}
	return nil
}

func cmsTitle(c string) string {
	return map[string]string{"wordpress": "WordPress", "joomla": "Joomla", "opencart": "OpenCart", "drupal": "Drupal"}[c]
}

// handleCMSInfo says whether the site can take a CMS: a PHP site whose
// folder holds nothing but the placeholder a new site starts with.
func (s *Server) handleCMSInfo(w http.ResponseWriter, r *http.Request) {
	x, ok := s.siteFor(w, r)
	if !ok {
		return
	}
	php := x.Mode == "php_fpm" || x.Mode == "apache"
	empty := false
	if php {
		var entries []fsop.Entry
		if err := s.agent.CallTimeout(r.Context(), time.Minute, "fs", agent.FSParams{Owner: x.Owner, Op: fsop.Op{Op: "list", Path: "www/" + x.DocRoot}}, &entries); err == nil {
			empty = true
			for _, e := range entries {
				if e.Name != "index.html" && e.Name != ".well-known" {
					empty = false
				}
			}
		}
	}
	var running int64
	_ = s.db.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM tasks WHERE site_id = ? AND kind = 'cms.install' AND status IN ('queued', 'running')`, x.ID).Scan(&running)
	list := []string{"wordpress", "joomla", "opencart", "drupal"}
	writeJSON(w, 200, map[string]any{"php": php, "empty": empty, "running": running, "cms": list,
		"mysql": engineInstalled(s.dbStatus(r.Context()), "mysql")})
}
