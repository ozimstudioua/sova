package panel

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"sova/internal/agent"
	"sova/internal/auth"
	"sova/internal/buildinfo"
	"sova/internal/sysinfo"
)

// Moving a whole server. The old server (source) hands out a one-day key;
// the new one (target) pulls the inventory, then site files, database dumps,
// certificates, DNS zones, cron jobs and accounts, keeping every password.

const migrateKeyPrefix = "sova1."

// ================================================================ source side

type exportState struct {
	Hash      string `json:"hash"`
	ExpiresAt int64  `json:"expires_at"`
	Fails     int    `json:"fails"`
	UsedAt    int64  `json:"used_at"`
}

type migrateKey struct {
	URL         string `json:"u"`
	Token       string `json:"t"`
	Fingerprint string `json:"f"`
}

func (s *Server) panelCertFile() string {
	if s.cfg.TLSCert != "" {
		return s.cfg.TLSCert
	}
	return filepath.Join(s.cfg.DataDir, "tls", "panel.crt")
}

func certFingerprint(file string) (string, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	blk, _ := pem.Decode(b)
	if blk == nil {
		return "", errors.New("no certificate")
	}
	if _, err := x509.ParseCertificate(blk.Bytes); err != nil {
		return "", err
	}
	sum := sha256.Sum256(blk.Bytes)
	return hex.EncodeToString(sum[:]), nil
}

func (s *Server) handleExportStatus(w http.ResponseWriter, r *http.Request) {
	var st exportState
	active := s.getSetting("migrate_export", &st) && st.Hash != "" && st.ExpiresAt > time.Now().Unix()
	writeJSON(w, 200, map[string]any{"active": active, "expires_at": st.ExpiresAt, "used_at": st.UsedAt})
}

func (s *Server) handleExportCreate(w http.ResponseWriter, r *http.Request) {
	if s.cfg.InsecureHTTP {
		apiError(w, 409, "migrate_needs_tls")
		return
	}
	fp, err := certFingerprint(s.panelCertFile())
	if err != nil {
		apiError(w, 500, "internal", err.Error())
		return
	}
	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	token := base64.RawURLEncoding.EncodeToString(raw)
	sum := sha256.Sum256([]byte(token))
	st := exportState{Hash: hex.EncodeToString(sum[:]), ExpiresAt: time.Now().Add(24 * time.Hour).Unix()}
	if err := s.setSetting("migrate_export", st); err != nil {
		apiError(w, 500, "internal")
		return
	}
	host := r.Host
	if _, _, err := net.SplitHostPort(host); err != nil {
		host = net.JoinHostPort(host, strconv.Itoa(s.panelPort()))
	}
	k, _ := json.Marshal(migrateKey{URL: "https://" + host, Token: token, Fingerprint: fp})
	s.audit(r, userFrom(r), "migrate.export_key", "", true, "valid 24h")
	writeJSON(w, 200, map[string]any{"key": migrateKeyPrefix + base64.RawURLEncoding.EncodeToString(k), "expires_at": st.ExpiresAt, "url": "https://" + host})
}

func (s *Server) handleExportRevoke(w http.ResponseWriter, r *http.Request) {
	_ = s.setSetting("migrate_export", exportState{})
	s.audit(r, userFrom(r), "migrate.export_revoke", "", true, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

var exportMu sync.Mutex

// exportAuth guards the endpoints the new server calls with the key.
func (s *Server) exportAuth(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		ip := limitKey(clientIP(r))
		if blocked, _ := s.exportLimit.Blocked(ip); blocked {
			apiError(w, http.StatusTooManyRequests, "too_many_attempts")
			return
		}
		if ok && strings.HasPrefix(token, "sc.") {
			s.serveClusterExport(w, r, token)
			return
		}
		exportMu.Lock()
		var st exportState
		s.getSetting("migrate_export", &st)
		sum := sha256.Sum256([]byte(token))
		good := ok && st.Hash != "" && st.ExpiresAt > time.Now().Unix() &&
			subtle.ConstantTimeCompare([]byte(hex.EncodeToString(sum[:])), []byte(st.Hash)) == 1
		if !good {
			if st.Hash == "" {
				// No export is open: nothing to guess, nothing worth a record.
				exportMu.Unlock()
				apiError(w, 401, "unauthorized")
				return
			}
			s.exportLimit.Fail(ip)
			st.Fails++
			if st.Fails >= 20 { // someone is guessing: the key is gone
				st = exportState{}
			}
			_ = s.setSetting("migrate_export", st)
			exportMu.Unlock()
			s.audit(r, nil, "migrate.export_access", r.URL.Path, false, "bad key")
			apiError(w, 401, "unauthorized")
			return
		}
		st.UsedAt = time.Now().Unix()
		_ = s.setSetting("migrate_export", st)
		exportMu.Unlock()
		h(w, r)
	}
}

// ---- the inventory

type MigUser struct {
	Login        string `json:"login"`
	PasswordHash string `json:"password_hash"`
	Email        string `json:"email"`
	FirstName    string `json:"first_name,omitempty"`
	LastName     string `json:"last_name,omitempty"`
	Phone        string `json:"phone,omitempty"`
	Lang         string `json:"lang"`
	TOTPSecret   string `json:"totp_secret"`
	TOTPEnabled  bool   `json:"totp_enabled"`
	Status       string `json:"status"`
	// Plan is the user's hosting plan, made here under the same name if missing.
	Plan *HostingPlan `json:"plan,omitempty"`
	SSH  string       `json:"ssh,omitempty"` // "": as in the plan
}

type MigOwner struct {
	Name      string `json:"name"`
	PanelUser string `json:"panel_user"`
	SSHMode   string `json:"ssh_mode"`
	SSHKeys   string `json:"ssh_keys"`
	Shadow    string `json:"shadow"`
}

type MigCert struct {
	Kind      string `json:"kind"`
	Challenge string `json:"challenge"`
	Names     string `json:"names"`
	AutoRenew bool   `json:"auto_renew"`
	Cert      string `json:"cert"`
	Key       string `json:"key"`
}

type MigSite struct {
	ID          int64  `json:"id"`
	Domain      string `json:"domain"`
	Owner       string `json:"owner"`
	DocRoot     string `json:"doc_root"`
	WWW         string `json:"www"`
	Mode        string `json:"mode"`
	PHPVersion  string `json:"php_version"`
	ProxyPort   int    `json:"proxy_port"`
	Enabled     bool   `json:"enabled"`
	MaxBodyMB   int    `json:"max_body_mb"`
	MemoryLimit string `json:"memory_limit"`
	UploadMax   string `json:"upload_max"`
	MaxExecTime int    `json:"max_exec_time"`
	MaxChildren int    `json:"max_children"`
	ShowErrors  bool   `json:"show_errors"`
	// PHPModule: PHP ran inside Apache there. Only a take-over in place
	// keeps it so.
	PHPModule   bool            `json:"php_module,omitempty"`
	sendmail    string          // its sendmail_path, also only for that
	PHP         *agent.PHPExtra `json:"php,omitempty"`
	ForceHTTPS  bool            `json:"force_https"`
	HSTS        bool            `json:"hsts"`
	Aliases     []string        `json:"aliases"`
	Cert        *MigCert        `json:"cert,omitempty"`
	RedirectURL string          `json:"redirect_url,omitempty"`
	// Settings made by hand on the old server that do not come along.
	Custom bool `json:"custom,omitempty"`
	// A site closed with a password stays closed.
	AuthUser string `json:"auth_user,omitempty"`
	AuthHash string `json:"auth_hash,omitempty"`
}

type MigDBUser struct {
	Name string        `json:"name"`
	Auth *agent.DBAuth `json:"auth,omitempty"`
}

type MigDB struct {
	Engine    string      `json:"engine"`
	Name      string      `json:"name"`
	PanelUser string      `json:"panel_user"`
	Site      string      `json:"site"`
	Comment   string      `json:"comment"`
	Users     []MigDBUser `json:"users"`
}

type MigRecord struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	TTL      int    `json:"ttl"`
	Priority int    `json:"priority"`
	Weight   int    `json:"weight"`
	Port     int    `json:"port"`
	Value    string `json:"value"`
}

type MigZone struct {
	Name      string            `json:"name"`
	PanelUser string            `json:"panel_user"`
	Records   []MigRecord       `json:"records"`
	DNSSEC    string            `json:"dnssec,omitempty"`
	Keys      map[string]string `json:"dnssec_keys,omitempty"` // key file name -> content
}

type MigFTP struct {
	Login   string `json:"login"`
	Owner   string `json:"owner"`
	Dir     string `json:"dir"`
	Hash    string `json:"hash"`
	Enabled bool   `json:"enabled"`
	Comment string `json:"comment"`
}

type MigCron struct {
	Owner    string `json:"owner"`
	Schedule string `json:"schedule"`
	Command  string `json:"command"`
	Comment  string `json:"comment"`
	Enabled  bool   `json:"enabled"`
}

type MigMailBox struct {
	Local        string `json:"local"`
	Hash         string `json:"hash"`
	QuotaMB      int    `json:"quota_mb"`
	Enabled      bool   `json:"enabled"`
	Forward      string `json:"forward"`
	KeepCopy     bool   `json:"keep_copy"`
	RelayForward bool   `json:"relay_forward"`
	AutoSubject  string `json:"auto_subject"`
	AutoBody     string `json:"auto_body"`
	Note         string `json:"note"`
}

type MigMailAlias struct {
	Local   string `json:"local"`
	Targets string `json:"targets"`
}

