package panel

import (
	"bytes"
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"sova/internal/agent"
	"sova/internal/store"
)

// Taking sites over in place: this server is run by another panel with the
// standard layout, and its sites, owners and databases become this panel's
// without moving a file. Web server files of the other panel are set aside,
// not deleted, and its services are stopped, not removed, so one command
// brings everything back. The owners' accounts, files, cron jobs and
// programs, the database server, the mail and the firewall are not touched.
//
// It is a command for root on the server ("sova adopt"), not a page of the
// panel: it needs root throughout, and the panel has none.

const (
	adoptDir   = "/etc/sova/adopt" // root only; on /etc, so moving files there is a rename
	adoptState = adoptDir + "/state.json"
	localConf  = "/etc/nginx/sova-local"
)

// What of the other panel is stopped. Its firewall unit is not: stopping
// it could open or close ports others rely on.
var (
	otherUnits = []string{"fastpanel2.service", "fastpanel2-nginx.service", "fastpanel2-apps.service", "faststat.service"}
	otherFiles = []string{"/etc/nginx/fastpanel2-sites", "/etc/nginx/conf.d/parking.conf", "/etc/nginx/conf.d/reuseport.conf", "/etc/apache2/fastpanel2-sites",
		"/etc/cron.d/fastpanel2", "/etc/cron.d/fastpanel2-updater"}
	otherIncludes = "/etc/nginx/fastpanel2-includes"
)

type adoptProbe struct {
	URL    string `json:"url"`
	Before int    `json:"before"`
	Title  string `json:"title"`
}

type adopted struct {
	Started string       `json:"started"`
	Done    bool         `json:"done"`
	Files   []string     `json:"files"` // set aside, under their own paths in adoptDir/files
	Units   []string     `json:"units"` // were running
	Off     []string     `json:"off"`   // of them, those that did not start at boot
	Made    []string     `json:"made"`  // files of ours in localConf
	Sites   []int64      `json:"sites"`
	Owners  []int64      `json:"owners"`
	Users   []int64      `json:"users"`
	DBs     []int64      `json:"dbs"`
	Probes  []adoptProbe `json:"probes"`
	// Marks tell the records made here from later ones that got the same id:
	// "sites 12" -> its generation.
	Marks map[string]string `json:"marks"`

	saved int64 // when the file was last written
}

// adoptMark is what stays the same for as long as a record is itself.
var adoptMark = map[string]string{"sites": "gen", "databases": "gen", "users": "gen", "sysusers": "created_at"}

func (a *adopted) mark(q interface {
	QueryRow(string, ...any) *sql.Row
}, table string, id int64) error {
	var m string
	if err := q.QueryRow(`SELECT `+adoptMark[table]+` FROM `+table+` WHERE id = ?`, id).Scan(&m); err != nil {
		return err
	}
	if a.Marks == nil {
		a.Marks = map[string]string{}
	}
	a.Marks[fmt.Sprint(table, " ", id)] = m
	return nil
}

type adoptedRow struct {
	id   int64
	mark string
}

// rows are the records of a take-over that are still the same ones. An id is
// given out again after its record is deleted, and undoing must not touch what
// has it now. State files from before the marks go by the time: what was made
// after the file was written is not the take-over's.
func (a *adopted) rows(db *store.DB, table string, ids []int64) ([]adoptedRow, error) {
	var out []adoptedRow
	for _, id := range ids {
		var m string
		var made int64
		err := db.QueryRow(`SELECT `+adoptMark[table]+`, created_at FROM `+table+` WHERE id = ?`, id).Scan(&m, &made)
		if errors.Is(err, sql.ErrNoRows) {
			continue // not made, or deleted since
		}
		if err != nil {
			return nil, fmt.Errorf("%s %d: %w", table, id, err)
		}
		if was, ok := a.Marks[fmt.Sprint(table, " ", id)]; ok && was != m || !ok && made > a.saved {
			continue
		}
		out = append(out, adoptedRow{id, m})
	}
	return out, nil
}

