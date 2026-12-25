package panel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"sova/internal/agent"
)

// Site is a site as the API shows it.
type Site struct {
	AnalyticsMeter  bool `json:"analytics_meter"`
	AnalyticsInsert bool `json:"analytics_insert"`
	Replay          bool `json:"replay"` // visits are recorded (SOVA Replay)
	Shield          bool `json:"shield"` // requests are looked at (SOVA Shield)
	SpeedTTL        int  `json:"speed_ttl"`
	SpeedAll        bool `json:"speed_all"`
	SpeedWebP       bool `json:"speed_webp"`
	speedEpoch      string
	SpeedGzip       bool           `json:"speed_gzip"`
	SpeedDays       int            `json:"speed_days"`
	ID              int64          `json:"id"`
	Domain          string         `json:"domain"`
	Aliases         []string       `json:"aliases"`
	Owner           string         `json:"owner"`
	OwnerID         int64          `json:"owner_id"`
	DocRoot         string         `json:"doc_root"`
	WWW             string         `json:"www"`
	Mode            string         `json:"mode"`
	PHPVersion      string         `json:"php_version"`
	PHPModule       bool           `json:"php_module,omitempty"` // PHP inside Apache, as before the panel
	OwnerKept       bool           `json:"owner_kept,omitempty"` // set with Paths: an account from before the panel
	ProxyPort       int            `json:"proxy_port"`
	RedirectURL     string         `json:"redirect_url"`
	Enabled         bool           `json:"enabled"`
	MaxBodyMB       int            `json:"max_body_mb"`
	MemoryLimit     string         `json:"memory_limit"`
	UploadMax       string         `json:"upload_max"`
	MaxExecTime     int            `json:"max_exec_time"`
	MaxChildren     int            `json:"max_children"`
	ShowErrors      bool           `json:"show_errors"`
	PHP             agent.PHPExtra `json:"php"`
	ForceHTTPS      bool           `json:"force_https"`
	HSTS            bool           `json:"hsts"`
	SSLStatus       string         `json:"ssl_status"`    // certificate status, "" without one
	SSLNotAfter     int64          `json:"ssl_not_after"` // 0 until a certificate is installed
	Status          string         `json:"status"`
	Error           string         `json:"error"`
	CreatedAt       int64          `json:"created_at"`
	UpdatedAt       int64          `json:"updated_at"`
	Paths           *Paths         `json:"paths,omitempty"`
	// What else holds the site's name and may go with it: the DNS zone and
	// the mail domain (with how many mailboxes), when the viewer may remove them.
	NameZone      bool        `json:"name_zone,omitempty"`
	NameMailBoxes *int        `json:"name_mail_boxes,omitempty"`
	Health        *SiteHealth `json:"health,omitempty"` // the monitor's last check
	Monitor       bool        `json:"monitor"`          // the monitor opens the site
	AuthUser      string      `json:"auth_user"`        // "" unless the site is closed with a password
	StagingOf     *int64      `json:"staging_of"`       // a test copy: the production site
	Access        *siteRights `json:"access,omitempty"` // somebody else's, shared with the one who asks
	TrafficMonth  int64       `json:"traffic_month"`    // bytes sent this month; in the list only
	authHash      string
}

// Paths are the site's locations on disk.
type Paths struct {
	Home    string            `json:"home"`
	DocRoot string            `json:"doc_root"`
	Logs    map[string]string `json:"logs"`
	Tmp     string            `json:"tmp"`
}

const siteCols = `s.id, s.domain, u.name, u.id, s.doc_root, s.www, s.mode, s.php_version, s.proxy_port, s.enabled,
	s.max_body_mb, s.memory_limit, s.upload_max, s.max_exec_time, s.max_children, s.show_errors,
	s.force_https, s.hsts, COALESCE(c.status, ''), COALESCE(c.not_after, 0),
	s.status, s.error, s.created_at, s.updated_at, s.php_extra, s.auth_user, s.auth_hash, s.staging_of, s.redirect_url,s.speed_gzip,s.speed_days,s.analytics_meter,s.analytics_insert,s.speed_ttl,s.speed_all,s.speed_webp,s.speed_epoch,s.php_module,s.replay,s.shield,s.monitor`

const siteFrom = ` FROM sites s JOIN sysusers u ON u.id = s.sysuser_id LEFT JOIN certificates c ON c.site_id = s.id `

func scanSite(row interface{ Scan(...any) error }) (*Site, error) {
	var x Site
	var php string
	err := row.Scan(&x.ID, &x.Domain, &x.Owner, &x.OwnerID, &x.DocRoot, &x.WWW, &x.Mode, &x.PHPVersion, &x.ProxyPort, &x.Enabled,
		&x.MaxBodyMB, &x.MemoryLimit, &x.UploadMax, &x.MaxExecTime, &x.MaxChildren, &x.ShowErrors,
		&x.ForceHTTPS, &x.HSTS, &x.SSLStatus, &x.SSLNotAfter,
		&x.Status, &x.Error, &x.CreatedAt, &x.UpdatedAt, &php, &x.AuthUser, &x.authHash, &x.StagingOf, &x.RedirectURL, &x.SpeedGzip, &x.SpeedDays, &x.AnalyticsMeter, &x.AnalyticsInsert, &x.SpeedTTL, &x.SpeedAll, &x.SpeedWebP, &x.speedEpoch, &x.PHPModule, &x.Replay, &x.Shield, &x.Monitor)
	x.Aliases = []string{}
	_ = json.Unmarshal([]byte(php), &x.PHP)
	if x.PHP.Ini == nil {
		x.PHP.Ini = map[string]string{}
	}
	return &x, err
}