type MigMailDomain struct {
	Name      string         `json:"name"`
	PanelUser string         `json:"panel_user"`
	CatchAll  string         `json:"catch_all"`
	DKIMKey   string         `json:"dkim_key,omitempty"`
	Boxes     []MigMailBox   `json:"boxes"`
	Aliases   []MigMailAlias `json:"aliases"`
}

type MigMail struct {
	Hostname  string          `json:"hostname"`
	MaxSizeMB int             `json:"max_size_mb"`
	Webmail   bool            `json:"webmail"`
	Domains   []MigMailDomain `json:"domains"`
}

type Manifest struct {
	Version   string     `json:"version"`
	Hostname  string     `json:"hostname"`
	IP4       string     `json:"ip4"`
	IP6       string     `json:"ip6"`
	Users     []MigUser  `json:"users"`
	Owners    []MigOwner `json:"owners"`
	Sites     []MigSite  `json:"sites"`
	Databases []MigDB    `json:"databases"`
	Zones     []MigZone  `json:"zones"`
	Cron      []MigCron  `json:"cron"`
	FTP       []MigFTP   `json:"ftp,omitempty"`
	Mail      *MigMail   `json:"mail,omitempty"`
	// Incomplete: what the old server did not let be read, in words.
	Incomplete []string `json:"incomplete,omitempty"`
}

func (s *Server) buildManifest(ctx context.Context) (*Manifest, error) {
	return s.manifestFor(ctx, "")
}

func (s *Server) manifestFor(ctx context.Context, domain string) (*Manifest, error) {
	m := &Manifest{Version: buildinfo.Version, Users: []MigUser{}, Owners: []MigOwner{}, Sites: []MigSite{}, Databases: []MigDB{}, Zones: []MigZone{}, Cron: []MigCron{}}
	m.Hostname = sysinfo.Hostname()
	d := s.dnsSettings()
	m.IP4, m.IP6 = d.IP4, d.IP6
	if m.IP4 == "" && m.IP6 == "" {
		m.IP4, m.IP6 = detectIPs()
	}
	q := func(query string, args []any, scan func(*sql.Rows) error) error {
		rows, err := s.db.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if err := scan(rows); err != nil {
				return err
			}
		}
		return rows.Err()
	}
	err := q(`SELECT login, password_hash, email, first_name, last_name, phone, lang, totp_secret, totp_enabled, status, ssh FROM users WHERE role = 'user' AND guest = 0 AND trashed = 0 ORDER BY id`, nil, func(r *sql.Rows) error {
		var u MigUser
		err := r.Scan(&u.Login, &u.PasswordHash, &u.Email, &u.FirstName, &u.LastName, &u.Phone, &u.Lang, &u.TOTPSecret, &u.TOTPEnabled, &u.Status, &u.SSH)
		m.Users = append(m.Users, u)
		return err
	})
	if err != nil {
		return nil, err
	}
	for i := range m.Users {
		if p, err := scanHostingPlan(s.db.QueryRow(`SELECT `+planLimitCols+`WHERE id = (SELECT plan_id FROM users WHERE login = ?)`, m.Users[i].Login)); err == nil {
			p.ID, p.Users = 0, 0
			m.Users[i].Plan = p
		}
	}
	err = q(`SELECT su.name, COALESCE(u.login, ''), su.ssh_mode, su.ssh_keys FROM sysusers su LEFT JOIN users u ON u.id = su.panel_user_id AND u.trashed = 0 WHERE su.trashed = 0 ORDER BY su.id`, nil, func(r *sql.Rows) error {
		var o MigOwner
		err := r.Scan(&o.Name, &o.PanelUser, &o.SSHMode, &o.SSHKeys)
		m.Owners = append(m.Owners, o)
		return err
	})
	if err != nil {
		return nil, err
	}
	err = q(`SELECT s.id, s.domain, su.name, s.doc_root, s.www, s.mode, s.php_version, s.proxy_port, s.enabled, s.max_body_mb, s.memory_limit,
		s.upload_max, s.max_exec_time, s.max_children, s.show_errors, s.force_https, s.hsts, s.php_extra, s.auth_user, s.auth_hash, s.redirect_url,
		COALESCE(c.kind, ''), COALESCE(c.challenge, ''), COALESCE(c.names, '[]'), COALESCE(c.auto_renew, 0), COALESCE(c.not_after, 0)
		FROM sites s JOIN sysusers su ON su.id = s.sysuser_id LEFT JOIN certificates c ON c.site_id = s.id AND c.status = 'active'
		WHERE s.status != 'deleting' ORDER BY s.domain`, nil, func(r *sql.Rows) error {
		var x MigSite
		var c MigCert
		var notAfter int64
		var php string
		err := r.Scan(&x.ID, &x.Domain, &x.Owner, &x.DocRoot, &x.WWW, &x.Mode, &x.PHPVersion, &x.ProxyPort, &x.Enabled, &x.MaxBodyMB, &x.MemoryLimit,
			&x.UploadMax, &x.MaxExecTime, &x.MaxChildren, &x.ShowErrors, &x.ForceHTTPS, &x.HSTS, &php, &x.AuthUser, &x.AuthHash, &x.RedirectURL, &c.Kind, &c.Challenge, &c.Names, &c.AutoRenew, &notAfter)
		if c.Kind != "" && notAfter > time.Now().Unix() {
			x.Cert = &c
		}
		var pe agent.PHPExtra
		if json.Unmarshal([]byte(php), &pe) == nil && (pe.PM != "" || pe.MaxRequests != 0 || pe.IdleTimeout != 0 || len(pe.Ini) > 0) {
			x.PHP = &pe
		}
		x.Aliases = []string{}
		m.Sites = append(m.Sites, x)
		return err
	})
	if err != nil {
		return nil, err
	}
	for i := range m.Sites {
		_ = q(`SELECT name FROM site_aliases WHERE site_id = ? ORDER BY name`, []any{m.Sites[i].ID}, func(r *sql.Rows) error {
			var a string
			err := r.Scan(&a)
			m.Sites[i].Aliases = append(m.Sites[i].Aliases, a)
			return err
		})
	}
	err = q(`SELECT d.id, d.engine, d.name, COALESCE(u.login, ''), COALESCE(s.domain, ''), d.comment FROM databases d
		LEFT JOIN users u ON u.id = d.user_id AND u.trashed = 0 LEFT JOIN sites s ON s.id = d.site_id AND s.trashed = 0 WHERE d.trashed = 0 ORDER BY d.engine, d.name`, nil, func(r *sql.Rows) error {
		var x MigDB
		var id int64
		err := r.Scan(&id, &x.Engine, &x.Name, &x.PanelUser, &x.Site, &x.Comment)
		_ = q(`SELECT name FROM db_users WHERE database_id = ? ORDER BY id`, []any{id}, func(r2 *sql.Rows) error {
			var u MigDBUser
			err := r2.Scan(&u.Name)
			x.Users = append(x.Users, u)
			return err
		})
		m.Databases = append(m.Databases, x)
		return err
	})
	if err != nil {
		return nil, err
	}
	err = q(`SELECT z.id, z.name, COALESCE(u.login, ''), z.dnssec FROM dns_zones z LEFT JOIN users u ON u.id = z.user_id WHERE z.status != 'deleting' ORDER BY z.name`, nil, func(r *sql.Rows) error {
		var z MigZone
		var id int64
		err := r.Scan(&id, &z.Name, &z.PanelUser, &z.DNSSEC)
		z.Records = []MigRecord{}
		_ = q(`SELECT name, type, ttl, priority, weight, port, value FROM dns_records WHERE zone_id = ? AND acme = 0 ORDER BY id`, []any{id}, func(r2 *sql.Rows) error {
			var x MigRecord
			err := r2.Scan(&x.Name, &x.Type, &x.TTL, &x.Priority, &x.Weight, &x.Port, &x.Value)
			z.Records = append(z.Records, x)
			return err
		})
		m.Zones = append(m.Zones, z)
		return err
	})
	if err != nil {
		return nil, err
	}
	err = q(`SELECT f.login, su.name, f.dir, f.password_hash, f.enabled, f.comment FROM ftp_accounts f JOIN sysusers su ON su.id = f.sysuser_id ORDER BY f.login`, nil, func(r *sql.Rows) error {
		var f MigFTP
		err := r.Scan(&f.Login, &f.Owner, &f.Dir, &f.Hash, &f.Enabled, &f.Comment)
		m.FTP = append(m.FTP, f)
		return err
	})
	if err != nil {
		return nil, err
	}
	err = q(`SELECT su.name, c.schedule, c.command, c.comment, c.enabled FROM cron_jobs c JOIN sysusers su ON su.id = c.sysuser_id ORDER BY c.id`, nil, func(r *sql.Rows) error {
		var c MigCron
		err := r.Scan(&c.Owner, &c.Schedule, &c.Command, &c.Comment, &c.Enabled)
		m.Cron = append(m.Cron, c)
		return err
	})
	if err != nil {
		return nil, err
	}

	if st := s.mailStatus(ctx); st.Installed {
		set := s.mailSettings()
		mm := &MigMail{Hostname: set.Hostname, MaxSizeMB: set.MaxSizeMB, Webmail: st.Webmail, Domains: []MigMailDomain{}}
		err = q(`SELECT d.id, d.name, COALESCE(u.login, ''), d.catch_all FROM mail_domains d LEFT JOIN users u ON u.id = d.user_id ORDER BY d.name`, nil, func(r *sql.Rows) error {
			var d MigMailDomain
			var id int64
			err := r.Scan(&id, &d.Name, &d.PanelUser, &d.CatchAll)
			d.Boxes, d.Aliases = []MigMailBox{}, []MigMailAlias{}
			_ = q(`SELECT local, password_hash, quota_mb, enabled, forward, keep_copy, relay_forward, auto_subject, auto_body, note FROM mail_boxes WHERE domain_id = ? ORDER BY id`, []any{id}, func(r2 *sql.Rows) error {
				var b MigMailBox
				err := r2.Scan(&b.Local, &b.Hash, &b.QuotaMB, &b.Enabled, &b.Forward, &b.KeepCopy, &b.RelayForward, &b.AutoSubject, &b.AutoBody, &b.Note)
				d.Boxes = append(d.Boxes, b)
				return err
			})
			_ = q(`SELECT local, targets FROM mail_aliases WHERE domain_id = ? ORDER BY id`, []any{id}, func(r2 *sql.Rows) error {
				var a MigMailAlias
				err := r2.Scan(&a.Local, &a.Targets)
				d.Aliases = append(d.Aliases, a)
				return err
			})
			mm.Domains = append(mm.Domains, d)
			return err
		})
		if err != nil {
			return nil, err
		}
		m.Mail = mm
	}

	if domain != "" {
		m = clusterManifest(m, domain)
		if m == nil {
			return nil, errors.New("site unavailable")
		}
	}

	// What only the system knows.
	var p agent.MigrateSecretsParams
	for _, z := range m.Zones {
		if z.DNSSEC != "" {
			p.Zones = append(p.Zones, z.Name)
		}
	}
	if m.Mail != nil {
		for _, d := range m.Mail.Domains {
			p.Mail = append(p.Mail, d.Name)
		}
	}
	for _, o := range m.Owners {
		p.Owners = append(p.Owners, o.Name)
	}
	for _, d := range m.Databases {
		for _, u := range d.Users {
			p.DBUsers = append(p.DBUsers, agent.DBUserRef{Engine: d.Engine, Name: u.Name})
		}
	}
	for _, x := range m.Sites {
		if x.Cert != nil {
			p.Sites = append(p.Sites, x.ID)
		}
	}
	var sec agent.MigrateSecrets
	if err := s.agent.CallTimeout(ctx, 2*time.Minute, "migrate.secrets", p, &sec); err != nil {
		return nil, err
	}
	for i := range m.Owners {
		m.Owners[i].Shadow = sec.Shadow[m.Owners[i].Name]
	}
	for i := range m.Databases {
		for j := range m.Databases[i].Users {
			if a, ok := sec.DBAuth[m.Databases[i].Engine+":"+m.Databases[i].Users[j].Name]; ok {
				a := a
				m.Databases[i].Users[j].Auth = &a
			}
		}
	}
	if m.Mail != nil {
		for i := range m.Mail.Domains {
			m.Mail.Domains[i].DKIMKey = sec.DKIM[m.Mail.Domains[i].Name]
		}
	}
	for i := range m.Zones {
		m.Zones[i].Keys = sec.DNSSEC[m.Zones[i].Name]
	}
	for i := range m.Sites {
		if m.Sites[i].Cert == nil {
			continue
		}
		if pair, ok := sec.Certs[strconv.FormatInt(m.Sites[i].ID, 10)]; ok {
			m.Sites[i].Cert.Cert, m.Sites[i].Cert.Key = pair.Cert, pair.Key
		} else {
			m.Sites[i].Cert = nil
		}
	}
	return m, nil
}