func (a *adopted) save() error {
	b, _ := json.MarshalIndent(a, "", "  ")
	if err := os.MkdirAll(adoptDir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(adoptState+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(adoptState+".tmp", adoptState)
}

func loadAdopted() (*adopted, error) {
	b, err := os.ReadFile(adoptState)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(adoptState)
	if err != nil {
		return nil, err
	}
	a := adopted{saved: st.ModTime().Unix()}
	return &a, json.Unmarshal(b, &a)
}

// localShell runs the inventory's commands on this server.
type localShell struct{}

func (localShell) output(ctx context.Context, cmd string) ([]byte, error) {
	c := exec.CommandContext(ctx, "/bin/bash", "-c", cmd)
	c.Dir = "/"
	var out, errb bytes.Buffer
	c.Stdout, c.Stderr = &out, &errb
	if err := c.Run(); err != nil {
		return out.Bytes(), fmt.Errorf("%v: %s", err, strings.TrimSpace(errb.String()))
	}
	return out.Bytes(), nil
}

func systemctl(ctx context.Context, args ...string) error {
	out, err := exec.CommandContext(ctx, "systemctl", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl %s: %s", strings.Join(args, " "), strings.TrimSpace(string(out)))
	}
	return nil
}

// AdoptOptions: Check adds addresses that must answer the same before and
// after, beside every site's front page.
type AdoptOptions struct {
	Check []string
	Logf  func(string, ...any)
}

// adoptPlan is what would be taken over, and what stands in the way.
type adoptPlan struct {
	man    *Manifest
	owners []MigOwner
	probes []adoptProbe
	stop   []string // must be settled first
	notes  []string // for the administrator to look at
}

func (s *Server) adoptPlan(ctx context.Context, o AdoptOptions) (*adoptPlan, error) {
	if os.Geteuid() != 0 {
		return nil, errors.New("run as root")
	}
	if _, err := os.Stat(otherPanelDB); err != nil {
		return nil, errors.New("no supported panel found on this server")
	}
	man, err := buildSSHManifest(ctx, localShell{})
	if err != nil {
		return nil, err
	}
	p := &adoptPlan{man: man}
	stop := func(f string, a ...any) { p.stop = append(p.stop, fmt.Sprintf(f, a...)) }
	note := func(f string, a ...any) { p.notes = append(p.notes, fmt.Sprintf(f, a...)) }
	if out, err := exec.CommandContext(ctx, "nginx", "-t", "-q").CombinedOutput(); err != nil {
		stop("nginx already rejects its configuration: %s", strings.TrimSpace(string(out)))
	}
	if err := s.agent.Call(ctx, "ping", nil, nil); err != nil {
		stop("the agent does not answer: %v", err)
	}
	if err := systemctl(ctx, "is-active", "--quiet", "sova-panel"); err != nil {
		stop("the panel (sova-panel) is not running")
	}

	// The other panel's administrator is not a site owner unless it has sites.
	withSites := map[string]bool{}
	for _, x := range man.Sites {
		withSites[x.Owner] = true
	}
	for _, w := range man.Owners {
		if w.PanelUser == "" && !withSites[w.Name] {
			continue
		}
		if !agent.KeptOwner(w.Name) {
			stop("account %s: its home folder is not /var/www/%s/data", w.Name, w.Name)
			continue
		}
		p.owners = append(p.owners, w)
	}
	rows, err := queryOther(ctx, localShell{}, `SELECT domain FROM site`)
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	for i := range man.Sites {
		x := &man.Sites[i]
		known[x.Domain] = true
		if x.sendmail != "" {
			if x.PHP == nil {
				x.PHP = &agent.PHPExtra{}
			}
			if x.PHP.Ini == nil {
				x.PHP.Ini = map[string]string{}
			}
			x.PHP.Ini["sendmail_path"] = x.sendmail
		}
		site := &Site{Domain: x.Domain, Owner: x.Owner}
		in := adoptInput(x)
		if code, err := s.applyInput(ctx, site, &in); err != nil {
			stop("site %s: %s: %v", x.Domain, code, err)
		}
		if x.AuthUser != "" && !agent.ValidSiteAuth(x.AuthUser, x.AuthHash) {
			stop("site %s: its password protection cannot be taken over", x.Domain)
		}
		if !x.PHPModule && (x.Mode == "apache" || x.Mode == "php_fpm") {
			if files, err := agent.HtaccessPHP(ctx, x.Owner, x.DocRoot); err != nil {
				stop("site %s: %v", x.Domain, err)
			} else if len(files) > 0 {
				stop("site %s: php_value in .htaccess would stop working: %s", x.Domain, strings.Join(files, ", "))
			}
		}
		if x.Custom {
			note("site %s has web server lines of its own: they come along (%s/%s), look them over", x.Domain, localConf, x.Domain)
		}
		if x.Cert == nil && x.ForceHTTPS {
			stop("site %s redirects to HTTPS, but its certificate cannot be read", x.Domain)
		}
	}
	for _, r := range rows {
		if d := strings.ToLower(r["domain"]); !known[d] {
			stop("site %s has a folder or a name this panel cannot use", d)
		}
	}
	for _, d := range man.Databases {
		if !agent.ValidDBName(d.Name) {
			note("database %s: the name does not fit this panel, it stays unlisted (and untouched)", d.Name)
		}
	}
	if man.Mail != nil && len(man.Mail.Domains) > 0 {
		note("mail (%d domains) keeps working as it is, outside this panel", len(man.Mail.Domains))
	}
	for _, z := range man.Zones {
		note("DNS zone %s is not taken over", z.Name)
	}
	if len(man.FTP) > 0 {
		note("%d FTP accounts keep working as they are, outside this panel", len(man.FTP))
	}
	if out, _ := (localShell{}).output(ctx, "grep -rlI -e /var/log/fastpanel2-sites -e 'data/logs/.*-\\(front\\|back\\)end' --exclude='*sova*' /etc/fail2ban /etc/cron.d /etc/systemd/system /usr/local/bin /usr/local/sbin 2>/dev/null; true"); len(out) > 0 {
		for _, f := range strings.Fields(string(out)) {
			note("%s reads the sites' old logs: they are written to /var/log/sova-sites/<owner>/ from now on", f)
		}
	}

	// What answers now, to compare with later.
	addr := man.IP4
	if addr == "" {
		addr = "127.0.0.1"
	}
	var urls []string
	for _, x := range man.Sites {
		if x.Enabled {
			urls = append(urls, "http://"+x.Domain+"/")
			if x.Cert != nil {
				urls = append(urls, "https://"+x.Domain+"/")
			}
		}
	}
	for _, u := range append(urls, o.Check...) {
		if x, err := url.Parse(u); err != nil || x.Host == "" || (x.Scheme != "http" && x.Scheme != "https") {
			return nil, fmt.Errorf("not an address: %s", u)
		}
		code, title := probe(ctx, addr, u)
		p.probes = append(p.probes, adoptProbe{URL: u, Before: code, Title: title})
	}
	return p, nil
}

func adoptInput(x *MigSite) siteInput {
	return siteInput{Aliases: &x.Aliases, WWW: &x.WWW, DocRoot: &x.DocRoot, Mode: &x.Mode, PHPVersion: &x.PHPVersion, PHPModule: &x.PHPModule, ProxyPort: &x.ProxyPort,
		Enabled: &x.Enabled, MaxBodyMB: &x.MaxBodyMB, MemoryLimit: &x.MemoryLimit, UploadMax: &x.UploadMax, MaxExecTime: &x.MaxExecTime,
		MaxChildren: &x.MaxChildren, ShowErrors: &x.ShowErrors, PHP: x.PHP, RedirectURL: &x.RedirectURL}
}

var titleRe = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)

// probe asks this server for an address, whatever DNS says: the status (0:
// no answer) and the page's title.
func probe(ctx context.Context, addr, u string) (int, string) {
	c := &http.Client{Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, // only whether it answers
			DialContext: func(ctx context.Context, network, a string) (net.Conn, error) {
				_, port, _ := net.SplitHostPort(a)
				return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, net.JoinHostPort(addr, port))
			}}}
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return 0, ""
	}
	req.Header.Set("User-Agent", "SOVA-adopt/1")
	resp, err := c.Do(req)
	if err != nil {
		return 0, ""
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	title := ""
	if m := titleRe.FindSubmatch(body); m != nil {
		title = strings.Join(strings.Fields(string(m[1])), " ")
	}
	return resp.StatusCode, title
}