func (s *Server) loadAliases(sites ...*Site) {
	for _, x := range sites {
		rows, err := s.db.Query(`SELECT name FROM site_aliases WHERE site_id = ? ORDER BY name`, x.ID)
		if err != nil {
			continue
		}
		for rows.Next() {
			var n string
			if rows.Scan(&n) == nil {
				x.Aliases = append(x.Aliases, n)
			}
		}
		rows.Close()
	}
}

// errSiteTrashed keeps a site in the trash from being set up again by a task
// that waited, a renewed certificate or a payment.
var errSiteTrashed = errors.New("the site is in the trash")

// siteSpec builds the agent's desired state from the database.
func (s *Server) siteSpec(id int64) (*agent.SiteSpec, error) {
	var trashed bool
	if err := s.db.QueryRow(`SELECT trashed FROM sites WHERE id = ?`, id).Scan(&trashed); err != nil {
		return nil, err
	}
	if trashed {
		return nil, errSiteTrashed
	}
	x, err := scanSite(s.db.QueryRow(`SELECT `+siteCols+siteFrom+`WHERE s.id = ?`, id))
	if err != nil {
		return nil, err
	}
	s.loadAliases(x)
	return &agent.SiteSpec{
		Bare:           s.filesInTrash(x.ID, x.Owner, "www/"+x.DocRoot),
		AnalyticsMeter: x.AnalyticsMeter, AnalyticsInsert: x.AnalyticsInsert, Replay: x.Replay, Shield: x.Shield, SpeedTTL: x.SpeedTTL, SpeedAll: x.SpeedAll, SpeedWebP: x.SpeedWebP, SpeedEpoch: x.speedEpoch, Staging: x.StagingOf != nil, SpeedGzip: x.SpeedGzip, SpeedDays: x.SpeedDays, ID: x.ID, Domain: x.Domain, Aliases: x.Aliases, WWW: x.WWW, User: x.Owner, DocRoot: x.DocRoot,
		Mode: x.Mode, PHPVersion: x.PHPVersion, PHPModule: x.PHPModule, ProxyPort: x.ProxyPort, Enabled: x.Enabled, MaxBodyMB: x.MaxBodyMB,
		MemoryLimit: x.MemoryLimit, UploadMax: x.UploadMax, MaxExecTime: x.MaxExecTime, MaxChildren: x.MaxChildren,
		ShowErrors: x.ShowErrors, PHP: x.PHP, AuthUser: x.AuthUser, AuthHash: x.authHash, RedirectURL: x.RedirectURL,
		SSL: x.SSLNotAfter > 0 && x.SSLStatus != "removing", ForceHTTPS: x.ForceHTTPS, HSTS: x.HSTS,
	}, nil
}

// canSeeSite: admins see everything, users only sites of owners linked to them.
func (s *Server) canSeeSite(u *User, siteID int64) bool {
	if u.IsAdmin() {
		var n int
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM sites WHERE id = ? AND trashed = 0`, siteID).Scan(&n)
		return n > 0
	}
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*)`+siteFrom+`WHERE s.id = ? AND s.trashed = 0 AND u.panel_user_id = ?`, siteID, u.ID).Scan(&n)
	return n > 0
}

func (s *Server) siteFor(w http.ResponseWriter, r *http.Request) (*Site, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || !s.canSeeSite(userFrom(r), id) {
		apiError(w, 404, "not_found")
		return nil, false
	}
	x, err := scanSite(s.db.QueryRow(`SELECT `+siteCols+siteFrom+`WHERE s.id = ?`, id))
	if err != nil {
		apiError(w, 404, "not_found")
		return nil, false
	}
	s.loadAliases(x)
	return x, true
}

func sitePaths(x *Site) *Paths {
	spec := agent.SiteSpec{Domain: x.Domain, User: x.Owner, DocRoot: x.DocRoot}
	logs := map[string]string{}
	for _, k := range []string{"frontend.access", "frontend.error", "backend.access", "backend.error", "php.error"} {
		logs[k] = spec.LogDir() + "/" + x.Domain + "-" + k + ".log"
	}
	return &Paths{Home: spec.Home(), DocRoot: spec.DocRootPath(), Logs: logs, Tmp: spec.TmpDir()}
}

func (s *Server) handleSites(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	where, args := "WHERE s.trashed = 0", []any{}
	if !u.IsAdmin() {
		where, args = "WHERE s.trashed = 0 AND u.panel_user_id = ?", []any{u.ID}
	}
	// Only the page of sites asks for shared ones too: lists to choose a
	// site from offer what is the user's own.
	var shared map[int64]siteRights
	if r.URL.Query().Get("shared") == "1" && !u.IsAdmin() {
		shared = s.sharedWith(u)
		for id := range shared {
			where += " OR s.id = ?"
			args = append(args, id)
		}
	}
	rows, err := s.db.Query(`SELECT `+siteCols+siteFrom+where+` ORDER BY s.domain`, args...)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	list := []*Site{}
	for rows.Next() {
		if x, err := scanSite(rows); err == nil {
			x.Health = s.siteHealth(x)
			if g, ok := shared[x.ID]; ok {
				x.Access = &g
			}
			list = append(list, x)
		}
	}
	rows.Close()
	s.loadAliases(list...)
	sent := s.siteTraffic()
	for _, x := range list {
		x.TrafficMonth = sent[x.ID]
	}
	writeJSON(w, 200, list)
}