func (s *Server) handleExportManifest(w http.ResponseWriter, r *http.Request) {
	m, err := s.buildManifest(r.Context())
	if err != nil {
		apiError(w, 500, "internal", err.Error())
		return
	}
	s.audit(r, nil, "migrate.export_access", "inventory", true, "")
	writeJSON(w, 200, m)
}

// handleExportItem builds one archive and streams it, then removes it.
func (s *Server) handleExportItem(w http.ResponseWriter, r *http.Request) {
	longTransfer(w)
	q := r.URL.Query()
	run := nowLocal().Format("20060102-150405") + "-export"
	var it agent.BackupItem
	var err error
	target := ""
	if r.PathValue("kind") == "mail" {
		target = q.Get("domain")
		var n int
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM mail_domains WHERE name = ?`, target).Scan(&n)
		if n == 0 {
			apiError(w, 404, "not_found")
			return
		}
		err = s.agent.CallTimeout(r.Context(), 6*time.Hour, "backup.mail", agent.BackupMailParams{Run: run, Domain: target}, &it)
	} else if r.PathValue("kind") == "site" {
		target = q.Get("domain")
		owner, dir, e := s.siteOwnerFolder(target)
		if e != nil {
			apiError(w, 404, "not_found")
			return
		}
		err = s.agent.CallTimeout(r.Context(), 6*time.Hour, "backup.site", agent.BackupSiteParams{Run: run, Owner: owner, Domain: target, Dir: dir}, &it)
	} else {
		engine, name := q.Get("engine"), q.Get("name")
		target = engine + ":" + name
		var n int
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM databases WHERE engine = ? AND name = ?`, engine, name).Scan(&n)
		if n == 0 {
			apiError(w, 404, "not_found")
			return
		}
		err = s.agent.CallTimeout(r.Context(), 6*time.Hour, "backup.db", agent.BackupDBParams{Run: run, Engine: engine, Name: name}, &it)
	}
	local := agent.BackupTarget{Type: "local"}
	defer func() {
		_ = s.agent.CallTimeout(context.Background(), time.Minute, "backup.delete", agent.BackupDeleteParams{Run: run, Target: local}, nil)
	}()
	if err != nil {
		apiError(w, 500, "export_failed", err.Error())
		return
	}
	var info agent.BackupItem
	rc, err := s.agent.Download(r.Context(), "backup.download", agent.BackupFileParams{Run: run, File: it.File, Target: local}, &info)
	if err != nil {
		apiError(w, 500, "export_failed", err.Error())
		return
	}
	defer rc.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size, 10))
	w.Header().Set("X-Sova-File", it.File)
	_, _ = io.Copy(w, rc)
	s.audit(r, nil, "migrate.export_access", target, true, bytesText(info.Size))
}

func bytesText(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
}

// ================================================================ target side

type MigItem struct {
	Kind   string `json:"kind"` // site | db | zone | mail
	Key    string `json:"key"`  // domain, engine:name, zone
	Status string `json:"status"`
	Note   string `json:"note,omitempty"`
	Error  string `json:"error,omitempty"`
	// The last bringing up to date from the old server (SSH moves).
	SyncedAt int64 `json:"synced_at,omitempty"`
	// TargetID and TargetGen: the site, database or mail domain made here
	// for it, so a later sync never touches another one that took the name
	// (and, SQLite reusing ids, the id) since.
	TargetID  int64  `json:"target_id,omitempty"`
	TargetGen string `json:"target_gen,omitempty"`
	SyncError string `json:"sync_error,omitempty"`
}

type Migration struct {
	ID         int64                  `json:"id"`
	Source     string                 `json:"source"`
	Status     string                 `json:"status"`
	Items      []MigItem              `json:"items"`
	ReplaceIPs bool                   `json:"replace_ips"`
	Accounts   map[string]*MigAccount `json:"accounts"`
	CreatedAt  int64                  `json:"created_at"`
	FinishedAt *int64                 `json:"finished_at"`
	manifest   string
	token, fp  string
}

func (s *Server) migration(id int64) (*Migration, error) {
	var m Migration
	var items, accounts string
	var fin sql.NullInt64
	err := s.db.QueryRow(`SELECT id, source, token, fingerprint, manifest, status, items, replace_ips, accounts, created_at, finished_at FROM migrations WHERE id = ?`, id).
		Scan(&m.ID, &m.Source, &m.token, &m.fp, &m.manifest, &m.Status, &items, &m.ReplaceIPs, &accounts, &m.CreatedAt, &fin)
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(accounts), &m.Accounts)
	if m.Accounts == nil {
		m.Accounts = map[string]*MigAccount{}
	}
	_ = json.Unmarshal([]byte(items), &m.Items)
	if m.Items == nil {
		m.Items = []MigItem{}
	}
	if fin.Valid {
		m.FinishedAt = &fin.Int64
	}
	return &m, nil
}

// sourceClient talks to the old server, trusting exactly its certificate.
func sourceClient(fp string) *http.Client {
	tr := &http.Transport{
		Proxy:                 nil,
		DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 6 * time.Hour, // the archive is made before the first byte
		TLSClientConfig: &tls.Config{
			MinVersion:         tls.VersionTLS12,
			InsecureSkipVerify: true, // replaced by the pin below
			VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
				if len(raw) == 0 {
					return errors.New("no certificate")
				}
				sum := sha256.Sum256(raw[0])
				if subtle.ConstantTimeCompare([]byte(hex.EncodeToString(sum[:])), []byte(fp)) != 1 {
					return errors.New("the old server's certificate does not match the key")
				}
				return nil
			},
		},
	}
	return &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func (m *Migration) get(ctx context.Context, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", m.Source+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+m.token)
	resp, err := sourceClient(m.fp).Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 {
		defer resp.Body.Close()
		var e struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&e)
		if resp.StatusCode == 401 {
			return nil, errors.New("the old server refused the key (expired or revoked?)")
		}
		return nil, fmt.Errorf("old server: %d %s %s", resp.StatusCode, e.Error, e.Message)
	}
	return resp, nil
}