// AdoptPlan prints what would happen; nothing is changed.
func (s *Server) AdoptPlan(ctx context.Context, o AdoptOptions) error {
	p, err := s.adoptPlan(ctx, o)
	if err != nil {
		return err
	}
	p.print(o.Logf)
	if len(p.stop) > 0 {
		return errors.New("not possible yet, see above")
	}
	return nil
}

func (p *adoptPlan) print(logf func(string, ...any)) {
	for _, w := range p.owners {
		n := 0
		for _, x := range p.man.Sites {
			if x.Owner == w.Name {
				n++
			}
		}
		logf("account   %s (%d sites); its files, sign-in and programs stay as they are", w.Name, n)
	}
	for _, x := range p.man.Sites {
		tls := "no HTTPS"
		if x.Cert != nil {
			tls = "HTTPS"
		}
		if x.PHPModule {
			tls += ", PHP inside Apache as now"
		}
		logf("site      %s: %s, PHP %s, %s, /var/www/%s/data/www/%s", x.Domain, x.Mode, x.PHPVersion, tls, x.Owner, x.DocRoot)
	}
	for _, d := range p.man.Databases {
		if agent.ValidDBName(d.Name) {
			logf("database  %s (listed only, not changed)", d.Name)
		}
	}
	for _, b := range p.probes {
		logf("answers   %d %s %q", b.Before, b.URL, b.Title)
	}
	for _, n := range p.notes {
		logf("note      %s", n)
	}
	for _, n := range p.stop {
		logf("PROBLEM   %s", n)
	}
}