func (s *Server) handleSite(w http.ResponseWriter, r *http.Request) {
	x, ok := s.siteShared(w, r, rightView)
	if !ok {
		return
	}
	x.Paths, x.OwnerKept = sitePaths(x), agent.KeptOwner(x.Owner)
	x.Health = s.siteHealth(x)
	u := userFrom(r)
	x.NameZone = s.ownsName(u, "dns_zones", x.Domain)
	if s.ownsName(u, "mail_domains", x.Domain) {
		var n int
		_ = s.db.QueryRow(`SELECT count(*) FROM mail_boxes WHERE domain_id = (SELECT id FROM mail_domains WHERE name = ?)`, x.Domain).Scan(&n)
		x.NameMailBoxes = &n
	}
	writeJSON(w, 200, x)
}

// ---- input ----

type siteInput struct {
	Domain      *string         `json:"domain"`
	Aliases     *[]string       `json:"aliases"`
	WWW         *string         `json:"www"`
	Owner       *string         `json:"owner"`         // create: owner account name
	OwnerUserID *int64          `json:"owner_user_id"` // create, admin: panel user given access to a new owner
	DocRoot     *string         `json:"doc_root"`
	Mode        *string         `json:"mode"`
	PHPVersion  *string         `json:"php_version"`
	PHPModule   *bool           `json:"php_module"` // an administrator, between the two ways of a kept owner's site
	ProxyPort   *int            `json:"proxy_port"`
	RedirectURL *string         `json:"redirect_url"`
	Enabled     *bool           `json:"enabled"`
	MaxBodyMB   *int            `json:"max_body_mb"`
	MemoryLimit *string         `json:"memory_limit"`
	UploadMax   *string         `json:"upload_max"`
	MaxExecTime *int            `json:"max_exec_time"`
	MaxChildren *int            `json:"max_children"`
	ShowErrors  *bool           `json:"show_errors"`
	PHP         *agent.PHPExtra `json:"php"`
	DNS         *bool           `json:"dns"` // create: publish the site in this server's DNS
}

func phpJSON(p agent.PHPExtra) string {
	if p.Ini == nil {
		p.Ini = map[string]string{}
	}
	b, _ := json.Marshal(p)
	return string(b)
}

// phpRights lets users change only the common directives; what an
// administrator set stays as it is.
func phpRights(u *User, old, in agent.PHPExtra) error {
	if u.IsAdmin() {
		return nil
	}
	for k, v := range in.Ini {
		if !agent.PHPUserIniKeys[k] && old.Ini[k] != v {
			return errors.New(k)
		}
	}
	for k := range old.Ini {
		if _, ok := in.Ini[k]; !ok && !agent.PHPUserIniKeys[k] {
			return errors.New(k)
		}
	}
	return nil
}

func normDomain(d string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(d)), ".")
}

// nameTaken reports whether a host name already belongs to another site.
func (s *Server) nameTaken(name string, exceptSite int64) bool {
	var n int
	_ = s.db.QueryRow(`SELECT
		(SELECT COUNT(*) FROM sites WHERE id <> ?1 AND (domain = ?2 OR (www <> 'none' AND 'www.' || domain = ?2))) +
		(SELECT COUNT(*) FROM site_aliases WHERE site_id <> ?1 AND name = ?2)`, exceptSite, name).Scan(&n)
	return n > 0
}