func parseMigrateKey(k string) (*migrateKey, error) {
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(strings.TrimSpace(k), migrateKeyPrefix))
	var mk migrateKey
	if err != nil || !strings.HasPrefix(strings.TrimSpace(k), migrateKeyPrefix) || json.Unmarshal(b, &mk) != nil || mk.Token == "" || len(mk.Fingerprint) != 64 {
		return nil, errors.New("bad key")
	}
	u, err := url.Parse(mk.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Path != "" {
		return nil, errors.New("bad key")
	}
	return &mk, nil
}

func (s *Server) handleImportConnect(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Key     string `json:"key"`
		Address string `json:"address"` // replaces the host in the key
	}
	if !readJSON(w, r, &in) {
		return
	}
	mk, err := parseMigrateKey(in.Key)
	if err != nil {
		apiError(w, 400, "migrate_bad_key")
		return
	}
	src := mk.URL
	if a := strings.TrimSpace(in.Address); a != "" {
		u, _ := url.Parse(src)
		if _, _, err := net.SplitHostPort(a); err != nil {
			a = net.JoinHostPort(strings.Trim(a, "[]"), u.Port())
		}
		u.Host = a
		src = u.String()
	}
	m := &Migration{Source: src, token: mk.Token, fp: mk.Fingerprint}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	resp, err := m.get(ctx, "/api/migrate/source/manifest")
	if err != nil {
		apiError(w, 502, "migrate_connect", err.Error())
		return
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	var man Manifest
	if err != nil || json.Unmarshal(body, &man) != nil {
		apiError(w, 502, "migrate_connect", "unreadable answer")
		return
	}
	res, err := s.db.Exec(`INSERT INTO migrations (source, token, fingerprint, manifest) VALUES (?,?,?,?)`, src, mk.Token, mk.Fingerprint, string(body))
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	id, _ := res.LastInsertId()
	s.audit(r, userFrom(r), "migrate.connect", src, true, fmt.Sprintf("%d sites, %d databases, %d zones", len(man.Sites), len(man.Databases), len(man.Zones)))
	writeJSON(w, 201, map[string]int64{"id": id})
}

type previewItem struct {
	Kind     string   `json:"kind"`
	Key      string   `json:"key"`
	Owner    string   `json:"owner,omitempty"`
	Detail   string   `json:"detail,omitempty"`
	Conflict string   `json:"conflict,omitempty"` // why it cannot be moved
	Notes    []string `json:"notes"`
}

func (s *Server) handleImport(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	m, err := s.migration(id)
	if err != nil {
		apiError(w, 404, "not_found")
		return
	}
	var man Manifest
	_ = json.Unmarshal([]byte(m.manifest), &man)
	ctx := r.Context()
	dbst := s.dbStatus(ctx)
	dnsOn := s.dnsStatus(ctx).Installed
	done := map[string]bool{}
	for _, it := range m.Items {
		if it.Status == "done" {
			done[it.Kind+"|"+it.Key] = true
		}
	}
	items := []previewItem{}
	for _, x := range man.Sites {
		p := previewItem{Kind: "site", Key: x.Domain, Owner: x.Owner, Notes: []string{}}
		p.Detail = x.Mode
		if x.Mode == "php_fpm" || x.Mode == "apache" {
			p.Detail += " " + x.PHPVersion
			v, install := s.phpChoice(ctx, x.PHPVersion)
			if v != x.PHPVersion {
				p.Notes = append(p.Notes, "php:"+v)
			}
			if install {
				p.Notes = append(p.Notes, "install:php"+v)
			}
		}
		if x.Cert != nil {
			p.Notes = append(p.Notes, "ssl:"+x.Cert.Kind)
		}
		if x.AuthUser != "" {
			p.Notes = append(p.Notes, "auth")
		}
		if x.PHP != nil && x.PHP.Legacy {
			p.Notes = append(p.Notes, "legacy")
		}
		if x.Mode == "redirect" {
			p.Notes = append(p.Notes, "redirect:"+x.RedirectURL)
		}
		if x.Custom {
			p.Notes = append(p.Notes, "custom")
		}
		names := append([]string{x.Domain}, x.Aliases...)
		for _, n := range names {
			if s.nameTaken(n, 0) {
				p.Conflict = "exists"
			}
		}
		if done["site|"+x.Domain] {
			p.Conflict = "moved"
		}
		items = append(items, p)
	}
	for _, x := range man.Databases {
		p := previewItem{Kind: "db", Key: x.Engine + ":" + x.Name, Detail: x.Site, Notes: []string{}}
		if !engineInstalled(dbst, x.Engine) {
			p.Notes = append(p.Notes, "install:"+x.Engine)
		}
		for _, u := range x.Users {
			if u.Auth == nil {
				p.Notes = append(p.Notes, "new_password:"+u.Name)
			}
		}
		var users []string
		for _, u := range x.Users {
			users = append(users, u.Name)
		}
		if c := s.dbNamesFree(x.Engine, x.Name, ""); c != "" {
			p.Conflict = "exists"
		}
		for _, u := range users {
			if !s.dbUserUsable(x.Engine, u, x.PanelUser) {
				p.Conflict = "exists"
			}
		}
		if done["db|"+p.Key] {
			p.Conflict = "moved"
		}
		items = append(items, p)
	}
	for _, x := range man.Zones {
		p := previewItem{Kind: "zone", Key: x.Name, Detail: strconv.Itoa(len(x.Records)), Notes: []string{}}
		if !dnsOn {
			p.Notes = append(p.Notes, "install:dns")
		}
		var n int
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM dns_zones WHERE name = ?`, x.Name).Scan(&n)
		if n > 0 {
			p.Conflict = "exists"
		}
		if done["zone|"+x.Name] {
			p.Conflict = "moved"
		}
		items = append(items, p)
	}
	if man.Mail != nil {
		mailOn := s.mailStatus(r.Context()).Installed
		for _, x := range man.Mail.Domains {
			p := previewItem{Kind: "mail", Key: x.Name, Detail: strconv.Itoa(len(x.Boxes)), Notes: []string{}}
			if !mailOn {
				p.Notes = append(p.Notes, "install:mail")
			}
			var n int
			_ = s.db.QueryRow(`SELECT COUNT(*) FROM mail_domains WHERE name = ?`, x.Name).Scan(&n)
			if n > 0 {
				p.Conflict = "exists"
			}
			if done["mail|"+x.Name] {
				p.Conflict = "moved"
			}
			items = append(items, p)
		}
	}
	ip4, ip6 := detectIPs()
	if d := s.dnsSettings(); d.IP4 != "" || d.IP6 != "" {
		ip4, ip6 = d.IP4, d.IP6
	}
	writeJSON(w, 200, map[string]any{
		"migration": m, "preview": items, "source": map[string]string{"hostname": man.Hostname, "ip4": man.IP4, "ip6": man.IP6, "version": man.Version},
		"target": map[string]string{"ip4": ip4, "ip6": ip6}, "users": len(man.Users), "cron": len(man.Cron),
		"accounts":   s.previewAccounts(&man, m),
		"incomplete": man.Incomplete,
		"mail_from":  s.mailFrom(),
	})
}

func (s *Server) handleImports(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.Query(`SELECT id FROM migrations ORDER BY id DESC LIMIT 50`)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	list := []*Migration{}
	for _, id := range ids {
		if m, err := s.migration(id); err == nil {
			list = append(list, m)
		}
	}
	var st exportState
	active := s.getSetting("migrate_export", &st) && st.Hash != "" && st.ExpiresAt > time.Now().Unix()
	writeJSON(w, 200, map[string]any{"imports": list, "export": map[string]any{"active": active, "expires_at": st.ExpiresAt, "used_at": st.UsedAt}})
}

func (s *Server) handleImportStart(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	m, err := s.migration(id)
	if err != nil {
		apiError(w, 404, "not_found")
		return
	}
	var in struct {
		Sites      []string `json:"sites"`
		Databases  []string `json:"databases"`
		Zones      []string `json:"zones"`
		Mail       []string `json:"mail"`
		ReplaceIPs bool     `json:"replace_ips"`
		Accounts   []struct {
			Login string `json:"login"`
			Email string `json:"email"`
			Send  bool   `json:"send"`
		} `json:"accounts"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	for _, a := range in.Accounts {
		a.Email = strings.TrimSpace(a.Email)
		if a.Email != "" {
			if e, err := mail.ParseAddress(a.Email); err != nil || e.Address != a.Email || len(a.Email) > 200 {
				apiError(w, 400, "invalid_email", a.Login)
				return
			}
		}
		acc := m.Accounts[a.Login]
		if acc == nil {
			acc = &MigAccount{}
			m.Accounts[a.Login] = acc
		}
		acc.Email, acc.Send = a.Email, a.Send && a.Email != ""
	}
	if b, err := json.Marshal(m.Accounts); err == nil {
		_, _ = s.db.Exec(`UPDATE migrations SET accounts = ? WHERE id = ?`, string(b), id)
	}
	if m.Status == "running" || s.migrateQueued(id) {
		apiError(w, 409, "migrate_running")
		return
	}
	items := []MigItem{}
	keep := map[string]MigItem{}
	for _, it := range m.Items {
		if it.Status == "done" {
			keep[it.Kind+"|"+it.Key] = it
		}
	}
	add := func(kind string, keys []string) {
		for _, k := range keys {
			if it, ok := keep[kind+"|"+k]; ok {
				items = append(items, it)
				delete(keep, kind+"|"+k)
				continue
			}
			items = append(items, MigItem{Kind: kind, Key: k, Status: "pending"})
		}
	}
	add("site", in.Sites)
	add("db", in.Databases)
	add("zone", in.Zones)
	add("mail", in.Mail)
	for _, it := range keep {
		items = append(items, it)
	}
	if len(items) == 0 {
		apiError(w, 400, "bad_request")
		return
	}
	b, _ := json.Marshal(items)
	_, _ = s.db.Exec(`UPDATE migrations SET items = ?, replace_ips = ?, status = 'running', finished_at = NULL WHERE id = ?`, string(b), in.ReplaceIPs, id)
	u := userFrom(r)
	tid, qerr := s.enqueue("migrate.run", nil, u, m.Source, map[string]int64{"migration_id": id, "user_id": u.ID})
	if qerr != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, u, "migrate.start", m.Source, true, fmt.Sprintf("%d sites, %d databases, %d zones, %d mail domains", len(in.Sites), len(in.Databases), len(in.Zones), len(in.Mail)))
	writeJSON(w, 202, map[string]int64{"task_id": tid})
}