// Adopt takes everything over; when a site does not answer as before, it
// puts everything back.
func (s *Server) Adopt(ctx context.Context, o AdoptOptions) error {
	if _, err := os.Stat(adoptState); err == nil {
		return errors.New("already taken over, or a take-over was cut short: run \"sova adopt back\" first")
	}
	p, err := s.adoptPlan(ctx, o)
	if err != nil {
		return err
	}
	p.print(o.Logf)
	if len(p.stop) > 0 {
		return errors.New("not possible yet, see above")
	}
	a := &adopted{Started: time.Now().Format(time.RFC3339), Probes: p.probes}
	if err := a.save(); err != nil {
		return err
	}
	start := time.Now()
	err = s.adopt(ctx, o, p, a)
	if err == nil {
		err = adoptVerify(ctx, o, p, a)
	}
	if err != nil {
		o.Logf("FAILED: %v", err)
		o.Logf("putting the other panel back")
		// Also when it was interrupted: not left halfway.
		if berr := s.AdoptBack(context.WithoutCancel(ctx), o); berr != nil {
			return fmt.Errorf("%w; and putting things back failed: %v (run \"sova adopt back\")", err, berr)
		}
		return err
	}
	a.Done = true
	o.Logf("done in %s; \"sova adopt back\" undoes it", time.Since(start).Round(time.Second))
	return a.save()
}