// apply merges input over x and validates the result as the agent would.
func (s *Server) applyInput(ctx context.Context, x *Site, in *siteInput) (string, error) {
	if in.Aliases != nil {
		seen := map[string]bool{}
		list := []string{}
		for _, a := range *in.Aliases {
			a = normDomain(a)
			if a == "" || seen[a] {
				continue
			}
			seen[a] = true
			list = append(list, a)
		}
		sort.Strings(list)
		x.Aliases = list
	}
	set := func(dst *string, v *string) {
		if v != nil {
			*dst = strings.TrimSpace(*v)
		}
	}
	set(&x.WWW, in.WWW)
	set(&x.DocRoot, in.DocRoot)
	set(&x.Mode, in.Mode)
	set(&x.PHPVersion, in.PHPVersion)
	if in.PHPModule != nil {
		x.PHPModule = *in.PHPModule
	}
	set(&x.MemoryLimit, in.MemoryLimit)
	set(&x.UploadMax, in.UploadMax)
	set(&x.RedirectURL, in.RedirectURL)
	if in.ProxyPort != nil {
		x.ProxyPort = *in.ProxyPort
	}
	if in.Enabled != nil {
		x.Enabled = *in.Enabled
	}
	if in.MaxBodyMB != nil {
		x.MaxBodyMB = *in.MaxBodyMB
	}
	if in.MaxExecTime != nil {
		x.MaxExecTime = *in.MaxExecTime
	}
	if in.MaxChildren != nil {
		x.MaxChildren = *in.MaxChildren
	}
	if in.ShowErrors != nil {
		x.ShowErrors = *in.ShowErrors
	}
	if in.PHP != nil {
		x.PHP = *in.PHP
		if x.PHP.Ini == nil {
			x.PHP.Ini = map[string]string{}
		}
	}
	x.MemoryLimit, x.UploadMax = strings.ToUpper(x.MemoryLimit), strings.ToUpper(x.UploadMax)

	if !agent.ValidDomain(x.Domain) {
		return "invalid_domain", errors.New("invalid domain")
	}
	if x.WWW != "none" && strings.HasPrefix(x.Domain, "www.") {
		x.WWW = "none"
	}
	for _, a := range x.Aliases {
		if !agent.ValidDomain(a) {
			return "invalid_alias", errors.New(a)
		}
		if a == x.Domain || (x.WWW != "none" && a == "www."+x.Domain) {
			return "invalid_alias", errors.New(a)
		}
	}
	names := append([]string{x.Domain}, x.Aliases...)
	if x.WWW != "none" {
		names = append(names, "www."+x.Domain)
	}
	for _, n := range names {
		if s.nameTaken(n, x.ID) {
			return s.takenCode(n), errors.New(n)
		}
	}
	if x.Mode == "php_fpm" || x.Mode == "apache" {
		if !s.phpInstalled(ctx, x.PHPVersion) {
			return "php_not_installed", errors.New(x.PHPVersion)
		}
	}
	spec := agent.SiteSpec{
		ID: max(x.ID, 1), Domain: x.Domain, Aliases: x.Aliases, WWW: x.WWW, User: x.Owner, DocRoot: x.DocRoot,
		Mode: x.Mode, PHPVersion: x.PHPVersion, ProxyPort: x.ProxyPort, Enabled: x.Enabled, MaxBodyMB: x.MaxBodyMB,
		MemoryLimit: x.MemoryLimit, UploadMax: x.UploadMax, MaxExecTime: x.MaxExecTime, MaxChildren: x.MaxChildren, PHP: x.PHP,
		RedirectURL: x.RedirectURL,
	}
	if x.Mode != "php_fpm" && x.Mode != "apache" {
		// PHP settings are kept but not used; make sure stale values do not block saving.
		spec.MemoryLimit, spec.UploadMax, spec.MaxExecTime, spec.MaxChildren = "256M", "64M", 60, 10
		spec.PHP = agent.PHPExtra{}
	}
	if err := spec.Validate(); err != nil {
		return "invalid_site", err
	}
	// The server's own services on loopback are never published on a site:
	// the panel, its apps, phpMyAdmin, Roundcube, rspamd, redis, databases.
	if x.Mode == "proxy" {
		for _, p := range []int{s.panelPort(), s.appsPort(), 8890, 8891, 6379, 11332, 11333, 11334, 3306, 5432} {
			if x.ProxyPort == p {
				return "invalid_site", errors.New("this port belongs to the server's own services")
			}
		}
	}
	return "", nil
}

// proxyAllowed keeps a client's site off the ports of Docker containers: they
// are the administrator's, but for the client's own apps. When the agent cannot tell, the answer is no.
func (s *Server) proxyAllowed(w http.ResponseWriter, r *http.Request, u *User, x *Site) bool {
	if u.IsAdmin() || x.Mode != "proxy" {
		return true
	}
	taken, err := s.dockerPort(r.Context(), x.ProxyPort)
	if err != nil {
		apiError(w, 502, "agent_error", err.Error())
		return false
	}
	if taken && !s.ownDockerPort(r.Context(), u, x.ProxyPort) {
		apiError(w, 400, "invalid_site", "this port belongs to the server's own services")
		return false
	}
	return true
}

func (s *Server) handleSiteCreate(w http.ResponseWriter, r *http.Request) {
	var in siteInput
	if !readJSON(w, r, &in) {
		return
	}
	if in.DNS != nil && *in.DNS && !userFrom(r).tokenMay("dns") {
		apiError(w, 403, "token_forbidden", "dns")
		return
	}
	s.createSite(w, r, in, false)
}