func (s *Server) migrateQueued(id int64) bool {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM tasks WHERE kind IN ('migrate.run', 'migrate.resync') AND status IN ('queued','running') AND json_extract(params, '$.migration_id') = ?`, id).Scan(&n)
	return n > 0
}

func (s *Server) handleImportDelete(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if s.migrateQueued(id) {
		apiError(w, 409, "migrate_running")
		return
	}
	_, _ = s.db.Exec(`DELETE FROM migrations WHERE id = ?`, id)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// phpFloor is the oldest PHP a moved site gets. PHP 5 and early 7 are long
// out of support: code written for them runs on 7.4, PHP 5 code with the
// compatibility layer (Legacy).
const phpFloor = "7.4"

// phpChoice is the PHP a moved site gets: its own version, never below
// phpFloor; when the repositories here do not have it and the extra PHP
// repository is not on yet, the same version from there (the move adds the
// repository); else the nearest newer one, else the default. install says
// it has to be installed first.
func (s *Server) phpChoice(ctx context.Context, want string) (string, bool) {
	st := s.stack(ctx)
	num := func(v string) float64 { f, _ := strconv.ParseFloat(v, 64); return f }
	if num(want) < num(phpFloor) {
		want = phpFloor
	}
	best := ""
	for _, p := range st.PHP {
		if p.Version == want {
			return want, !p.Installed
		}
		if num(p.Version) > num(want) && (best == "" || num(p.Version) < num(best)) {
			best = p.Version
		}
	}
	if phpRepoPossible(st) {
		return want, true
	}
	if best != "" {
		return best, !s.phpInstalled(ctx, best)
	}
	return st.DefaultPHP, false
}

// phpRepoPossible: the extra PHP repository is not on yet and can be added.
func phpRepoPossible(st agent.StackInfo) bool {
	return !st.ExtraRepo && (st.Distro == "ubuntu" || st.Distro == "debian")
}

// phpOffered: the repositories here have this PHP version.
func phpOffered(st agent.StackInfo, v string) bool {
	for _, p := range st.PHP {
		if p.Version == v {
			return true
		}
	}
	return false
}

// ---- the move itself

type migrator struct {
	s       *Server
	m       *Migration
	man     Manifest
	run     string
	adminID int64
	logf    func(string, ...any)
	users   map[string]int64 // login -> id here
	owners  map[string]bool  // owners set up in this run
	src     *sshSource       // the old server over SSH, once connected
	// passwords made for panel accounts in this run, by login
	passwords map[string]string
}

func (s *Server) taskMigrate(ctx context.Context, params string, logf func(string, ...any)) error {
	var in struct {
		MigrationID int64 `json:"migration_id"`
		UserID      int64 `json:"user_id"`
	}
	_ = json.Unmarshal([]byte(params), &in)
	m, err := s.migration(in.MigrationID)
	if err != nil {
		return errors.New("the move no longer exists")
	}
	g := &migrator{s: s, m: m, adminID: in.UserID, logf: logf, users: map[string]int64{}, owners: map[string]bool{}, passwords: map[string]string{},
		run: nowLocal().Format("20060102-150405") + "-migrate"}
	_ = json.Unmarshal([]byte(m.manifest), &g.man)
	defer func() {
		if g.src != nil {
			g.src.Close()
		}
		_ = s.agent.CallTimeout(context.Background(), time.Minute, "backup.delete", agent.BackupDeleteParams{Run: g.run, Target: agent.BackupTarget{Type: "local"}}, nil)
	}()

	failed := 0
	for i := range m.Items {
		it := &m.Items[i]
		if it.Status == "done" {
			continue
		}
		it.Status, it.Error, it.Note = "running", "", ""
		g.save("running")
		var note string
		var err error
		switch it.Kind {
		case "site":
			note, err = g.site(ctx, it.Key)
		case "db":
			if strings.HasPrefix(m.token, "sc.") && (m.Items[0].Kind != "site" || m.Items[0].Status != "done") {
				err = errors.New("site import did not finish")
			} else {
				note, err = g.database(ctx, it.Key)
			}
		case "zone":
			note, err = g.zone(ctx, it.Key)
		case "mail":
			note, err = g.mail(ctx, it.Key)
		}
		it.Note = note
		if err != nil {
			it.Status, it.Error = "failed", err.Error()
			failed++
			logf("%s %s: %v", it.Kind, it.Key, err)
		} else {
			it.Status = "done"
			it.TargetID, it.TargetGen = s.migTarget(it.Kind, it.Key, 0)
			logf("%s %s: done", it.Kind, it.Key)
		}
		if ctx.Err() != nil {
			break
		}
	}
	g.handOver()
	status := "done"
	if failed == len(m.Items) {
		status = "failed"
	} else if failed > 0 {
		status = "partial"
	}
	g.save(status)
	_, _ = s.db.Exec(`UPDATE migrations SET finished_at = unixepoch() WHERE id = ?`, m.ID)
	if failed > 0 {
		return fmt.Errorf("%d of %d items failed", failed, len(m.Items))
	}
	return nil
}

// migTarget finds what a moved item became here. notAfter > 0: only one
// made no later than that (for items recorded before they kept the id).
func (s *Server) migTarget(kind, key string, notAfter int64) (id int64, gen string) {
	if notAfter == 0 {
		notAfter = 1 << 62
	}
	switch kind {
	case "site":
		_ = s.db.QueryRow(`SELECT id, gen FROM sites WHERE domain = ? AND created_at <= ?`, key, notAfter).Scan(&id, &gen)
	case "db":
		engine, name, _ := strings.Cut(key, ":")
		_ = s.db.QueryRow(`SELECT id, gen FROM databases WHERE engine = ? AND name = ? AND created_at <= ?`, engine, name, notAfter).Scan(&id, &gen)
	case "mail":
		_ = s.db.QueryRow(`SELECT id, gen FROM mail_domains WHERE name = ? AND created_at <= ?`, key, notAfter).Scan(&id, &gen)
	case "zone":
		_ = s.db.QueryRow(`SELECT id FROM dns_zones WHERE name = ? AND created_at <= ?`, key, notAfter).Scan(&id)
	}
	return id, gen
}

// migBound makes sure the item knows which row it made. One recorded before
// rows had a gen is bound now, if what has the name is the same row (its id,
// where that was kept) and is no newer than the move.
func (s *Server) migBound(it *MigItem, finishedAt *int64) bool {
	if it.TargetGen != "" {
		return true
	}
	if finishedAt == nil {
		return false
	}
	id, gen := s.migTarget(it.Kind, it.Key, *finishedAt)
	if gen == "" || (it.TargetID != 0 && it.TargetID != id) {
		return false
	}
	it.TargetID, it.TargetGen = id, gen
	return true
}

func (g *migrator) save(status string) {
	b, _ := json.Marshal(g.m.Items)
	_, _ = g.s.db.Exec(`UPDATE migrations SET items = ?, status = ? WHERE id = ?`, string(b), status, g.m.ID)
}

// panelUser returns the id of a moved panel account, creating it once.
func (g *migrator) panelUser(login string) any {
	if login == "" {
		return nil
	}
	if id, ok := g.users[login]; ok {
		return id
	}
	var id int64
	if err := g.s.db.QueryRow(`SELECT id FROM users WHERE login = ?`, login).Scan(&id); err == nil {
		if strings.HasPrefix(g.m.token, "sc.") {
			return nil
		}
		g.users[login] = id
		return id
	}
	for _, u := range g.man.Users {
		if u.Login != login {
			continue
		}
		// Checked as if made here: the old server's data is not trusted blindly.
		if !loginRe.MatchString(u.Login) {
			g.logf("  panel account %q: not a valid login, skipped", login)
			return nil
		}
		if u.Status != "disabled" {
			u.Status = "active"
		}
		if len(u.Lang) > 8 {
			u.Lang = ""
		}
		acc := g.m.Accounts[u.Login]
		if acc != nil && acc.Email != "" {
			u.Email = acc.Email
		}
		first, _ := cleanName(u.FirstName)
		last, _ := cleanName(u.LastName)
		phone, ok := cleanPhone(u.Phone)
		if !ok {
			phone = ""
		}
		// No usable hash (another panel's are not portable): a new password,
		// sent or shown when the move ends.
		password := ""
		if u.PasswordHash == "" {
			password = genPassword()
			h, err := auth.HashPassword(password)
			if err != nil {
				return nil
			}
			u.PasswordHash = h
		}
		res, err := g.s.db.Exec(`INSERT INTO users (login, password_hash, role, status, email, first_name, last_name, phone, lang, totp_secret, totp_enabled) VALUES (?,?,'user',?,?,?,?,?,?,?,?)`,
			u.Login, u.PasswordHash, u.Status, u.Email, first, last, phone, u.Lang, u.TOTPSecret, u.TOTPEnabled)
		if err != nil {
			g.logf("  panel account %s: %v", login, err)
			return nil
		}
		id, _ = res.LastInsertId()
		g.users[login] = id
		g.logf("panel account %s moved", login)
		if password != "" {
			g.passwords[login] = password
		}
		if validAccess(u.SSH) {
			_, _ = g.s.db.Exec(`UPDATE users SET ssh = ? WHERE id = ?`, u.SSH, id)
		}
		if u.Plan != nil {
			if pid := g.plan(u.Plan); pid > 0 {
				_, _ = g.s.db.Exec(`UPDATE users SET plan_id = ? WHERE id = ?`, pid, id)
			}
		}
		return id
	}
	return nil
}

// plan finds the hosting plan with this name here or makes it with the old
// server's limits; a plan of the same name here keeps its own limits.
func (g *migrator) plan(p *HostingPlan) int64 {
	name := strings.TrimSpace(p.Name)
	if name == "" || len(name) > 60 {
		return 0
	}
	var id int64
	if g.s.db.QueryRow(`SELECT id FROM hosting_plans WHERE name = ?`, name).Scan(&id) == nil {
		return id
	}
	clamp := func(v int) int { return min(max(v, 0), 100000) }
	ssh := p.SSH
	if !validAccess(ssh) {
		ssh = defaultAccess
	}
	res, err := g.s.db.Exec(`INSERT INTO hosting_plans (name, sites, databases, ftp, mail_domains, mailboxes, dns_zones, cron, disk_mb,
		php_memory_mb, php_workers, php_time, upload_mb, cpu_percent, memory_mb, ssh) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		name, clamp(p.Sites), clamp(p.Databases), clamp(p.FTP), clamp(p.MailDomains), clamp(p.Mailboxes), clamp(p.DNSZones), clamp(p.Cron), min(max(p.DiskMB, 0), 100<<20),
		min(max(p.PHPMemoryMB, 0), 16384), min(max(p.PHPWorkers, 0), 500), min(max(p.PHPTime, 0), 86400), min(max(p.UploadMB, 0), 10240),
		min(max(p.CPUPercent, 0), 100*1024), min(max(p.MemoryMB, 0), 1<<24), ssh)
	if err != nil {
		return 0
	}
	id, _ = res.LastInsertId()
	g.logf("hosting plan %s made", name)
	return id
}