func (s *Server) adopt(ctx context.Context, o AdoptOptions, p *adoptPlan, a *adopted) error {
	// The records first: they change nothing on the server.
	g := &migrator{s: s, m: &Migration{}, man: *p.man, logf: o.Logf, users: map[string]int64{}, owners: map[string]bool{}, passwords: map[string]string{}}
	_ = s.db.QueryRow(`SELECT id FROM users WHERE role = 'admin' ORDER BY id LIMIT 1`).Scan(&g.adminID)
	var last int64
	_ = s.db.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM users`).Scan(&last)
	ownerIDs := map[string]int64{}
	for _, w := range p.owners {
		uid := g.panelUser(w.PanelUser)
		if id, ok := uid.(int64); ok && id > last && !slices.Contains(a.Users, id) {
			a.Users = append(a.Users, id)
			if err := a.mark(s.db, "users", id); err != nil {
				return err
			}
		}
		var id int64
		if s.db.QueryRow(`SELECT id FROM sysusers WHERE name = ?`, w.Name).Scan(&id) != nil {
			// files_watch off: a big folder that is not a site's is not read
			// through without being asked to.
			res, err := s.db.Exec(`INSERT INTO sysusers (name, panel_user_id, ssh_mode, ssh_keys, files_watch) VALUES (?,?,'none','',0)`, w.Name, uid)
			if err != nil {
				return fmt.Errorf("account %s: %w", w.Name, err)
			}
			id, _ = res.LastInsertId()
			a.Owners = append(a.Owners, id)
			if err := a.mark(s.db, "sysusers", id); err != nil {
				return err
			}
		}
		ownerIDs[w.Name] = id
		if err := a.save(); err != nil {
			return err
		}
	}
	if err := s.adoptLocalConf(ctx, p, a); err != nil {
		return err
	}

	o.Logf("stopping the other panel")
	for _, u := range otherUnits {
		if systemctl(ctx, "is-active", "--quiet", u) != nil {
			continue
		}
		a.Units = append(a.Units, u)
		if systemctl(ctx, "is-enabled", "--quiet", u) != nil {
			a.Off = append(a.Off, u)
		}
		if err := a.save(); err != nil {
			return err
		}
		if err := systemctl(ctx, "disable", "--now", u); err != nil {
			return err
		}
	}
	o.Logf("setting its web server files aside: the sites are down from here")
	for _, f := range otherFiles {
		if _, err := os.Lstat(f); errors.Is(err, os.ErrNotExist) {
			continue
		}
		to := adoptDir + "/files" + f
		if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
			return err
		}
		// On record before it happens: an interruption in between must not
		// lose a file.
		a.Files = append(a.Files, f)
		if err := a.save(); err != nil {
			return err
		}
		if err := os.Rename(f, to); err != nil {
			return err
		}
	}

	for i := range p.man.Sites {
		if err := s.adoptSite(ctx, o, g, &p.man.Sites[i], ownerIDs, a); err != nil {
			return fmt.Errorf("site %s: %w", p.man.Sites[i].Domain, err)
		}
	}
	for _, d := range p.man.Databases {
		if err := s.adoptDB(d, g, a); err != nil {
			o.Logf("database %s: %v (left unlisted)", d.Name, err)
		}
	}
	return a.save()
}

// adoptLocalConf keeps the server's own lines that the other panel put into
// every site, and each site's own.
func (s *Server) adoptLocalConf(ctx context.Context, p *adoptPlan, a *adopted) error {
	put := func(path string, b []byte) error {
		if _, err := os.Lstat(path); err == nil {
			return nil // the administrator's, from before
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		a.Made = append(a.Made, path)
		if err := a.save(); err != nil {
			return err
		}
		return os.WriteFile(path, b, 0o644)
	}
	files, _ := filepath.Glob(otherIncludes + "/*.conf")
	for _, f := range files {
		if filepath.Base(f) == "letsencrypt.conf" {
			continue // certificates are this panel's now
		}
		b, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		if err := put(localConf+"/"+filepath.Base(f), b); err != nil {
			return err
		}
	}
	for _, x := range p.man.Sites {
		b, err := os.ReadFile(otherSiteIncludes + "/" + x.Owner + "/" + x.Domain + ".includes")
		if err != nil || x.Mode == "redirect" || strings.TrimSpace(stripConfComments(string(b))) == "" {
			continue
		}
		if err := put(localConf+"/"+x.Domain+"/own.conf", b); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) adoptSite(ctx context.Context, o AdoptOptions, g *migrator, x *MigSite, owners map[string]int64, a *adopted) error {
	site := &Site{Domain: x.Domain, Owner: x.Owner, Aliases: []string{}}
	in := adoptInput(x)
	if code, err := s.applyInput(ctx, site, &in); err != nil {
		return fmt.Errorf("%s: %v", code, err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO sites (domain, sysuser_id, doc_root, www, mode, php_version, proxy_port, enabled, max_body_mb,
		memory_limit, upload_max, max_exec_time, max_children, show_errors, force_https, hsts, created_by, php_extra, auth_user, auth_hash, redirect_url, php_module) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		site.Domain, owners[x.Owner], site.DocRoot, site.WWW, site.Mode, site.PHPVersion, site.ProxyPort, site.Enabled, site.MaxBodyMB,
		site.MemoryLimit, site.UploadMax, site.MaxExecTime, site.MaxChildren, site.ShowErrors, x.ForceHTTPS, x.HSTS, g.adminID, phpJSON(site.PHP), x.AuthUser, x.AuthHash, x.RedirectURL, site.PHPModule)
	if err != nil {
		return err
	}
	id, _ := res.LastInsertId()
	for _, al := range site.Aliases {
		if _, err := tx.Exec(`INSERT INTO site_aliases (site_id, name) VALUES (?, ?)`, id, al); err != nil {
			return fmt.Errorf("alias %s: %w", al, err)
		}
	}
	a.Sites = append(a.Sites, id)
	if err := a.mark(tx, "sites", id); err != nil {
		return err
	}
	if err := a.save(); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if c := x.Cert; c != nil && c.Cert != "" {
		var info agent.CertInfo
		if err := s.agent.Call(ctx, "ssl.install", agent.SSLInstallParams{SiteID: id, Cert: c.Cert, Key: c.Key}, &info); err != nil {
			return fmt.Errorf("certificate: %w", err)
		}
		names, _ := json.Marshal(info.Names)
		kind, renew := c.Kind, c.AutoRenew
		if kind != "letsencrypt" {
			kind, renew = "custom", false
		}
		if _, err := s.db.Exec(`INSERT OR REPLACE INTO certificates (site_id, kind, challenge, names, status, issuer, cert_names, not_before, not_after, auto_renew)
			VALUES (?, ?, ?, ?, 'active', ?, ?, ?, ?, ?)`, id, kind, c.Challenge, c.Names, info.Issuer, string(names), info.NotBefore, info.NotAfter, renew); err != nil {
			return fmt.Errorf("certificate: %w", err)
		}
	}
	if err := s.taskSiteApply(ctx, id, func(string, ...any) {}); err != nil {
		return err
	}
	o.Logf("site %s taken over", x.Domain)
	return nil
}

// adoptDB lists a database that is there; nothing changes in the server.
func (s *Server) adoptDB(d MigDB, g *migrator, a *adopted) error {
	if !agent.ValidDBName(d.Name) {
		return errors.New("the name does not fit this panel")
	}
	var n int
	if s.db.QueryRow(`SELECT COUNT(*) FROM databases WHERE engine = ? AND name = ?`, d.Engine, d.Name).Scan(&n) == nil && n > 0 {
		return nil // listed already
	}
	var site any
	var sid int64
	if d.Site != "" && s.db.QueryRow(`SELECT id FROM sites WHERE domain = ?`, d.Site).Scan(&sid) == nil {
		site = sid
	}
	res, err := s.db.Exec(`INSERT INTO databases (engine, name, user_id, site_id, comment) VALUES (?,?,?,?,?)`, d.Engine, d.Name, g.panelUser(d.PanelUser), site, d.Comment)
	if err != nil {
		return err
	}
	id, _ := res.LastInsertId()
	a.DBs = append(a.DBs, id)
	if err := a.mark(s.db, "databases", id); err != nil {
		return err
	}
	for _, u := range d.Users {
		if agent.ValidDBUser(u.Name) {
			_, _ = s.db.Exec(`INSERT INTO db_users (database_id, engine, name) VALUES (?,?,?)`, id, d.Engine, u.Name)
		}
	}
	return a.save()
}

// adoptVerify compares the answers with those from before.
func adoptVerify(ctx context.Context, o AdoptOptions, p *adoptPlan, a *adopted) error {
	addr := p.man.IP4
	if addr == "" {
		addr = "127.0.0.1"
	}
	var bad []string
	for _, b := range a.Probes {
		code, title := probe(ctx, addr, b.URL)
		for try := 0; code != b.Before && try < 5; try++ { // PHP is just starting
			time.Sleep(2 * time.Second)
			code, title = probe(ctx, addr, b.URL)
		}
		// It answered with an error before as well: no worse than it was.
		if code != b.Before && (b.Before > 0 && b.Before < 500 || code == 0) {
			bad = append(bad, fmt.Sprintf("%s answers %d, before: %d", b.URL, code, b.Before))
			continue
		}
		if title != b.Title && title == agent.NoSiteTitle {
			bad = append(bad, b.URL+" has no site")
			continue
		}
		if title != b.Title {
			o.Logf("look at %s: its title is %q, before: %q", b.URL, title, b.Title)
		}
		o.Logf("answers %d %s", code, b.URL)
	}
	if len(bad) > 0 {
		return errors.New(strings.Join(bad, "; "))
	}
	return nil
}

// AdoptBack undoes a take-over: the other panel serves the sites again and
// this one forgets them. Files, databases and accounts were never changed.
func (s *Server) AdoptBack(ctx context.Context, o AdoptOptions) error {
	a, err := loadAdopted()
	if errors.Is(err, os.ErrNotExist) {
		return errors.New("nothing was taken over")
	}
	if err != nil {
		return err
	}
	var errs []error
	add := func(err error) {
		if err != nil {
			errs = append(errs, err)
			o.Logf("%v", err)
		}
	}
	// Read before anything is changed: without knowing whose a record is, the
	// way back does not begin.
	drop := map[string][]adoptedRow{}
	for _, t := range []struct {
		table string
		ids   []int64
	}{{"sites", a.Sites}, {"databases", a.DBs}, {"sysusers", a.Owners}, {"users", a.Users}} {
		if drop[t.table], err = a.rows(s.db, t.table, t.ids); err != nil {
			return err
		}
	}
	// This panel's sites go before the other's files come back: the names
	// would be there twice.
	for _, x := range drop["sites"] {
		add(s.dropAdopted(ctx, x))
	}
	for _, f := range a.Files {
		from := adoptDir + "/files" + f
		if _, err := os.Lstat(from); errors.Is(err, os.ErrNotExist) {
			continue // not moved yet, or back already
		}
		if _, err := os.Lstat(f); err == nil {
			add(fmt.Errorf("%s is there again: its earlier copy stays in %s", f, from))
			continue
		}
		add(os.Rename(from, f))
	}
	for _, f := range a.Made {
		if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
			add(err)
		}
		if d := filepath.Dir(f); d != localConf {
			_ = os.Remove(d) // when empty
		}
	}
	for _, t := range [][]string{{"nginx", "-t", "-q"}, {"apache2ctl", "-t"}} {
		if out, err := exec.CommandContext(ctx, t[0], t[1:]...).CombinedOutput(); err != nil {
			add(fmt.Errorf("%s: %s", t[0], strings.TrimSpace(string(out))))
		}
	}
	if len(errs) == 0 {
		add(systemctl(ctx, "reload-or-restart", "apache2"))
		// A restart: addresses the other panel listens on are taken anew.
		add(systemctl(ctx, "restart", "nginx"))
	}
	for _, u := range a.Units {
		if slices.Contains(a.Off, u) {
			add(systemctl(ctx, "start", u)) // it did not start at boot before either
			continue
		}
		add(systemctl(ctx, "enable", "--now", u))
	}
	for _, t := range []struct{ table, only string }{
		{"databases", ""},
		// Only those nothing was added to since.
		{"sysusers", " AND NOT EXISTS (SELECT 1 FROM sites WHERE sysuser_id = sysusers.id)"},
		{"users", " AND role = 'user' AND NOT EXISTS (SELECT 1 FROM sysusers WHERE panel_user_id = users.id)"},
	} {
		for _, x := range drop[t.table] {
			_, err := s.db.Exec(`DELETE FROM `+t.table+` WHERE id = ? AND `+adoptMark[t.table]+` = ?`+t.only, x.id, x.mark)
			add(err)
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	for _, b := range a.Probes {
		if code, _ := probe(ctx, adoptAddr(), b.URL); code != b.Before {
			o.Logf("look at %s: answers %d, before: %d", b.URL, code, b.Before)
		}
	}
	o.Logf("the other panel serves the sites again")
	return os.Rename(adoptState, adoptState+".undone")
}

// dropAdopted takes a site of the take-over off this panel; its files stay.
func (s *Server) dropAdopted(ctx context.Context, r adoptedRow) error {
	x, err := scanSite(s.db.QueryRow(`SELECT `+siteCols+siteFrom+`WHERE s.id = ? AND s.gen = ?`, r.id, r.mark))
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("site %d: %w", r.id, err)
	}
	if err := s.agent.CallTimeout(ctx, 5*time.Minute, "site.remove", agent.SiteRemoveParams{ID: r.id, Domain: x.Domain, User: x.Owner, DocRoot: x.DocRoot}, nil); err != nil {
		return fmt.Errorf("site %s: %w", x.Domain, err)
	}
	if _, err := s.db.Exec(`DELETE FROM sites WHERE id = ? AND gen = ?`, r.id, r.mark); err != nil {
		return err
	}
	_, _ = s.db.Exec(`UPDATE tasks SET site_id = NULL WHERE site_id = ?`, r.id)
	return nil
}

// adoptAddr is this server's own public address.
func adoptAddr() string {
	list, _ := net.InterfaceAddrs()
	var ips []string
	for _, x := range list {
		if n, ok := x.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsGlobalUnicast() && !n.IP.IsPrivate() {
			ips = append(ips, n.IP.String())
		}
	}
	sort.Strings(ips)
	if len(ips) == 0 {
		return "127.0.0.1"
	}
	return ips[0]
}

// GiveDBTo hands the panel's database files to the panel's account: root
// may have made some of them while it had the database open.
func GiveDBTo(dataDir, name string) {
	u, err := user.Lookup(name)
	if err != nil {
		return
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	for _, f := range []string{"panel.db", "panel.db-wal", "panel.db-shm"} {
		_ = os.Lchown(filepath.Join(dataDir, f), uid, gid)
	}
}
