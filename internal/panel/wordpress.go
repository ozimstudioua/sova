package panel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"sova/internal/agent"
)

type wpTask struct {
	User, Since int64
	Site        agent.WPParams
}

func wpSite(x *Site) (agent.WPParams, bool) {
	return agent.WPParams{Owner: x.Owner, Domain: x.Domain, Dir: x.DocRoot, PHP: x.PHPVersion}, x.Enabled && x.Status == "active" && (x.Mode == "php_fpm" || x.Mode == "apache") && x.StagingOf == nil
}

func (s *Server) wpTarget(w http.ResponseWriter, r *http.Request) (*Site, agent.WPParams) {
	if !s.moduleAllowed(userFrom(r), "wordpress") {
		apiError(w, 403, "forbidden")
		return nil, agent.WPParams{}
	}
	x, ok := s.siteFor(w, r)
	if !ok {
		return nil, agent.WPParams{}
	}
	p, ok := wpSite(x)
	if !ok {
		apiError(w, 409, "cms_site_not_ready")
		return nil, p
	}
	return x, p
}

func (s *Server) handleWordPress(w http.ResponseWriter, r *http.Request) {
	x, p := s.wpTarget(w, r)
	if x == nil {
		return
	}
	var info agent.WPInfo
	if err := s.agent.CallTimeout(r.Context(), 2*time.Minute, "wordpress.manage", p, &info); err != nil {
		apiError(w, 502, "wordpress_scan")
		return
	}
	writeJSON(w, 200, info)
}

func (s *Server) handleWordPressUpdate(w http.ResponseWriter, r *http.Request) {
	x, p := s.wpTarget(w, r)
	if x == nil {
		return
	}
	if !readJSON(w, r, &p.Change) {
		return
	}
	if !p.Change.Valid() {
		apiError(w, 400, "bad_request")
		return
	}
	dbs, err := s.siteDBs(x.ID)
	if err != nil || len(dbs) != 1 {
		apiError(w, 409, "wordpress_database")
		return
	}
	p.DBs = []string{dbs[0].Name}
	u := userFrom(r)
	id, err := s.enqueue("wordpress.update", &x.ID, u, x.Domain, wpTask{u.ID, u.CreatedAt, p})
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, u, "wordpress.update", x.Domain, true, p.Change.Kind+" "+p.Change.Name)
	writeJSON(w, 202, map[string]any{"task": id})
}

// wpChanges names the folders a change writes to, under the owner's data/.
func wpChanges(p agent.WPParams) []string {
	base := "www/" + p.Dir + "/wp-content/"
	switch p.Change.Kind {
	case "plugin":
		return []string{base + "plugins/" + p.Change.Name}
	case "theme":
		return []string{base + "themes/" + p.Change.Name}
	case "plugins", "themes":
		return []string{base + p.Change.Kind}
	case "all":
		return []string{base + "plugins", base + "themes"}
	}
	return nil
}

func (s *Server) taskWordPress(ctx context.Context, id int64, params string, logf func(string, ...any)) error {
	var t wpTask
	if err := json.Unmarshal([]byte(params), &t); err != nil {
		return err
	}
	u, err := scanUser(s.db.QueryRow("SELECT "+userCols+" FROM users WHERE id=? AND created_at=? AND status='active'", t.User, t.Since))
	if err != nil || !s.moduleAllowed(u, "wordpress") || !s.canSeeSite(u, id) {
		return errors.New("WordPress access revoked")
	}
	x, err := scanSite(s.db.QueryRow("SELECT "+siteCols+siteFrom+"WHERE s.id=?", id))
	if err != nil {
		return err
	}
	p, ok := wpSite(x)
	dbs, err := s.siteDBs(id)
	old := t.Site
	if !ok || p.Owner != old.Owner || p.Domain != old.Domain || p.Dir != old.Dir || p.PHP != old.PHP || err != nil || len(dbs) != 1 || len(old.DBs) != 1 || dbs[0].Name != old.DBs[0] || !old.Change.Valid() {
		return errors.New("WordPress site changed, scan again")
	}
	check := func() error {
		code, _, err := checkSite(ctx, s.monitorClient(), monitorTarget{id: id, domain: x.Domain, https: s.siteHTTPS(x)})
		if err != nil || code < 200 || code >= 300 {
			return fmt.Errorf("homepage check failed (HTTP %d)", code)
		}
		return nil
	}
	if err := check(); err != nil {
		return err
	}
	logf("Saving files and database before WordPress update (%s %s)", old.Change.Kind, old.Change.Name)
	var out agent.WPInfo
	// New versions of these are not news. WordPress itself and what is from
	// wordpress.org is recognised by its checksums.
	for _, dir := range wpChanges(old) {
		q := s.panelWriting(x.Owner, dir, "wp")
		defer s.panelWrote(x.Owner, q, true)
	}
	if err := s.agent.CallTimeout(ctx, 4*time.Hour, "wordpress.manage", old, &out); err != nil {
		return err
	}
	if out.Snapshot == "" {
		return errors.New("WordPress or WP-CLI unavailable")
	}
	logf("Saved version: %s", out.Snapshot)
	if err := check(); err != nil {
		return fmt.Errorf("%w, saved version %s", err, out.Snapshot)
	}
	logf("WordPress %s, homepage OK", out.Version)
	return nil
}