// fetch pulls one archive from the old server into this run's folder.
func (g *migrator) fetch(ctx context.Context, path string) (string, error) {
	if g.m.viaSSH() {
		return g.fetchSSH(ctx, path)
	}
	resp, err := g.m.get(ctx, path)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	file := resp.Header.Get("X-Sova-File")
	if !agent.ValidBackupFile(file) {
		return "", errors.New("the old server sent an unexpected file")
	}
	if err := g.s.agent.Upload(ctx, "backup.receive", agent.BackupReceiveParams{Run: g.run, File: file, Size: resp.ContentLength}, resp.Body); err != nil {
		return "", err
	}
	g.logf("  received %s (%s)", file, bytesText(resp.ContentLength))
	return file, nil
}

func (g *migrator) site(ctx context.Context, domain string) (string, error) {
	s := g.s
	var x *MigSite
	for i := range g.man.Sites {
		if g.man.Sites[i].Domain == domain {
			x = &g.man.Sites[i]
		}
	}
	if x == nil {
		return "", errors.New("not on the old server")
	}
	var o MigOwner
	for _, oo := range g.man.Owners {
		if oo.Name == x.Owner {
			o = oo
		}
	}
	notes := []string{}
	g.logf("site %s", domain)

	// Settings, validated as if typed in the panel.
	site := &Site{Domain: x.Domain, Owner: x.Owner, Aliases: []string{}}
	php := x.PHPVersion
	if x.Mode == "php_fpm" || x.Mode == "apache" {
		v, install := s.phpChoice(ctx, php)
		if st := s.stack(ctx); install && !phpOffered(st, v) && phpRepoPossible(st) {
			g.logf("  adding the extra PHP repository for PHP %s", v)
			if err := s.agent.CallTimeout(ctx, 30*time.Minute, "php.repo_enable", nil, nil); err != nil {
				g.logf("  PHP repository: %v", err)
			}
			s.invalidateStack()
			if !phpOffered(s.stack(ctx), v) {
				v, install = s.phpChoice(ctx, v)
			}
		}
		if install {
			g.logf("  installing PHP %s", v)
			if err := s.agent.CallTimeout(ctx, 40*time.Minute, "php.install", agent.PHPInstallParams{Version: v}, nil); err != nil {
				g.logf("  PHP %s: %v", v, err)
				v = s.stack(ctx).DefaultPHP
			}
			s.invalidateStack()
		}
		if v != php {
			notes = append(notes, "php:"+v)
		}
		php = v
	}
	in := siteInput{Aliases: &x.Aliases, WWW: &x.WWW, DocRoot: &x.DocRoot, Mode: &x.Mode, PHPVersion: &php, ProxyPort: &x.ProxyPort,
		Enabled: &x.Enabled, MaxBodyMB: &x.MaxBodyMB, MemoryLimit: &x.MemoryLimit, UploadMax: &x.UploadMax, MaxExecTime: &x.MaxExecTime,
		MaxChildren: &x.MaxChildren, ShowErrors: &x.ShowErrors, PHP: x.PHP, RedirectURL: &x.RedirectURL}
	if code, err := s.applyInput(ctx, site, &in); err != nil {
		return "", fmt.Errorf("%s: %v", code, err)
	}
	if !agent.ValidSysUser(x.Owner) {
		return "", errors.New("invalid owner name")
	}

	authUser, authHash := "", ""
	if x.AuthUser != "" {
		if !agent.ValidSiteAuth(x.AuthUser, x.AuthHash) {
			return "", errors.New("the site's password protection could not be moved; refusing to open it to everyone")
		}
		authUser, authHash = x.AuthUser, x.AuthHash
	}
	panelUser := g.panelUser(o.PanelUser) // before the transaction: SQLite has one writer
	if strings.HasPrefix(g.m.token, "sc.") && o.PanelUser != "" && panelUser == nil {
		return "", errors.New("cannot safely create the panel account for this site")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var ownerID int64
	newOwner := false
	var trashed bool
	if err := tx.QueryRow(`SELECT id, trashed FROM sysusers WHERE name = ?`, x.Owner).Scan(&ownerID, &trashed); err == nil {
		if strings.HasPrefix(g.m.token, "sc.") {
			return "", errors.New("owner already exists on this server")
		}
		if trashed {
			return "", fmt.Errorf("the owner account %s is in the trash here: put it back or delete it for good first", x.Owner)
		}
		// An owner that is already here: the moved files must not land in,
		// or be rolled back out of, a folder one of its sites uses.
		if other := s.docRootShared(ownerID, 0, site.DocRoot); other != "" {
			return "", fmt.Errorf("the folder www/%s is already used by %s here", site.DocRoot, other)
		}
	} else {
		res, err := tx.Exec(`INSERT INTO sysusers (name, panel_user_id, ssh_mode, ssh_keys) VALUES (?,?,?,?)`, x.Owner, panelUser, "none", "")
		if err != nil {
			return "", err
		}
		ownerID, _ = res.LastInsertId()
		newOwner = true
	}
	res, err := tx.Exec(`INSERT INTO sites (domain, sysuser_id, doc_root, www, mode, php_version, proxy_port, enabled, max_body_mb,
		memory_limit, upload_max, max_exec_time, max_children, show_errors, force_https, hsts, created_by, php_extra, auth_user, auth_hash, redirect_url) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		site.Domain, ownerID, site.DocRoot, site.WWW, site.Mode, site.PHPVersion, site.ProxyPort, site.Enabled, site.MaxBodyMB,
		site.MemoryLimit, site.UploadMax, site.MaxExecTime, site.MaxChildren, site.ShowErrors, x.ForceHTTPS, x.HSTS, g.adminID, phpJSON(site.PHP), authUser, authHash, x.RedirectURL)
	if err != nil {
		return "", errors.New("the domain is already used here")
	}
	siteID, _ := res.LastInsertId()
	for _, a := range site.Aliases {
		if _, err := tx.Exec(`INSERT INTO site_aliases (site_id, name) VALUES (?, ?)`, siteID, a); err != nil {
			return "", fmt.Errorf("alias %s is already used here", a)
		}
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	// A half-moved site is taken away again, so the move can simply be rerun.
	fail := func(err error) (string, error) {
		_ = s.agent.CallTimeout(context.Background(), 10*time.Minute, "site.remove", agent.SiteRemoveParams{
			ID: siteID, Domain: site.Domain, User: x.Owner, DocRoot: site.DocRoot, RemoveFiles: true}, nil)
		_, _ = s.db.Exec(`DELETE FROM sites WHERE id = ?`, siteID)
		if newOwner {
			_, _ = s.db.Exec(`DELETE FROM sysusers WHERE id = ?`, ownerID)
		}
		return strings.Join(notes, " "), err
	}
	if err := s.taskSiteApply(ctx, siteID, g.logf); err != nil {
		return fail(err)
	}

	// Files.
	file, err := g.fetch(ctx, "/api/migrate/source/site?domain="+url.QueryEscape(domain))
	if err != nil {
		return fail(fmt.Errorf("files: %w", err))
	}
	quiet := s.panelWriting(x.Owner, "www/"+siteFolderOf(site.DocRoot, domain), "move")
	err = s.agent.CallTimeout(ctx, 6*time.Hour, "backup.restore_site", agent.BackupRestoreSiteParams{
		BackupFileParams: agent.BackupFileParams{Run: g.run, File: file, Target: agent.BackupTarget{Type: "local"}}, Owner: x.Owner, Domain: domain, Dir: siteFolderOf(site.DocRoot, domain)}, nil)
	s.panelWrote(x.Owner, quiet, true)
	if err != nil {
		return fail(fmt.Errorf("files: %w", err))
	}
	// PHP settings in .htaccess: PHP-FPM does not read them, and Apache
	// without its PHP module answers 500 to them. They go to .user.ini.
	if x.Mode == "php_fpm" || x.Mode == "apache" {
		var hr agent.HtaccessPHPResult
		if err := s.agent.CallTimeout(ctx, 30*time.Minute, "site.htaccess_php", agent.HtaccessPHPParams{
			Owner: x.Owner, DocRoot: site.DocRoot, Legacy: site.PHP.Legacy}, &hr); err != nil {
			g.logf("  .htaccess: %v", err)
			notes = append(notes, "htaccess_failed")
		} else {
			if len(hr.Moved) > 0 {
				g.logf("  PHP settings moved from .htaccess to .user.ini: %s", strings.Join(hr.Moved, ", "))
				notes = append(notes, fmt.Sprintf("htaccess_php:%d", len(hr.Moved)))
			}
			if len(hr.Left) > 0 {
				g.logf("  .htaccess with PHP settings left as they were: %s", strings.Join(hr.Left, ", "))
				notes = append(notes, fmt.Sprintf("htaccess_left:%d", len(hr.Left)))
			}
		}
	}

	// Certificate, so HTTPS works the moment DNS points here.
	if c := x.Cert; c != nil && c.Cert != "" {
		var info agent.CertInfo
		if err := s.agent.Call(ctx, "ssl.install", agent.SSLInstallParams{SiteID: siteID, Cert: c.Cert, Key: c.Key}, &info); err != nil {
			notes = append(notes, "ssl_failed")
			g.logf("  certificate: %v", err)
		} else {
			names, _ := json.Marshal(info.Names)
			kind := c.Kind
			if kind != "letsencrypt" {
				kind, c.AutoRenew = "custom", false
			}
			_, _ = s.db.Exec(`INSERT OR REPLACE INTO certificates (site_id, kind, challenge, names, status, issuer, cert_names, not_before, not_after, auto_renew)
				VALUES (?, ?, ?, ?, 'active', ?, ?, ?, ?, ?)`, siteID, kind, c.Challenge, c.Names, info.Issuer, string(names), info.NotBefore, info.NotAfter, c.AutoRenew)
			if err := s.taskSiteApply(ctx, siteID, g.logf); err != nil {
				return fail(err)
			}
			notes = append(notes, "ssl")
		}
	}

	// The owner's way in, with the same password and keys.
	if newOwner || !g.owners[x.Owner] {
		g.owners[x.Owner] = true
		mode := o.SSHMode
		if mode == "" {
			mode = "none"
		}
		var keys []string
		for _, k := range strings.Split(o.SSHKeys, "\n") {
			if strings.TrimSpace(k) != "" {
				keys = append(keys, k)
			}
		}
		if newOwner {
			p := agent.SSHAccessParams{Owner: x.Owner, Mode: mode, Keys: keys}
			if agent.ValidCryptHash(o.Shadow) {
				p.PasswordHash = o.Shadow
			}
			if err := s.agent.CallTimeout(ctx, 2*time.Minute, "ssh.access", p, nil); err != nil {
				notes = append(notes, "access_failed")
				g.logf("  SFTP/SSH access: %v", err)
			} else {
				_, _ = s.db.Exec(`UPDATE sysusers SET ssh_mode = ?, ssh_keys = ?, ssh_pass = ? WHERE id = ?`, mode, strings.Join(keys, "\n"), mode != "none" && p.PasswordHash != "", ownerID)
				s.keepAccess(x.Owner)
			}
			n := 0
			for _, c := range g.man.Cron {
				if c.Owner == x.Owner && agent.ValidCronSchedule(c.Schedule) && agent.ValidCronCommand(c.Command) {
					_, _ = s.db.Exec(`INSERT INTO cron_jobs (sysuser_id, schedule, command, comment, enabled) VALUES (?,?,?,?,?)`, ownerID, c.Schedule, c.Command, c.Comment, c.Enabled)
					n++
				}
			}
			if n > 0 {
				if err := s.applyCronCtx(ctx, x.Owner); err != nil {
					notes = append(notes, "cron_failed")
				} else {
					notes = append(notes, "cron:"+strconv.Itoa(n))
				}
			}
			if nf := g.ftp(ctx, x.Owner, ownerID); nf > 0 {
				notes = append(notes, "ftp:"+strconv.Itoa(nf))
			}
		}
	}
	return strings.Join(notes, " "), nil
}

// ftp moves an owner's FTP accounts with their passwords, installing the
// FTP server when the old one had accounts.
func (g *migrator) ftp(ctx context.Context, owner string, ownerID int64) int {
	s := g.s
	var list []MigFTP
	for _, f := range g.man.FTP {
		if f.Owner == owner && agent.ValidFTPLogin(f.Login) && agent.ValidFTPDir(f.Dir) && agent.ValidCryptHash(f.Hash) {
			list = append(list, f)
		}
	}
	if len(list) == 0 {
		return 0
	}
	if !s.ftpStatus(ctx).Installed {
		g.logf("  installing the FTP server")
		if err := s.taskFTPInstall(ctx, g.logf); err != nil {
			g.logf("  FTP server: %v", err)
			return 0
		}
	}
	n := 0
	for _, f := range list {
		if _, err := s.db.Exec(`INSERT INTO ftp_accounts (login, sysuser_id, dir, password_hash, enabled, comment) VALUES (?,?,?,?,?,?)`,
			f.Login, ownerID, f.Dir, f.Hash, f.Enabled, f.Comment); err != nil {
			g.logf("  FTP account %s is already used here", f.Login)
			continue
		}
		n++
	}
	if err := s.applyFTP(ctx); err != nil {
		g.logf("  FTP accounts: %v", err)
	}
	return n
}

func (g *migrator) database(ctx context.Context, key string) (string, error) {
	s := g.s
	var x *MigDB
	for i := range g.man.Databases {
		if g.man.Databases[i].Engine+":"+g.man.Databases[i].Name == key {
			x = &g.man.Databases[i]
		}
	}
	if x == nil {
		return "", errors.New("not on the old server")
	}
	if len(x.Users) == 0 {
		return "", errors.New("the database has no user")
	}
	notes := []string{}
	g.logf("database %s", key)
	if !engineInstalled(s.dbStatus(ctx), x.Engine) {
		g.logf("  installing %s", x.Engine)
		if err := s.agent.CallTimeout(ctx, 30*time.Minute, "db.install", agent.DBInstallParams{Engine: x.Engine}, nil); err != nil {
			return "", err
		}
		notes = append(notes, "installed:"+x.Engine)
	}
	if c := s.dbNamesFree(x.Engine, x.Name, ""); c != "" {
		return "", errors.New("already exists here: " + c)
	}
	if !s.dbUserUsable(x.Engine, x.Users[0].Name, x.PanelUser) {
		return "", errors.New("already exists here: dbuser_exists")
	}
	// A user may come with several databases (one login for all of a
	// client's sites): the first makes it, the rest only add theirs.
	// Whether a user is shared is settled together with its links: a
	// deletion elsewhere must not drop the user between the two.
	s.dbUsersMu.Lock()
	unlock := sync.OnceFunc(s.dbUsersMu.Unlock)
	defer unlock()
	existing := func(u MigDBUser) bool {
		var n int
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM db_users WHERE engine = ? AND name = ?`, x.Engine, u.Name).Scan(&n)
		return n > 0
	}
	create := func(u MigDBUser, add bool) error {
		p := agent.DBCreateParams{Engine: x.Engine, Name: x.Name, User: u.Name, AddUser: add, Existing: existing(u)}
		if add {
			p.Owner = x.Users[0].Name
		}
		switch {
		case p.Existing:
		case u.Auth != nil:
			p.Hash = u.Auth
		default:
			p.Password = genPassword()
			notes = append(notes, "password:"+u.Name+"="+p.Password)
		}
		return s.agent.CallTimeout(ctx, 2*time.Minute, "db.create", p, nil)
	}
	if err := create(x.Users[0], false); err != nil {
		return "", err
	}
	var siteID any
	if x.Site != "" {
		var id int64
		if s.db.QueryRow(`SELECT id FROM sites WHERE domain = ?`, x.Site).Scan(&id) == nil {
			siteID = id
		}
	}
	res, err := s.db.Exec(`INSERT INTO databases (engine, name, user_id, site_id, comment) VALUES (?,?,?,?,?)`, x.Engine, x.Name, g.panelUser(x.PanelUser), siteID, x.Comment)
	if err != nil {
		return "", err
	}
	dbID, _ := res.LastInsertId()
	if _, err := s.db.Exec(`INSERT INTO db_users (database_id, engine, name) VALUES (?,?,?)`, dbID, x.Engine, x.Users[0].Name); err != nil {
		return "", err
	}
	for _, u := range x.Users[1:] {
		if !s.dbUserUsable(x.Engine, u.Name, x.PanelUser) {
			notes = append(notes, "user_exists:"+u.Name)
			continue
		}
		if err := create(u, true); err != nil {
			notes = append(notes, "user_failed:"+u.Name)
			continue
		}
		if _, err := s.db.Exec(`INSERT INTO db_users (database_id, engine, name) VALUES (?,?,?)`, dbID, x.Engine, u.Name); err != nil {
			notes = append(notes, "user_failed:"+u.Name)
		}
	}

	unlock()

	file, err := g.fetch(ctx, "/api/migrate/source/db?engine="+url.QueryEscape(x.Engine)+"&name="+url.QueryEscape(x.Name))
	if err != nil {
		return strings.Join(notes, " "), fmt.Errorf("data: %w", err)
	}
	if err := s.agent.CallTimeout(ctx, 6*time.Hour, "backup.restore_db", agent.BackupRestoreDBParams{
		BackupFileParams: agent.BackupFileParams{Run: g.run, File: file, Target: agent.BackupTarget{Type: "local"}}, Engine: x.Engine, Name: x.Name}, nil); err != nil {
		return strings.Join(notes, " "), fmt.Errorf("data: %w", err)
	}
	return strings.Join(notes, " "), nil
}