func (s *Server) createSite(w http.ResponseWriter, r *http.Request, in siteInput, storefront bool) {
	u := userFrom(r)
	if in.Domain == nil {
		apiError(w, 400, "invalid_domain")
		return
	}
	if in.PHP != nil {
		if err := phpRights(u, agent.PHPExtra{}, *in.PHP); err != nil {
			apiError(w, 403, "php_admin_only", err.Error())
			return
		}
	}
	if err := s.checkLimit(u, "sites"); err != nil {
		limitError(w, err)
		return
	}
	stack := s.stack(r.Context())
	x := &Site{
		Domain: normDomain(*in.Domain), WWW: "redirect", Mode: "php_fpm", PHPVersion: stack.DefaultPHP, Enabled: true,
		MaxBodyMB: 128, MemoryLimit: "256M", UploadMax: "128M", MaxExecTime: 60, MaxChildren: 10, Aliases: []string{},
	}
	x.DocRoot = x.Domain
	if c := s.phpCaps(u); c != nil {
		// The defaults fit the plan's caps.
		x.MaxChildren, x.MaxExecTime, x.MaxBodyMB = min(x.MaxChildren, c.Workers), min(x.MaxExecTime, c.Time), min(x.MaxBodyMB, c.UploadMB)
		if c.MemoryMB < 256 {
			x.MemoryLimit = strconv.Itoa(c.MemoryMB) + "M"
		}
		if c.UploadMB < 128 {
			x.UploadMax = strconv.Itoa(c.UploadMB) + "M"
		}
	}

	// Owner: admins name any account (new or existing); users get their own.
	var ownerID int64
	var newOwner string
	var linkUser any
	if u.IsAdmin() {
		name := ""
		if in.Owner != nil {
			name = strings.TrimSpace(*in.Owner)
		}
		if name == "" {
			name = defaultOwnerName(x.Domain)
		}
		x.Owner = name
		if err := s.db.QueryRow(`SELECT id FROM sysusers WHERE name = ?`, name).Scan(&ownerID); err != nil {
			newOwner = name
			if in.OwnerUserID != nil && *in.OwnerUserID > 0 {
				linkUser = *in.OwnerUserID
			}
		}
	} else {
		var name string
		err := s.db.QueryRow(`SELECT id, name FROM sysusers WHERE panel_user_id = ? AND trashed = 0 ORDER BY id LIMIT 1`, u.ID).Scan(&ownerID, &name)
		if in.Owner != nil && *in.Owner != "" {
			err = s.db.QueryRow(`SELECT id, name FROM sysusers WHERE panel_user_id = ? AND name = ?`, u.ID, *in.Owner).Scan(&ownerID, &name)
		}
		if errors.Is(err, sql.ErrNoRows) {
			name, newOwner, linkUser = u.Login, u.Login, u.ID
		}
		x.Owner = name
	}
	if s.inTrash("sysusers", "name", x.Owner) {
		apiError(w, 409, "name_in_trash", x.Owner)
		return
	}
	if newOwner != "" && !agent.ValidSysUser(newOwner) {
		apiError(w, 400, "invalid_owner")
		return
	}
	if code, err := s.applyInput(r.Context(), x, &in); err != nil {
		apiError(w, 400, code, err.Error())
		return
	}
	if (x.Mode == "panel" || (x.Mode == "billing" && !storefront)) && !u.IsAdmin() {
		apiError(w, 403, "forbidden")
		return
	}
	if !s.proxyAllowed(w, r, u, x) {
		return
	}
	if !storefront && !s.domainsFree(w, u, append([]string{x.Domain}, x.Aliases...)...) {
		return
	}
	if err := s.checkPHPCaps(u, nil, x); err != nil {
		apiError(w, 403, "php_cap", err.Error())
		return
	}

	tx, err := s.db.Begin()
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	defer tx.Rollback()
	if storefront {
		// Shared DNS is managed by the administrator, including wildcard records.
		var conflicts int
		if tx.QueryRow(domainOwnersSQL, x.Domain, u.ID).Scan(&conflicts) != nil || conflicts > 0 {
			in.DNS = nil
		}
		if len(x.Aliases) != 0 || !storefrontFree(tx, u, x.Domain) {
			apiError(w, 403, "domain_owned", x.Domain)
			return
		}
	}
	firstPass, firstFTP := "", false
	if newOwner != "" {
		res, err := tx.Exec(`INSERT INTO sysusers (name, panel_user_id) VALUES (?, ?)`, newOwner, linkUser)
		if err != nil {
			apiError(w, 409, "owner_taken")
			return
		}
		ownerID, _ = res.LastInsertId()
		// The panel's own pages have no files to reach.
		if x.Mode != "panel" && x.Mode != "billing" {
			if firstPass, firstFTP, err = newOwnerAccess(tx, ownerID, newOwner); err != nil {
				apiError(w, 500, "internal")
				return
			}
		}
	}
	res, err := tx.Exec(`INSERT INTO sites (domain, sysuser_id, doc_root, www, mode, php_version, proxy_port, enabled, max_body_mb,
		memory_limit, upload_max, max_exec_time, max_children, show_errors, created_by, php_extra, redirect_url) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		x.Domain, ownerID, x.DocRoot, x.WWW, x.Mode, x.PHPVersion, x.ProxyPort, x.Enabled, x.MaxBodyMB,
		x.MemoryLimit, x.UploadMax, x.MaxExecTime, x.MaxChildren, x.ShowErrors, u.ID, phpJSON(x.PHP), x.RedirectURL)
	if err != nil {
		apiError(w, 409, "name_taken", x.Domain)
		return
	}
	x.ID, _ = res.LastInsertId()
	if storefront {
		if err := tx.QueryRow("UPDATE billing_shops SET site=? WHERE reseller=? AND enabled=1 AND site IS NULL RETURNING site", x.ID, u.ID).Scan(&x.ID); err != nil {
			apiError(w, 409, "changed")
			return
		}
	}
	for _, a := range x.Aliases {
		if _, err := tx.Exec(`INSERT INTO site_aliases (site_id, name) VALUES (?, ?)`, x.ID, a); err != nil {
			apiError(w, 409, "name_taken", a)
			return
		}
	}
	// Counted again with this site in, inside the transaction: two sites
	// made at once cannot both take the plan's last place.
	if !u.IsAdmin() {
		var over bool
		err := tx.QueryRow(`SELECT COALESCE(p.sites, 0) > 0 AND (SELECT COUNT(*) FROM sites s JOIN sysusers o ON o.id = s.sysuser_id
			WHERE o.panel_user_id = u.id AND s.status != 'deleting') > p.sites
			FROM users u LEFT JOIN hosting_plans p ON p.id = u.plan_id WHERE u.id = ?`, u.ID).Scan(&over)
		if err != nil {
			apiError(w, 500, "internal")
			return
		}
		if over {
			limitError(w, errors.New("sites"))
			return
		}
	}
	if _, err := enqueueTx(tx, "site.apply", &x.ID, u, x.Domain, nil); err != nil {
		apiError(w, 500, "internal")
		return
	}
	if storefront {
		// The main worker runs site.apply before ssl.issue. HTTP validation
		// checks DNS first. A pending DNS change can be retried from SSL.
		names, _ := json.Marshal([]string{x.Domain})
		if _, err := tx.Exec(`INSERT INTO certificates(site_id,kind,challenge,names,status) VALUES (?,'letsencrypt','http',?,'pending')`, x.ID, string(names)); err != nil {
			apiError(w, 500, "internal")
			return
		}
		if _, err := enqueueTx(tx, "ssl.issue", &x.ID, u, x.Domain, nil); err != nil {
			apiError(w, 500, "internal")
			return
		}
	}
	if err := tx.Commit(); err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.wakeFor("site.apply")
	if in.DNS != nil && *in.DNS && s.dnsStatus(r.Context()).Installed {
		x.OwnerID = ownerID
		s.siteDNS(x, u)
	}
	s.audit(r, u, "site.create", x.Domain, true, "owner="+x.Owner+" mode="+x.Mode)
	out := map[string]any{"id": x.ID}
	if firstPass != "" {
		// The new owner's way in, shown this once.
		mode := defaultAccess
		if o, err := s.ownerAccess(newOwner); err == nil && o.ClientID != 0 {
			mode = o.wanted()
		}
		firstFTP = firstFTP && s.ftpStatus(r.Context()).Installed
		if mode != "none" || firstFTP {
			out["access"] = map[string]any{"login": newOwner, "password": firstPass, "mode": mode, "port": s.fwStatus(r.Context()).SSHPorts[0], "ftp": firstFTP}
		}
	}
	writeJSON(w, 201, out)
}

var nonOwnerChars = regexp.MustCompile(`[^a-z0-9_]`)

// defaultOwnerName: example.com -> example_com_usr.
func defaultOwnerName(domain string) string {
	base := nonOwnerChars.ReplaceAllString(strings.ReplaceAll(domain, ".", "_"), "_")
	if len(base) > 27 {
		base = strings.TrimRight(base[:27], "_")
	}
	if base == "" || (base[0] >= '0' && base[0] <= '9') {
		base = "u" + base
	}
	return base + "_usr"
}

func (s *Server) handleSiteUpdate(w http.ResponseWriter, r *http.Request) {
	x, ok := s.siteFor(w, r)
	if !ok {
		return
	}
	if x.Status == "deleting" {
		apiError(w, 409, "site_busy")
		return
	}
	var in siteInput
	if !readJSON(w, r, &in) {
		return
	}
	if in.Domain != nil && normDomain(*in.Domain) != x.Domain || in.Owner != nil && *in.Owner != x.Owner {
		apiError(w, 400, "immutable_field")
		return
	}
	if in.Enabled != nil && *in.Enabled {
		// A site billing switched off comes back with the payment, or when an
		// administrator decides.
		var off bool
		_ = s.db.QueryRow(`SELECT billing_off FROM sites WHERE id = ?`, x.ID).Scan(&off)
		if off && !userFrom(r).IsAdmin() {
			apiError(w, 409, "billing_suspended")
			return
		}
		_, _ = s.db.Exec(`UPDATE sites SET billing_off = 0 WHERE id = ?`, x.ID)
	}
	if in.PHPModule != nil && *in.PHPModule != x.PHPModule && (!userFrom(r).IsAdmin() || !agent.KeptOwner(x.Owner)) {
		apiError(w, 403, "forbidden")
		return
	}
	if in.PHP != nil {
		if err := phpRights(userFrom(r), x.PHP, *in.PHP); err != nil {
			apiError(w, 403, "php_admin_only", err.Error())
			return
		}
	}
	had := map[string]bool{}
	for _, a := range x.Aliases {
		had[a] = true
	}
	old := *x
	old.PHP.Ini = map[string]string{}
	for k, v := range x.PHP.Ini {
		old.PHP.Ini[k] = v
	}
	if code, err := s.applyInput(r.Context(), x, &in); err != nil {
		apiError(w, 400, code, err.Error())
		return
	}
	// Only an administrator puts the panel on a site or takes it off.
	special := func(m string) bool { return m == "panel" || m == "billing" }
	if (special(x.Mode) || special(old.Mode)) && x.Mode != old.Mode && !userFrom(r).IsAdmin() {
		apiError(w, 403, "forbidden")
		return
	}
	if (x.Mode != old.Mode || x.ProxyPort != old.ProxyPort) && !s.proxyAllowed(w, r, userFrom(r), x) {
		return
	}
	for _, a := range x.Aliases {
		if !had[a] && !s.domainsFree(w, userFrom(r), a) {
			return
		}
	}
	if err := s.checkPHPCaps(userFrom(r), &old, x); err != nil {
		apiError(w, 403, "php_cap", err.Error())
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	defer tx.Rollback()
	_, err = tx.Exec(`UPDATE sites SET doc_root=?, www=?, mode=?, php_version=?, proxy_port=?, enabled=?, max_body_mb=?,
		memory_limit=?, upload_max=?, max_exec_time=?, max_children=?, show_errors=?, php_extra=?, redirect_url=?, php_module=?, status='pending', error='', updated_at=unixepoch()
		WHERE id = ?`, x.DocRoot, x.WWW, x.Mode, x.PHPVersion, x.ProxyPort, x.Enabled, x.MaxBodyMB,
		x.MemoryLimit, x.UploadMax, x.MaxExecTime, x.MaxChildren, x.ShowErrors, phpJSON(x.PHP), x.RedirectURL, x.PHPModule, x.ID)
	if err == nil {
		_, err = tx.Exec(`DELETE FROM site_aliases WHERE site_id = ?`, x.ID)
	}
	for _, a := range x.Aliases {
		if err == nil {
			_, err = tx.Exec(`INSERT INTO site_aliases (site_id, name) VALUES (?, ?)`, x.ID, a)
		}
	}
	if err != nil {
		apiError(w, 409, "name_taken")
		return
	}
	if err := tx.Commit(); err != nil {
		apiError(w, 500, "internal")
		return
	}
	u := userFrom(r)
	_, _ = s.enqueue("site.apply", &x.ID, u, x.Domain, nil)
	s.audit(r, u, "site.update", x.Domain, true, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// docRootShared names another site of the same owner whose folder is the
// same as docRoot, inside it or around it; "" when there is none.
func (s *Server) docRootShared(ownerID, siteID int64, docRoot string) string {
	other, _ := s.docRootSharedErr(ownerID, siteID, docRoot)
	return other
}

func (s *Server) docRootSharedErr(ownerID, siteID int64, docRoot string) (string, error) {
	rows, err := s.db.Query(`SELECT domain, doc_root FROM sites WHERE sysuser_id = ? AND id != ?`, ownerID, siteID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	a := strings.Trim(docRoot, "/")
	for rows.Next() {
		var domain, dr string
		if err := rows.Scan(&domain, &dr); err != nil {
			return "", err
		}
		b := strings.Trim(dr, "/")
		if a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/") {
			return domain, nil
		}
	}
	return "", rows.Err()
}

func (s *Server) handleSiteLog(w http.ResponseWriter, r *http.Request) {
	x, ok := s.siteShared(w, r, rightView)
	if !ok {
		return
	}
	if !agent.ValidSiteLog(r.URL.Query().Get("kind")) {
		apiError(w, 400, "bad_request", "kind")
		return
	}
	lines, _ := strconv.Atoi(r.URL.Query().Get("lines"))
	from, _ := strconv.ParseInt(r.URL.Query().Get("from"), 10, 64)
	var out map[string]any
	err := s.agent.Call(r.Context(), "site.log", agent.SiteLogParams{Domain: x.Domain, User: x.Owner, Log: r.URL.Query().Get("kind"), Lines: lines, From: from}, &out)
	if err != nil {
		apiError(w, 502, agentCode(err), err.Error())
		return
	}
	writeJSON(w, 200, out)
}

// ---- site owners ----

type SysUser struct {
	ID          int64   `json:"id"`
	Name        string  `json:"name"`
	PanelUserID *int64  `json:"panel_user_id"`
	PanelLogin  *string `json:"panel_login"`
	Sites       int     `json:"sites"`
	Home        string  `json:"home"`
	// Kept: an account from before the panel, left as it was.
	Kept bool `json:"kept,omitempty"`
}

func (s *Server) handleSysUsers(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.Query(`SELECT su.id, su.name, su.panel_user_id, pu.login, (SELECT COUNT(*) FROM sites WHERE sysuser_id = su.id AND trashed = 0)
		FROM sysusers su LEFT JOIN users pu ON pu.id = su.panel_user_id WHERE su.trashed = 0 ORDER BY su.name`)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	defer rows.Close()
	list := []SysUser{}
	for rows.Next() {
		var x SysUser
		var pid sql.NullInt64
		var login sql.NullString
		if rows.Scan(&x.ID, &x.Name, &pid, &login, &x.Sites) == nil {
			if pid.Valid {
				x.PanelUserID = &pid.Int64
			}
			if login.Valid {
				x.PanelLogin = &login.String
			}
			x.Home, x.Kept = agent.WWWRoot+"/"+x.Name, agent.KeptOwner(x.Name)
			list = append(list, x)
		}
	}
	writeJSON(w, 200, list)
}

func (s *Server) handleSysUserUpdate(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var in struct {
		PanelUserID *int64 `json:"panel_user_id"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	var link any
	if in.PanelUserID != nil && *in.PanelUserID > 0 {
		link = *in.PanelUserID
	}
	// Finish the old client's accounting before changing the owner.
	s.trafficMu.Lock()
	defer s.trafficMu.Unlock()
	if id <= 0 {
		apiError(w, 404, "not_found")
		return
	}
	if err := s.readTraffic(r.Context(), id); err != nil {
		apiError(w, 502, "agent_error", err.Error())
		return
	}
	// The owner's databases, zones and mail domains that its user managed
	// move with it: the previous user must not keep them.
	tx, err := s.db.Begin()
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	defer tx.Rollback()
	var prev sql.NullInt64
	if tx.QueryRow(`SELECT panel_user_id FROM sysusers WHERE id = ? AND trashed = 0`, id).Scan(&prev) != nil {
		apiError(w, 404, "not_found")
		return
	}
	var prevID any
	if prev.Valid {
		prevID = prev.Int64
	}
	names := `SELECT domain FROM sites WHERE sysuser_id = ? UNION SELECT a.name FROM site_aliases a JOIN sites x ON x.id = a.site_id WHERE x.sysuser_id = ?`
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`UPDATE sysusers SET panel_user_id = ?, ssh_own = '' WHERE id = ?`, []any{link, id}},
		{`UPDATE databases SET user_id = ? WHERE user_id IS ? AND site_id IN (SELECT id FROM sites WHERE sysuser_id = ?)`, []any{link, prevID, id}},
		{`UPDATE dns_zones SET user_id = ? WHERE user_id IS ? AND name IN (` + names + `)`, []any{link, prevID, id, id}},
		{`UPDATE mail_domains SET user_id = ? WHERE user_id IS ? AND name IN (` + names + `)`, []any{link, prevID, id, id}},
	} {
		if prevID == nil && q.sql != `UPDATE sysusers SET panel_user_id = ?, ssh_own = '' WHERE id = ?` {
			continue // what admins alone managed stays with them
		}
		if _, err := tx.Exec(q.sql, q.args...); err != nil {
			apiError(w, 500, "internal")
			return
		}
	}
	// Whoever had the account knows its password and has keys in it: it
	// changes hands without them.
	if prev.Valid && link != any(prev.Int64) {
		for _, q := range []string{
			`UPDATE sysusers SET ssh_revoke = 1, ssh_init = '', ssh_held = '' WHERE id = ?`,
			`UPDATE ftp_accounts SET enabled = 0, password_hash = '` + revokedHash + `' WHERE sysuser_id = ?`,
		} {
			if _, err := tx.Exec(q, id); err != nil {
				apiError(w, 500, "internal")
				return
			}
		}
	}
	if err := tx.Commit(); err != nil {
		apiError(w, 500, "internal")
		return
	}
	go s.accessChanged(context.WithoutCancel(r.Context()))
	s.audit(r, userFrom(r), "sysuser.update", strconv.FormatInt(id, 10), true, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// ---- PHP and the web stack ----

func (s *Server) stack(ctx context.Context) agent.StackInfo {
	s.stackMu.Lock()
	defer s.stackMu.Unlock()
	if time.Since(s.stackAt) < 30*time.Second {
		return s.stackInfo
	}
	var info agent.StackInfo
	if err := s.agent.Call(ctx, "stack.info", nil, &info); err == nil {
		s.stackInfo, s.stackAt = info, time.Now()
	}
	return s.stackInfo
}

func (s *Server) invalidateStack() {
	s.stackMu.Lock()
	s.stackAt = time.Time{}
	s.stackMu.Unlock()
}

func (s *Server) phpInstalled(ctx context.Context, v string) bool {
	for _, p := range s.stack(ctx).PHP {
		if p.Version == v && p.Installed {
			return true
		}
	}
	return false
}

func (s *Server) handleStack(w http.ResponseWriter, r *http.Request) {
	info := s.stack(r.Context())
	if info.PHP == nil {
		info.PHP = []agent.PHPVersion{}
	}
	writeJSON(w, 200, info)
}

func (s *Server) handlePHPRepo(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	id, _ := s.enqueue("php.repo_enable", nil, u, "php", nil)
	s.audit(r, u, "php.repo_enable", "", true, "")
	writeJSON(w, 202, map[string]int64{"task_id": id})
}

var phpVersionRe = regexp.MustCompile(`^(7\.4|8\.[0-9])$`)

func (s *Server) handlePHPInstall(w http.ResponseWriter, r *http.Request) {
	v := r.PathValue("version")
	if !phpVersionRe.MatchString(v) {
		apiError(w, 400, "bad_request")
		return
	}
	u := userFrom(r)
	id, _ := s.enqueue("php.install", nil, u, "PHP "+v, agent.PHPInstallParams{Version: v})
	s.audit(r, u, "php.install", v, true, "")
	writeJSON(w, 202, map[string]int64{"task_id": id})
}

func (s *Server) handlePHPExtensions(w http.ResponseWriter, r *http.Request) {
	var list []agent.PHPExtension
	if err := s.agent.CallTimeout(r.Context(), time.Minute, "php.extensions", agent.PHPExtParams{Version: r.PathValue("version")}, &list); err != nil {
		apiError(w, 502, "agent_error", err.Error())
		return
	}
	writeJSON(w, 200, list)
}

func (s *Server) handlePHPExt(w http.ResponseWriter, r *http.Request) {
	p := agent.PHPExtParams{Version: r.PathValue("version"), Name: r.PathValue("name"), Remove: r.Method == http.MethodDelete}
	if !agent.ValidPHPExt(p.Name) {
		apiError(w, 400, "bad_request", "name")
		return
	}
	if p.Remove && agent.PHPRequiredExt[p.Name] {
		apiError(w, 409, "php_ext_required")
		return
	}
	if !s.phpInstalled(r.Context(), p.Version) {
		apiError(w, 409, "php_not_installed", p.Version)
		return
	}
	u := userFrom(r)
	id, _ := s.enqueue("php.ext", nil, u, "php"+p.Version+"-"+p.Name, p)
	act := "php.ext_install"
	if p.Remove {
		act = "php.ext_remove"
	}
	s.audit(r, u, act, "php"+p.Version+"-"+p.Name, true, "")
	writeJSON(w, 202, map[string]int64{"task_id": id})
}