// dbUserUsable: a moved database may use this user name: it is free, or
// already the same client's (another of its databases came first).
func (s *Server) dbUserUsable(engine, user, panelUser string) bool {
	var other int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM db_users du JOIN databases d ON d.id = du.database_id
		LEFT JOIN users u ON u.id = d.user_id
		WHERE du.engine = ? AND du.name = ? AND COALESCE(u.login, '') <> ?`, engine, user, panelUser).Scan(&other)
	return other == 0
}

func (g *migrator) zone(ctx context.Context, name string) (string, error) {
	s := g.s
	var x *MigZone
	for i := range g.man.Zones {
		if g.man.Zones[i].Name == name {
			x = &g.man.Zones[i]
		}
	}
	if x == nil {
		return "", errors.New("not on the old server")
	}
	notes := []string{}
	if !s.dnsStatus(ctx).Installed {
		g.logf("installing BIND")
		if err := s.agent.CallTimeout(ctx, 30*time.Minute, "dns.install", nil, nil); err != nil {
			return "", err
		}
		notes = append(notes, "installed:dns")
	}
	ip4, ip6 := detectIPs()
	if d := s.dnsSettings(); d.IP4 != "" || d.IP6 != "" {
		ip4, ip6 = d.IP4, d.IP6
	}
	owner := g.panelUser(x.PanelUser)
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO dns_zones (name, user_id) VALUES (?, ?)`, x.Name, owner)
	if err != nil {
		return "", errors.New("the zone already exists here")
	}
	zoneID, _ := res.LastInsertId()
	// Signed zones keep their keys, so the DS at the registrar stays valid.
	if x.DNSSEC == "on" || x.DNSSEC == "insecure" {
		switch err := s.agent.Call(ctx, "dns.dnssec_import", agent.DNSSECImportParams{Zone: x.Name, Files: x.Keys}, nil); {
		case len(x.Keys) == 0:
			g.logf("  DNSSEC keys not received: the zone is moved unsigned; remove the DS record at the registrar")
		case err != nil:
			g.logf("  DNSSEC keys: %v; the zone is moved unsigned", err)
		default:
			if _, err := tx.Exec(`UPDATE dns_zones SET dnssec = ? WHERE id = ?`, x.DNSSEC, zoneID); err != nil {
				return "", err
			}
			notes = append(notes, "dnssec")
		}
	}
	replaced := 0
	for _, r := range x.Records {
		v := r.Value
		if g.m.ReplaceIPs {
			if r.Type == "A" && g.man.IP4 != "" && ip4 != "" && v == g.man.IP4 {
				v = ip4
				replaced++
			}
			if r.Type == "AAAA" && g.man.IP6 != "" && ip6 != "" && v == g.man.IP6 {
				v = ip6
				replaced++
			}
			if r.Type == "TXT" && strings.HasPrefix(v, "v=spf1") {
				nv := v
				if g.man.IP4 != "" && ip4 != "" {
					nv = strings.ReplaceAll(nv, "ip4:"+g.man.IP4, "ip4:"+ip4)
				}
				if g.man.IP6 != "" && ip6 != "" {
					nv = strings.ReplaceAll(nv, "ip6:"+g.man.IP6, "ip6:"+ip6)
				}
				if nv != v {
					v = nv
					replaced++
				}
			}
		}
		if _, err := tx.Exec(`INSERT INTO dns_records (zone_id, name, type, ttl, priority, weight, port, value) VALUES (?,?,?,?,?,?,?,?)`,
			zoneID, r.Name, r.Type, r.TTL, r.Priority, r.Weight, r.Port, v); err != nil {
			return "", err
		}
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	if replaced > 0 {
		notes = append(notes, "ips:"+strconv.Itoa(replaced))
	}
	if err := s.applyZone(ctx, zoneID, g.logf); err != nil {
		return strings.Join(notes, " "), err
	}
	return strings.Join(notes, " "), nil
}

// mail moves one mail domain: mailboxes with their passwords, aliases,
// the DKIM key (DNS stays valid) and the stored mail.
func (g *migrator) mail(ctx context.Context, name string) (string, error) {
	s := g.s
	if !agent.ValidMailDomain(name) {
		return "", errors.New("invalid mail domain")
	}
	if g.man.Mail == nil {
		return "", errors.New("not on the old server")
	}
	var x *MigMailDomain
	for i := range g.man.Mail.Domains {
		if g.man.Mail.Domains[i].Name == name {
			x = &g.man.Mail.Domains[i]
		}
	}
	if x == nil {
		return "", errors.New("not on the old server")
	}
	notes := []string{}
	if !s.mailStatus(ctx).Installed {
		host := g.man.Mail.Hostname
		if host == "" {
			host = sysinfo.Hostname()
		}
		g.logf("installing the mail server as %s", host)
		set := s.mailSettings()
		set.Hostname = host
		if g.man.Mail.MaxSizeMB > 0 {
			set.MaxSizeMB = g.man.Mail.MaxSizeMB
		}
		if err := s.setSetting("mail", set); err != nil {
			return "", err
		}
		var res agent.MailApplyResult
		if err := s.agent.CallTimeout(ctx, 40*time.Minute, "mail.install", agent.MailInstallParams{Hostname: host, Webmail: g.man.Mail.Webmail}, &res); err != nil {
			return "", err
		}
		s.mailFirewall(ctx, g.logf)
		notes = append(notes, "installed:mail")
	}
	if set := s.mailSettings(); set.Hostname == "" {
		set.Hostname = g.man.Mail.Hostname
		if err := s.setSetting("mail", set); err != nil {
			return "", err
		}
	}
	owner := g.panelUser(x.PanelUser)
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO mail_domains (name, user_id, catch_all) VALUES (?, ?, ?)`, x.Name, owner, x.CatchAll)
	if err != nil {
		return "", errors.New("the mail domain already exists here")
	}
	domID, _ := res.LastInsertId()
	for _, b := range x.Boxes {
		if !agent.ValidMailLocal(b.Local) || !agent.ValidMailHash(b.Hash) {
			g.logf("  mailbox %s@%s: unusable password hash, skipped", b.Local, x.Name)
			continue
		}
		if _, err := tx.Exec(`INSERT INTO mail_boxes (domain_id, local, password_hash, quota_mb, enabled, forward, keep_copy, relay_forward, auto_subject, auto_body, note)
			VALUES (?,?,?,?,?,?,?,?,?,?,?)`, domID, b.Local, b.Hash, b.QuotaMB, b.Enabled, b.Forward, b.KeepCopy, b.RelayForward, b.AutoSubject, b.AutoBody, b.Note); err != nil {
			return "", err
		}
	}
	for _, a := range x.Aliases {
		if _, err := tx.Exec(`INSERT INTO mail_aliases (domain_id, local, targets) VALUES (?,?,?)`, domID, a.Local, a.Targets); err != nil {
			return "", err
		}
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	// Until the mail is in, a failure undoes the domain so a retry starts clean.
	ok := false
	defer func() {
		if !ok {
			_, _ = s.db.Exec(`DELETE FROM mail_domains WHERE id = ?`, domID)
			_ = s.applyMail(context.Background(), func(string, ...any) {})
		}
	}()
	if x.DKIMKey != "" {
		if err := s.agent.Call(ctx, "mail.dkim_import", agent.DKIMImportParams{Domain: x.Name, Key: x.DKIMKey}, nil); err != nil {
			g.logf("  DKIM key: %v (a new one is made; update the DNS record)", err)
		} else {
			notes = append(notes, "dkim")
		}
	}
	if err := s.applyMail(ctx, g.logf); err != nil {
		return strings.Join(notes, " "), err
	}
	file, err := g.fetch(ctx, "/api/migrate/source/mail?domain="+url.QueryEscape(x.Name))
	if err != nil {
		return strings.Join(notes, " "), err
	}
	fp := agent.BackupFileParams{Run: g.run, File: file, Target: agent.BackupTarget{Type: "local"}}
	if err := s.agent.CallTimeout(ctx, 6*time.Hour, "backup.restore_mail", agent.BackupRestoreMailParams{BackupFileParams: fp, Domain: x.Name}, nil); err != nil {
		return strings.Join(notes, " "), err
	}
	ok = true
	notes = append(notes, "boxes:"+strconv.Itoa(len(x.Boxes)))
	return strings.Join(notes, " "), nil
}
