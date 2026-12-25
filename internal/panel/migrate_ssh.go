package panel

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"database/sql"
	"encoding/csv"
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
	"regexp"
	"sort"
	"sova/internal/auth"
	"sova/internal/sysinfo"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"sova/internal/agent"
)

// Moving from a server run by another panel with the standard layout
// (/var/www/<user>/data/www/<domain>, the panel's data in SQLite). This
// server signs in over SSH and only reads there: the panel's database,
// password files, site folders, database dumps and mail, streamed back.
// Nothing is installed or written on the old server.

const (
	otherSiteIncludes = "/etc/nginx/fastpanel2-sites"
	otherPanelDB      = "/usr/local/fastpanel2/app/db/fastpanel2.db"
	otherCertDir      = "/var/www/httpd-cert"
	otherDKIMDir      = "/etc/exim4/dkim"
	otherMailPass     = "/etc/dovecot/dovecot.passwd"
	otherFTPPass      = "/etc/proftpd/ftpd.passwd"
	sshSourceScheme   = "ssh://"
)

type sshCreds struct {
	User     string `json:"user"`
	Password string `json:"password,omitempty"`
}

// shq quotes one shell word.
func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// migrateSSHKey is this server's own key for signing in to old servers,
// made once; the administrator adds its public half there.
func (s *Server) migrateSSHKey() (ssh.Signer, string, error) {
	var st struct {
		Key string `json:"key"`
	}
	if !s.getSetting("migrate_ssh_key", &st) || st.Key == "" {
		_, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, "", err
		}
		b, err := x509.MarshalPKCS8PrivateKey(priv)
		if err != nil {
			return nil, "", err
		}
		st.Key = string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: b}))
		if err := s.setSetting("migrate_ssh_key", st); err != nil {
			return nil, "", err
		}
	}
	signer, err := ssh.ParsePrivateKey([]byte(st.Key))
	if err != nil {
		return nil, "", err
	}
	host := sysinfo.Hostname()
	pub := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))) + " sova-move@" + host
	return signer, pub, nil
}

func (s *Server) handleMigrateSSHKey(w http.ResponseWriter, r *http.Request) {
	_, pub, err := s.migrateSSHKey()
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	writeJSON(w, 200, map[string]string{"public_key": pub})
}

type sshSource struct {
	c    *ssh.Client
	addr string
	// hostKey: the key the server showed (and that matched the pin).
	hostKey ssh.PublicKey
}

// dialSource signs in to the old server. fp pins its host key; empty takes
// the key it shows (and returns it, for the first connection).
func (s *Server) dialSource(ctx context.Context, addr string, cr sshCreds, fp string) (*sshSource, string, error) {
	var auth []ssh.AuthMethod
	if cr.Password != "" {
		auth = append(auth, ssh.Password(cr.Password))
	} else {
		signer, _, err := s.migrateSSHKey()
		if err != nil {
			return nil, "", err
		}
		auth = append(auth, ssh.PublicKeys(signer))
	}
	seen := ""
	var seenKey ssh.PublicKey
	cfg := &ssh.ClientConfig{
		User: cr.User, Auth: auth, Timeout: 20 * time.Second,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			seen, seenKey = ssh.FingerprintSHA256(key), key
			if fp != "" && seen != fp {
				return errors.New("the old server's host key changed")
			}
			return nil
		},
	}
	d := net.Dialer{Timeout: 20 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, "", err
	}
	cc, chans, reqs, err := ssh.NewClientConn(conn, addr, cfg)
	if err != nil {
		conn.Close()
		return nil, "", err
	}
	src := &sshSource{c: ssh.NewClient(cc, chans, reqs), addr: addr, hostKey: seenKey}
	// Never from this very server: a site that fails to move is taken away
	// with its folder, which here would be the live one.
	out, err := src.output(ctx, "cat "+strings.Join(machineFiles, " "))
	if err == nil && sameMachine(string(out)) {
		src.Close()
		return nil, "", errSourceIsHere
	}
	return src, seen, nil
}

var errSourceIsHere = errors.New("this is the server the panel runs on")

// machineFiles tell servers apart: the first alone may be the same on
// cloned ones, the second is new on every boot.
var machineFiles = []string{"/etc/machine-id", "/proc/sys/kernel/random/boot_id"}

func sameMachine(there string) bool {
	var here strings.Builder
	for _, f := range machineFiles {
		b, err := os.ReadFile(f)
		if err != nil {
			return false
		}
		here.Write(b)
	}
	return here.Len() > 0 && there == here.String()
}

func (x *sshSource) Close() { _ = x.c.Close() }

// output runs a command there and returns what it printed.
func (x *sshSource) output(ctx context.Context, cmd string) ([]byte, error) {
	sess, err := x.c.NewSession()
	if err != nil {
		return nil, err
	}
	defer sess.Close()
	var out, errb bytes.Buffer
	sess.Stdout, sess.Stderr = &out, &errb
	done := make(chan error, 1)
	go func() { done <- sess.Run(cmd) }()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case err := <-done:
		if err != nil {
			return out.Bytes(), fmt.Errorf("%v: %s", err, strings.TrimSpace(errb.String()))
		}
	}
	return out.Bytes(), nil
}

// stream runs a command whose output is read as it comes; wait reports how
// it ended (exit status 1 counts as fine where ok1).
func (x *sshSource) stream(ctx context.Context, cmd string, ok1 bool) (io.Reader, func() error, error) {
	sess, err := x.c.NewSession()
	if err != nil {
		return nil, nil, err
	}
	out, err := sess.StdoutPipe()
	if err != nil {
		sess.Close()
		return nil, nil, err
	}
	var errb bytes.Buffer
	sess.Stderr = &errb
	if err := sess.Start(cmd); err != nil {
		sess.Close()
		return nil, nil, err
	}
	stop := context.AfterFunc(ctx, func() { sess.Close() })
	wait := func() error {
		defer stop()
		defer sess.Close()
		err := sess.Wait()
		var ee *ssh.ExitError
		if err != nil && ok1 && errors.As(err, &ee) && ee.ExitStatus() == 1 {
			return nil
		}
		if err != nil {
			msg := strings.TrimSpace(errb.String())
			if len(msg) > 500 {
				msg = msg[len(msg)-500:]
			}
			return fmt.Errorf("%v: %s", err, msg)
		}
		return nil
	}
	return out, wait, nil
}

// sourceShell runs commands on the server that is read: over SSH, or this
// one when its sites are taken over in place.
type sourceShell interface {
	output(ctx context.Context, cmd string) ([]byte, error)
}

// queryOther reads the other panel's database, read-only.
func queryOther(ctx context.Context, x sourceShell, q string) ([]map[string]string, error) {
	out, err := x.output(ctx, "sqlite3 -readonly -csv -header "+shq(otherPanelDB)+" "+shq(q))
	if err != nil {
		return nil, err
	}
	recs, err := csv.NewReader(bytes.NewReader(out)).ReadAll()
	if err != nil {
		return nil, err
	}
	var rows []map[string]string
	for i, r := range recs {
		if i == 0 {
			continue
		}
		m := map[string]string{}
		for j, h := range recs[0] {
			if j < len(r) {
				m[h] = r[j]
			}
		}
		rows = append(rows, m)
	}
	return rows, nil
}

// ---- connecting

func (s *Server) handleImportConnectSSH(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Host     string `json:"host"`
		Port     int    `json:"port"`
		User     string `json:"user"`
		Password string `json:"password"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.Host, in.User = strings.TrimSpace(in.Host), strings.TrimSpace(in.User)
	if in.Port == 0 {
		in.Port = 22
	}
	if in.User == "" {
		in.User = "root"
	}
	if (net.ParseIP(in.Host) == nil && !validHostname(in.Host)) || in.Port < 1 || in.Port > 65535 || !agent.ValidSysUser(in.User) && in.User != "root" {
		apiError(w, 400, "migrate_ssh_bad")
		return
	}
	addr := net.JoinHostPort(in.Host, strconv.Itoa(in.Port))
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	cr := sshCreds{User: in.User, Password: in.Password}
	src, fp, err := s.dialSource(ctx, addr, cr, "")
	if errors.Is(err, errSourceIsHere) {
		apiError(w, 400, "migrate_ssh_self")
		return
	}
	if err != nil {
		apiError(w, 502, "migrate_connect", err.Error())
		return
	}
	defer src.Close()
	if _, err := src.output(ctx, "test -r "+shq(otherPanelDB)+" && command -v sqlite3 >/dev/null"); err != nil {
		apiError(w, 400, "migrate_ssh_unknown")
		return
	}
	man, err := buildSSHManifest(ctx, src)
	if err != nil {
		apiError(w, 502, "migrate_connect", err.Error())
		return
	}
	body, _ := json.Marshal(man)
	token, _ := json.Marshal(cr)
	source := sshSourceScheme + url.PathEscape(in.User) + "@" + addr
	res, err := s.db.Exec(`INSERT INTO migrations (source, token, fingerprint, manifest) VALUES (?,?,?,?)`, source, string(token), fp, string(body))
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	id, _ := res.LastInsertId()
	s.audit(r, userFrom(r), "migrate.connect", source, true, fmt.Sprintf("%d sites, %d databases, %d zones; host key %s", len(man.Sites), len(man.Databases), len(man.Zones), fp))
	writeJSON(w, 201, map[string]any{"id": id, "host_key": fp})
}

var hostnameRe = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,62})(\.[A-Za-z0-9]([A-Za-z0-9-]{0,62}))*$`)

func validHostname(h string) bool { return len(h) <= 253 && hostnameRe.MatchString(h) }

func (m *Migration) viaSSH() bool { return strings.HasPrefix(m.Source, sshSourceScheme) }

func (m *Migration) sshAddr() (string, sshCreds, error) {
	var cr sshCreds
	if err := json.Unmarshal([]byte(m.token), &cr); err != nil {
		return "", cr, errors.New("the move has no sign-in details")
	}
	rest := strings.TrimPrefix(m.Source, sshSourceScheme)
	_, addr, ok := strings.Cut(rest, "@")
	if !ok {
		return "", cr, errors.New("bad source")
	}
	return addr, cr, nil
}

// ---- the inventory

var (
	phpBinRe    = regexp.MustCompile(`/opt/php([0-9])([0-9]{1,2})/bin/php\b`)
	cronEnvRe   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	versionDigs = regexp.MustCompile(`^([0-9])([0-9]{1,2})$`)
)

func buildSSHManifest(ctx context.Context, src sourceShell) (*Manifest, error) {
	m := &Manifest{Version: "ssh", Users: []MigUser{}, Owners: []MigOwner{}, Sites: []MigSite{}, Databases: []MigDB{}, Zones: []MigZone{}, Cron: []MigCron{}}
	// Whether each PHP version there had short open tags on, read once.
	short := map[string]bool{}
	shortTags := func(ver string) bool {
		if v, ok := short[ver]; ok {
			return v
		}
		digs := strings.ReplaceAll(ver, ".", "")
		if !versionDigs.MatchString(digs) {
			return false
		}
		out, _ := src.output(ctx, "cat /opt/php"+digs+"/etc/php.ini 2>/dev/null || cat /etc/php/"+ver+"/fpm/php.ini 2>/dev/null; true")
		short[ver] = shortOpenTag(string(out))
		return short[ver]
	}
	if out, err := src.output(ctx, "hostname -f; hostname -I"); err == nil {
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		m.Hostname = strings.TrimSpace(lines[0])
		if len(lines) > 1 {
			for _, f := range strings.Fields(lines[1]) {
				ip := net.ParseIP(f)
				switch {
				case ip == nil || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast():
				case ip.To4() != nil && m.IP4 == "":
					m.IP4 = f
				case ip.To4() == nil && m.IP6 == "":
					m.IP6 = f
				}
			}
		}
	}

	// Accounts: each is a Linux user owning its sites, and a panel login.
	accounts, err := queryOther(ctx, src, `SELECT id, username, roles, status, restore_email, ssh_access FROM panel_account`)
	if err != nil {
		return nil, fmt.Errorf("reading the panel's data: %v", err)
	}
	owners := map[string]bool{}
	byID := map[string]string{}
	var names []string
	for _, a := range accounts {
		u := a["username"]
		if !agent.ValidSysUser(u) {
			continue
		}
		byID[a["id"]] = u
		owners[u] = true
		names = append(names, u)
		o := MigOwner{Name: u, SSHMode: "none"}
		if !strings.Contains(a["roles"], "ADMIN") && loginRe.MatchString(u) {
			o.PanelUser = u
			st := "active"
			if a["status"] != "active" {
				st = "disabled"
			}
			m.Users = append(m.Users, MigUser{Login: u, Email: a["restore_email"], Status: st})
		}
		m.Owners = append(m.Owners, o)
	}
	sort.Strings(names)
	if len(names) > 0 {
		var cmd strings.Builder
		for _, n := range names {
			fmt.Fprintf(&cmd, "echo %s; getent shadow %s | cut -d: -f2; cat /var/www/%s/data/.ssh/authorized_keys 2>/dev/null | grep -v '^#' | tr '\\n' '\\t'; echo; echo ---; ", shq(n), shq(n), n)
		}
		out, _ := src.output(ctx, cmd.String())
		for _, blk := range strings.Split(string(out), "---\n") {
			l := strings.SplitN(blk, "\n", 3)
			if len(l) < 3 {
				continue
			}
			for i := range m.Owners {
				if m.Owners[i].Name == strings.TrimSpace(l[0]) {
					if h := strings.TrimSpace(l[1]); agent.ValidCryptHash(h) {
						m.Owners[i].Shadow = h
					}
					m.Owners[i].SSHKeys = strings.TrimSpace(strings.ReplaceAll(strings.TrimSpace(l[2]), "\t", "\n"))
				}
			}
		}
	}

	// Sites.
	sites, err := queryOther(ctx, src, `SELECT s.id, s.domain, s.index_dir, COALESCE(s.http_auth, 0) AS http_auth, COALESCE(s.http_login, '') AS http_login, COALESCE(s.crypt_http_password, '') AS http_hash, COALESCE(s.manual_changes, 0) AS manual, s.status, s.https_redirect, s.hsts, s.owner_id, COALESCE(c.name, '') AS cert, COALESCE(c.type, '') AS cert_type,
		(SELECT group_concat(v.name, ' ') FROM virtualhost_aliases v WHERE v.site_id = s.id) AS aliases,
		COALESCE(b.type, '') AS btype, COALESCE(b.handler, '') AS handler, COALESCE(b.handler_version, '') AS version, COALESCE(b.port, 0) AS port, COALESCE(b.app_type, '') AS app,
		COALESCE((SELECT CAST(php_parameters AS TEXT) FROM virtualhost_configuration vc WHERE vc.virtualhost_id = s.id LIMIT 1), '') AS phpini
		FROM site s LEFT JOIN certificate c ON c.id = s.certificate_id LEFT JOIN website_backends b ON b.frontend_id = s.id AND b.main = 1 ORDER BY s.id`)
	if err != nil {
		return nil, err
	}
	for _, x := range sites {
		owner := byID[x["owner_id"]]
		domain := strings.ToLower(x["domain"])
		if owner == "" || !agent.ValidDomain(domain) {
			continue
		}
		base := "/var/www/" + owner + "/data/www/"
		docRoot, ok := strings.CutPrefix(strings.TrimRight(x["index_dir"], "/"), base)
		if !ok || docRoot == "" {
			continue
		}
		site := MigSite{Domain: domain, Owner: owner, DocRoot: docRoot, WWW: "none", Enabled: x["status"] == "active",
			MaxBodyMB: 128, MemoryLimit: "256M", UploadMax: "128M", MaxExecTime: 60, MaxChildren: 10,
			ForceHTTPS: x["https_redirect"] == "1", HSTS: x["hsts"] == "1", Aliases: []string{}}
		switch {
		case x["btype"] == "php" && strings.Contains(x["handler"], "fpm"):
			site.Mode = "php_fpm"
		case x["btype"] == "php":
			site.Mode = "apache" // nginx in front of Apache: .htaccess keeps working
			site.PHPModule = strings.Contains(x["handler"], "itk")
		case x["app"] != "" && x["port"] != "0":
			site.Mode = "proxy"
			site.ProxyPort, _ = strconv.Atoi(x["port"])
		default:
			site.Mode = "static"
		}
		if v := versionDigs.FindStringSubmatch(x["version"]); v != nil {
			site.PHPVersion = v[1] + "." + v[2]
		} else if site.Mode == "php_fpm" || site.Mode == "apache" {
			site.PHPVersion = "8.2"
		}
		site.PHP = phpIniFrom(x["phpini"])
		phpLimitsFrom(x["phpini"], &site)
		site.sendmail = sendmailFrom(x["phpini"])
		// Short open tags (<? ... ?>) as they were there: PHP's own default
		// is on, and the old server's php.ini may leave it so. Off here
		// would show such pages' code as text.
		if site.PHPVersion != "" && (site.PHP == nil || site.PHP.Ini["short_open_tag"] == "") && shortTags(site.PHPVersion) {
			if site.PHP == nil {
				site.PHP = &agent.PHPExtra{}
			}
			if site.PHP.Ini == nil {
				site.PHP.Ini = map[string]string{}
			}
			site.PHP.Ini["short_open_tag"] = "On"
		}
		// Written for PHP 5: it gets the functions PHP 7 took away.
		if strings.HasPrefix(site.PHPVersion, "5.") {
			if site.PHP == nil {
				site.PHP = &agent.PHPExtra{}
			}
			site.PHP.Legacy = true
		}
		// The site's own web server lines: a whole-site redirect becomes the
		// redirect mode, anything else is flagged for a look by hand.
		if inc, err := src.output(ctx, "cat "+shq(otherSiteIncludes+"/"+owner+"/"+domain+".includes")+" 2>/dev/null; true"); err == nil {
			if u, ok := wholeRedirect(string(inc)); ok {
				site.Mode, site.RedirectURL = "redirect", u
			} else if strings.TrimSpace(stripConfComments(string(inc))) != "" {
				site.Custom = true
			}
		}
		if x["manual"] == "1" {
			site.Custom = true
		}
		if x["http_auth"] == "1" {
			// Kept even when unusable: the move then refuses the site rather than open it.
			site.AuthUser, site.AuthHash = x["http_login"], x["http_hash"]
			if site.AuthUser == "" {
				site.AuthUser = "-"
			}
		}
		for _, a := range strings.Fields(x["aliases"]) {
			a = strings.ToLower(a)
			if a == "www."+domain && !strings.HasPrefix(domain, "www.") {
				site.WWW = "alias"
			} else if agent.ValidDomain(a) {
				site.Aliases = append(site.Aliases, a)
			}
		}
		if c := x["cert"]; c != "" && !strings.ContainsAny(c, "/'") {
			if out, err := src.output(ctx, "cat "+shq(otherCertDir+"/"+c+".crt")+" && echo '--sova-key--' && cat "+shq(otherCertDir+"/"+c+".key")); err == nil {
				crt, key, _ := strings.Cut(string(out), "--sova-key--\n")
				if mc := migCertFrom(crt, key, x["cert_type"]); mc != nil {
					site.Cert = mc
				}
			}
		}
		m.Sites = append(m.Sites, site)
	}

	// Databases, with their users' password hashes.
	dbs, err := queryOther(ctx, src, `SELECT d.name, COALESCE(d.engine, '') AS engine, d.owner_id, COALESCE((SELECT domain FROM site WHERE id = d.site_id), '') AS site,
		COALESCE((SELECT group_concat(u.login, ' ') FROM datbases_users x JOIN database_user u ON u.id = x.user_id WHERE x.database_id = d.id), '') AS users FROM db d ORDER BY d.name`)
	if err != nil {
		return nil, err
	}
	hashes := map[string]agent.DBAuth{}
	if out, err := src.output(ctx, `mysql -N -B -e "SELECT user, plugin, authentication_string FROM mysql.user WHERE host = 'localhost'"`); err == nil {
		for _, l := range strings.Split(string(out), "\n") {
			f := strings.Split(l, "\t")
			if len(f) == 3 && f[1] == "mysql_native_password" && strings.HasPrefix(f[2], "*") {
				hashes[f[0]] = agent.DBAuth{Plugin: f[1], Hash: f[2]}
			}
		}
	}
	for _, d := range dbs {
		if d["engine"] != "" && d["engine"] != "mysql" && d["engine"] != "mariadb" {
			continue
		}
		x := MigDB{Engine: "mysql", Name: d["name"], PanelUser: "", Site: strings.ToLower(d["site"])}
		if o := byID[d["owner_id"]]; o != "" {
			for _, u := range m.Users {
				if u.Login == o {
					x.PanelUser = o
				}
			}
		}
		for _, u := range strings.Fields(d["users"]) {
			mu := MigDBUser{Name: u}
			if h, ok := hashes[u]; ok {
				mu.Auth = &h
			}
			x.Users = append(x.Users, mu)
		}
		if len(x.Users) > 0 {
			m.Databases = append(m.Databases, x)
		}
	}

	// DNS zones the old server served.
	zones, err := queryOther(ctx, src, `SELECT d.id, d.name, d.owner_id, COALESCE((SELECT dkim_selector FROM email_domain e WHERE e.name = d.name), '') AS sel FROM domain d ORDER BY d.name`)
	if err != nil {
		return nil, err
	}
	recs, err := queryOther(ctx, src, `SELECT domain_id, name, type, COALESCE(ttl, 0) AS ttl, COALESCE(priority, 0) AS priority, COALESCE(weight, 0) AS weight, COALESCE(port, 0) AS port, content FROM record ORDER BY id`)
	if err != nil {
		return nil, err
	}
	for _, z := range zones {
		name := strings.ToLower(z["name"])
		if !agent.ValidDomain(name) {
			continue
		}
		mz := MigZone{Name: name, Records: []MigRecord{}}
		if o := byID[z["owner_id"]]; o != "" {
			for _, u := range m.Users {
				if u.Login == o {
					mz.PanelUser = o
				}
			}
		}
		for _, r := range recs {
			if r["domain_id"] != z["id"] || r["type"] == "SOA" {
				continue
			}
			rec := MigRecord{Name: relName(r["name"], name), Type: strings.ToUpper(r["type"]), Value: r["content"]}
			rec.TTL, _ = strconv.Atoi(r["ttl"])
			if rec.TTL <= 0 {
				rec.TTL = 3600
			}
			rec.Priority, _ = strconv.Atoi(r["priority"])
			rec.Weight, _ = strconv.Atoi(r["weight"])
			rec.Port, _ = strconv.Atoi(r["port"])
			switch rec.Type {
			case "NS", "MX", "CNAME", "SRV":
				rec.Value = strings.TrimSuffix(strings.ToLower(rec.Value), ".")
			}
			mz.Records = append(mz.Records, rec)
			// The DKIM key moves with the mail; this server signs with its own selector.
			if sel := z["sel"]; sel != "" && rec.Type == "TXT" && rec.Name == sel+"._domainkey" && sel != agent.DKIMSelector {
				dup := rec
				dup.Name = agent.DKIMSelector + "._domainkey"
				mz.Records = append(mz.Records, dup)
			}
		}
		m.Zones = append(m.Zones, mz)
	}

	// Cron jobs of each owner.
	for _, n := range names {
		out, err := src.output(ctx, "crontab -l -u "+shq(n)+" 2>/dev/null")
		if err != nil {
			continue
		}
		for _, l := range strings.Split(string(out), "\n") {
			if c, ok := parseCronLine(n, l); ok {
				m.Cron = append(m.Cron, c)
			}
		}
	}

	// FTP accounts: the password file, owners by uid.
	uids := map[string]string{}
	if out, err := src.output(ctx, "getent passwd"); err == nil {
		for _, l := range strings.Split(string(out), "\n") {
			f := strings.Split(l, ":")
			if len(f) >= 7 && owners[f[0]] {
				uids[f[2]] = f[0]
				// A login shell there: the same here; otherwise no SSH.
				if !strings.HasSuffix(f[6], "nologin") && !strings.HasSuffix(f[6], "/false") {
					for i := range m.Owners {
						if m.Owners[i].Name == f[0] {
							m.Owners[i].SSHMode = "shell"
						}
					}
				}
			}
		}
	}
	if out, err := src.output(ctx, "cat "+shq(otherFTPPass)); err == nil {
		for _, l := range strings.Split(string(out), "\n") {
			f := strings.Split(l, ":")
			if len(f) < 7 {
				continue
			}
			owner := uids[f[2]]
			if owner == "" || !agent.ValidFTPLogin(f[0]) || !agent.ValidCryptHash(f[1]) {
				continue
			}
			home := strings.TrimRight(f[5], "/")
			dir, ok := strings.CutPrefix(home, "/var/www/"+owner+"/data")
			if !ok {
				continue
			}
			dir = strings.TrimPrefix(dir, "/")
			if !agent.ValidFTPDir(dir) {
				continue
			}
			m.FTP = append(m.FTP, MigFTP{Login: f[0], Owner: owner, Dir: dir, Hash: f[1], Enabled: true})
		}
	}

	// Mail.
	// What of it could not be read is said before anything is moved: without
	// this a missing mailbox looked like one that was never there.
	missing := func(what string, err error) {
		if err != nil {
			m.Incomplete = append(m.Incomplete, what+": "+err.Error())
		}
	}
	mdoms, err := queryOther(ctx, src, `SELECT e.id, e.name, e.owner_id, e.dkim, COALESCE(e.dkim_selector, '') AS sel FROM email_domain e ORDER BY e.name`)
	missing("mail domains", err)
	if err == nil && len(mdoms) > 0 {
		boxes, err := queryOther(ctx, src, `SELECT domain_id, login, address, quota, enabled FROM mailboxes`)
		missing("mailboxes", err)
		redirects, err := queryOther(ctx, src, `SELECT m.address, r.redirect_to FROM redirect r JOIN mailboxes m ON m.id = r.box_id`)
		missing("mail forwarding", err)
		aliases, err := queryOther(ctx, src, `SELECT m.address AS box, a.address FROM aliases a JOIN mailboxes m ON m.id = a.box_id`)
		missing("mail aliases", err)
		pass := map[string]string{}
		out, err := src.output(ctx, "cat "+shq(otherMailPass))
		missing("mailbox passwords", err)
		if err == nil {
			for _, l := range strings.Split(string(out), "\n") {
				f := strings.Split(l, ":")
				if len(f) >= 2 {
					pass[strings.ToLower(f[0])] = dovecotHash(f[1])
				}
			}
		}
		mm := &MigMail{Hostname: "", Domains: []MigMailDomain{}}
		for _, d := range mdoms {
			name := strings.ToLower(d["name"])
			owner := byID[d["owner_id"]]
			if !agent.ValidDomain(name) || owner == "" {
				continue
			}
			md := MigMailDomain{Name: name, Boxes: []MigMailBox{}, Aliases: []MigMailAlias{}}
			for _, u := range m.Users {
				if u.Login == owner {
					md.PanelUser = owner
				}
			}
			for _, b := range boxes {
				addr := strings.ToLower(b["address"])
				local, dom, _ := strings.Cut(addr, "@")
				if b["domain_id"] != d["id"] || dom != name || !agent.ValidMailLocal(local) {
					continue
				}
				box := MigMailBox{Local: local, Hash: pass[addr], Enabled: b["enabled"] == "1"}
				box.QuotaMB, _ = strconv.Atoi(b["quota"])
				var fwd []string
				for _, r := range redirects {
					if strings.ToLower(r["address"]) == addr && strings.Contains(r["redirect_to"], "@") {
						fwd = append(fwd, strings.ToLower(strings.TrimSpace(r["redirect_to"])))
					}
				}
				if len(fwd) > 0 {
					box.Forward = strings.Join(fwd, ",")
					box.KeepCopy = true
				}
				md.Boxes = append(md.Boxes, box)
			}
			for _, a := range aliases {
				al, dom, _ := strings.Cut(strings.ToLower(a["address"]), "@")
				target := strings.ToLower(a["box"])
				if dom == name && al != "" && al+"@"+dom != target && agent.ValidMailLocal(al) {
					md.Aliases = append(md.Aliases, MigMailAlias{Local: al, Targets: target})
				}
			}
			if d["dkim"] == "1" {
				out, err := src.output(ctx, "cat "+shq(otherDKIMDir+"/"+name+".private"))
				missing("DKIM key of "+name, err)
				if err == nil && strings.Contains(string(out), "PRIVATE KEY") {
					md.DKIMKey = string(out)
				}
			}
			mm.Domains = append(mm.Domains, md)
		}
		m.Mail = mm
	}
	return m, nil
}

var sendmailRe = regexp.MustCompile(`^/usr/sbin/sendmail( -[ti])* -f ?'[A-Za-z0-9_.+-]+@[A-Za-z0-9.-]+'$`)

// sendmailFrom is the site's sendmail_path, which names the sender of its
// letters. A moved site does without: the address was the old server's.
func sendmailFrom(js string) string {
	var in map[string]string
	if js == "" || json.Unmarshal([]byte(js), &in) != nil || !sendmailRe.MatchString(in["sendmail_path"]) {
		return ""
	}
	return strings.ReplaceAll(in["sendmail_path"], "'", "") // nothing in it needs quoting
}

// phpIniFrom keeps the site's own PHP settings (short_open_tag, the time
// zone, limits): those this panel lets a site set; paths and what it manages
// itself are left out.
func phpIniFrom(js string) *agent.PHPExtra {
	var in map[string]string
	if js == "" || json.Unmarshal([]byte(js), &in) != nil {
		return nil
	}
	ini := map[string]string{}
	for k, v := range in {
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.TrimSpace(v)
		if strings.HasPrefix(k, "opcache.") || agent.ValidPHPIni(k, v) != nil {
			continue
		}
		ini[k] = v
	}
	if len(ini) == 0 {
		return nil
	}
	return &agent.PHPExtra{Ini: ini}
}

var phpSizeRe = regexp.MustCompile(`^([1-9][0-9]{0,4})M$`)

// phpLimitsFrom takes over the limits that are fields of their own here.
// A lower one than the old server's would break pages that worked there.
func phpLimitsFrom(js string, site *MigSite) {
	var in map[string]string
	if js == "" || json.Unmarshal([]byte(js), &in) != nil {
		return
	}
	get := func(k string) string { return strings.ToUpper(strings.TrimSpace(in[k])) }
	if v := get("memory_limit"); phpSizeRe.MatchString(v) {
		site.MemoryLimit = v
	}
	if v := get("upload_max_filesize"); phpSizeRe.MatchString(v) {
		site.UploadMax = v
	}
	for _, k := range []string{"upload_max_filesize", "post_max_size"} {
		if m := phpSizeRe.FindStringSubmatch(get(k)); m != nil {
			if n, _ := strconv.Atoi(m[1]); n > site.MaxBodyMB && n <= 10240 {
				site.MaxBodyMB = n
			}
		}
	}
	if n, err := strconv.Atoi(get("max_execution_time")); err == nil && n >= 1 && n <= 3600 {
		site.MaxExecTime = n
	}
}

// shortOpenTag reads, from a php.ini, whether short open tags are on:
// without the setting PHP's default, on.
func shortOpenTag(ini string) bool {
	on := true
	for _, l := range strings.Split(ini, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(l), "=")
		if !ok || strings.TrimSpace(k) != "short_open_tag" {
			continue
		}
		switch strings.ToLower(strings.Trim(strings.TrimSpace(v), `"'`)) {
		case "off", "0", "false", "no", "":
			on = false
		default:
			on = true
		}
	}
	return on
}

// stripConfComments drops comments and blank lines of a web server file.
func stripConfComments(s string) string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if i := strings.Index(l, "#"); i >= 0 {
			l = l[:i]
		}
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

var wholeRedirectRe = regexp.MustCompile(`^(?:location\s+(?:~\s+|=\s+|\^~\s+)?/\s*\{\s*)?(?:return|rewrite\s+\^\S*\s+)\s*(?:30[1278]\s+)?(\S+?)(?:\s+permanent|\s+redirect)?\s*;\s*\}?$`)

// wholeRedirect recognises lines that send the whole site to one address.
func wholeRedirect(conf string) (string, bool) {
	c := strings.Join(strings.Fields(stripConfComments(conf)), " ")
	m := wholeRedirectRe.FindStringSubmatch(c)
	if m == nil || !agent.ValidRedirectURL(m[1]) {
		return "", false
	}
	return m[1], true
}

// relName makes a record name relative to its zone, "@" for the apex.
func relName(n, zone string) string {
	n = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(n)), ".")
	if n == "" || n == zone || n == "@" {
		return "@"
	}
	if r, ok := strings.CutSuffix(n, "."+zone); ok {
		return r
	}
	return n
}

// dovecotHash keeps a stored password usable here: a crypt hash gets its
// scheme named, CRAM-MD5 stays as it is.
func dovecotHash(h string) string {
	h = strings.TrimSpace(h)
	switch {
	case strings.HasPrefix(h, "{CRYPT}"), strings.HasPrefix(h, "{MD5-CRYPT}"), strings.HasPrefix(h, "{SHA512-CRYPT}"),
		strings.HasPrefix(h, "{SHA256-CRYPT}"), strings.HasPrefix(h, "{BLF-CRYPT}"), strings.HasPrefix(h, "{CRAM-MD5}"):
	case strings.HasPrefix(h, "$6$"):
	case strings.HasPrefix(h, "$1$"):
		h = "{MD5-CRYPT}" + h
	case strings.HasPrefix(h, "$5$"):
		h = "{SHA256-CRYPT}" + h
	default:
		return ""
	}
	if !agent.ValidMailHash(h) {
		return ""
	}
	return h
}

func migCertFrom(crt, key, kind string) *MigCert {
	b, _ := pem.Decode([]byte(crt))
	if b == nil || !strings.Contains(key, "PRIVATE KEY") {
		return nil
	}
	c, err := x509.ParseCertificate(b.Bytes)
	if err != nil || time.Now().After(c.NotAfter) {
		return nil
	}
	names, _ := json.Marshal(c.DNSNames)
	mc := &MigCert{Kind: "custom", Names: string(names), Cert: strings.TrimSpace(crt) + "\n", Key: strings.TrimSpace(key) + "\n"}
	if kind == "letsencrypt" {
		mc.Kind, mc.Challenge, mc.AutoRenew = "letsencrypt", "http", true
	}
	return mc
}

// parseCronLine takes one crontab line; PHP's paths of the old server
// become this server's.
func parseCronLine(owner, l string) (MigCron, bool) {
	l = strings.TrimSpace(l)
	if l == "" || strings.HasPrefix(l, "#") || cronEnvRe.MatchString(l) {
		return MigCron{}, false
	}
	f := strings.Fields(l)
	var sched string
	var rest int
	if strings.HasPrefix(f[0], "@") {
		sched, rest = f[0], 1
	} else if len(f) > 5 {
		sched, rest = strings.Join(f[:5], " "), 5
	} else {
		return MigCron{}, false
	}
	if len(f) <= rest {
		return MigCron{}, false
	}
	// The command keeps its own spacing.
	cmd := l
	for i := 0; i < rest; i++ {
		cmd = strings.TrimLeft(cmd, " \t")
		cmd = cmd[len(f[i]):]
	}
	cmd = agent.CronUnescape(strings.TrimSpace(cmd))
	cmd = phpBinRe.ReplaceAllString(cmd, "/usr/bin/php$1.$2")
	if strings.Contains(cmd, "/usr/local/fastpanel") { // the old panel's own jobs
		return MigCron{}, false
	}
	// Off until the domains point here: both servers would run it meanwhile.
	c := MigCron{Owner: owner, Schedule: sched, Command: cmd, Enabled: false, Comment: "moved, off until DNS points here"}
	if !agent.ValidCronSchedule(c.Schedule) || !agent.ValidCronCommand(c.Command) {
		return MigCron{}, false
	}
	return c, true
}

// ---- the items

// fetchSSH makes on the fly the archive the restore expects and hands it to
// the agent: a site's folder, a database dump, a domain's mail.
func (g *migrator) fetchSSH(ctx context.Context, path string) (string, error) {
	if g.src == nil {
		addr, cr, err := g.m.sshAddr()
		if err != nil {
			return "", err
		}
		src, _, err := g.s.dialSource(ctx, addr, cr, g.m.fp)
		if err != nil {
			return "", err
		}
		g.src = src
	}
	u, err := url.Parse(path)
	if err != nil {
		return "", err
	}
	q := u.Query()
	var cmd, file string
	ok1 := false
	mail := false
	x0 := ""
	switch {
	case strings.HasSuffix(u.Path, "/site"):
		var x *MigSite
		for i := range g.man.Sites {
			if g.man.Sites[i].Domain == q.Get("domain") {
				x = &g.man.Sites[i]
			}
		}
		if x == nil || !agent.ValidSysUser(x.Owner) {
			return "", errors.New("not on the old server")
		}
		folder := siteFolderOf(x.DocRoot, x.Domain)
		cmd = "tar --create --gzip --warning=no-file-changed --warning=no-file-removed --directory " + shq("/var/www/"+x.Owner+"/data/www") + " -- " + shq(folder)
		file, ok1 = "site-"+x.Domain+".tar.gz", true
	case strings.HasSuffix(u.Path, "/db"):
		name := q.Get("name")
		if !agent.ValidDBName(name) {
			return "", errors.New("invalid database name")
		}
		cmd = "set -o pipefail; mysqldump --single-transaction --quick --routines --triggers --events --hex-blob --set-gtid-purged=OFF --default-character-set=utf8mb4 -- " + shq(name) + " | gzip -6"
		file = "mysql-" + name + ".sql.gz"
	case strings.HasSuffix(u.Path, "/mail"):
		var x *MigMailDomain
		for i := range g.man.Mail.Domains {
			if g.man.Mail.Domains[i].Name == q.Get("domain") {
				x = &g.man.Mail.Domains[i]
			}
		}
		if x == nil {
			return "", errors.New("not on the old server")
		}
		owner := ""
		for _, s := range g.man.Sites {
			if s.Domain == x.Name {
				owner = s.Owner
			}
		}
		if owner == "" {
			owner = x.PanelUser
		}
		// Where the mail is: the owner's email folder.
		out, _ := g.src.output(ctx, "ls -d /var/www/*/data/email/"+shq(x.Name)+" 2>/dev/null | head -1")
		dir := strings.TrimSpace(string(out))
		if dir == "" {
			cmd = "tar --create --gzip --files-from /dev/null"
		} else {
			cmd = "tar --create --gzip --warning=no-file-changed --warning=no-file-removed --directory " + shq(strings.TrimSuffix(dir, "/"+x.Name)) + " -- " + shq(x.Name)
		}
		file, ok1, mail, x0 = "mail-"+x.Name+".tar.gz", true, true, x.Name
	default:
		return "", errors.New("unknown item")
	}
	out, wait, err := g.src.stream(ctx, cmd, ok1)
	if err != nil {
		return "", err
	}
	var body io.Reader = out
	if mail {
		body = maildirRewrite(out, x0)
	}
	var n countingReader
	n.r = body
	uerr := g.s.agent.Upload(ctx, "backup.receive", agent.BackupReceiveParams{Run: g.run, File: file, Size: -1}, &n)
	_, _ = io.Copy(io.Discard, out)
	werr := wait()
	if uerr != nil {
		return "", uerr
	}
	if werr != nil {
		return "", werr
	}
	g.logf("  received %s (%s)", file, bytesText(n.n))
	return file, nil
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	k, err := c.r.Read(p)
	c.n += int64(k)
	return k, err
}

// maildirRewrite turns <domain>/<box>/.maildir/... into this server's
// <domain>/<box>/Maildir/..., dropping Dovecot's indexes and anything that
// is not a plain file or folder.
func maildirRewrite(in io.Reader, domain string) io.Reader {
	pr, pw := io.Pipe()
	go func() {
		err := func() error {
			gz, err := gzip.NewReader(in)
			if err != nil {
				return err
			}
			tr := tar.NewReader(gz)
			gw := gzip.NewWriter(pw)
			tw := tar.NewWriter(gw)
			// The domain's folder first: an archive without mail still has it.
			if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: domain + "/", Mode: 0o700, ModTime: time.Now()}); err != nil {
				return err
			}
			for {
				h, err := tr.Next()
				if err == io.EOF {
					break
				}
				if err != nil {
					return err
				}
				if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeDir {
					continue
				}
				parts := strings.Split(strings.Trim(strings.TrimPrefix(h.Name, "./"), "/"), "/")
				if parts[0] != domain || len(parts) == 1 {
					continue
				}
				if len(parts) >= 3 {
					if parts[2] != ".maildir" {
						continue
					}
					parts[2] = "Maildir"
				}
				base := parts[len(parts)-1]
				if strings.HasPrefix(base, "dovecot") || strings.HasPrefix(base, ".dovecot") {
					continue
				}
				for _, p := range parts {
					if p == ".." || p == "" {
						return errors.New("unexpected path in the mail archive")
					}
				}
				h.Name = strings.Join(parts, "/")
				if h.Typeflag == tar.TypeDir {
					h.Name += "/"
				}
				h.Uname, h.Gname, h.Uid, h.Gid = "", "", 0, 0
				if err := tw.WriteHeader(h); err != nil {
					return err
				}
				if h.Typeflag == tar.TypeReg {
					if _, err := io.Copy(tw, tr); err != nil {
						return err
					}
				}
			}
			if err := tw.Close(); err != nil {
				return err
			}
			return gw.Close()
		}()
		pw.CloseWithError(err)
	}()
	return pr
}

// ---- panel accounts

// MigAccount is what the administrator chose for one moved panel account
// and what came of it.
type MigAccount struct {
	// UserID and UserGen: the panel account the move made or used, so the
	// access sent later never goes to another account that took the login
	// (and the id) since.
	UserID  int64  `json:"user_id,omitempty"`
	UserGen string `json:"user_gen,omitempty"`
	Email   string `json:"email"`
	Send    bool   `json:"send"`
	Result  string `json:"result,omitempty"` // mailed | password:<new password> | kept
}

type previewAccount struct {
	Login  string   `json:"login"`
	Email  string   `json:"email"`
	Send   bool     `json:"send"`
	Sites  []string `json:"sites"`
	Exists bool     `json:"exists"`
	Kept   bool     `json:"kept"` // the old password moves with the account
	Result string   `json:"result,omitempty"`
}

func (s *Server) previewAccounts(man *Manifest, m *Migration) []previewAccount {
	out := []previewAccount{}
	for _, u := range man.Users {
		p := previewAccount{Login: u.Login, Email: u.Email, Sites: []string{}, Kept: u.PasswordHash != ""}
		if a := m.Accounts[u.Login]; a != nil {
			p.Email, p.Send, p.Result = a.Email, a.Send, a.Result
		}
		var n int
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM users WHERE login = ?`, u.Login).Scan(&n)
		p.Exists = n > 0 && p.Result == ""
		for _, o := range man.Owners {
			if o.PanelUser != u.Login {
				continue
			}
			for _, x := range man.Sites {
				if x.Owner == o.Name {
					p.Sites = append(p.Sites, x.Domain)
				}
			}
		}
		out = append(out, p)
	}
	return out
}

// handOver sends each new panel account its access, or keeps the password
// for the administrator to pass on.
func (g *migrator) handOver() {
	s := g.s
	if len(g.users) == 0 {
		return
	}
	for login, id := range g.users {
		if acc := g.m.Accounts[login]; acc != nil {
			acc.UserID, acc.UserGen = id, s.userGen(id)
		}
	}
	for login, pw := range g.passwords {
		acc := g.m.Accounts[login]
		if acc == nil {
			acc = &MigAccount{}
			g.m.Accounts[login] = acc
		}
		acc.UserID, acc.UserGen = g.users[login], s.userGen(g.users[login])
		acc.Result = "password:" + pw
		if acc.Send && acc.Email != "" {
			if err := s.mailAccess("", login, acc.Email, pw); err != nil {
				g.logf("access for %s: the mail to %s failed: %v", login, acc.Email, err)
			} else {
				acc.Result = "mailed"
				g.logf("access for %s sent to %s", login, acc.Email)
			}
		}
	}
	if b, err := json.Marshal(g.m.Accounts); err == nil {
		_, _ = s.db.Exec(`UPDATE migrations SET accounts = ? WHERE id = ?`, string(b), g.m.ID)
	}
}

func (s *Server) userGen(id int64) (gen string) {
	_ = s.db.QueryRow(`SELECT gen FROM users WHERE id = ?`, id).Scan(&gen)
	return gen
}

// migAccount gives the account a move made or used. One recorded before
// accounts had a gen is the account of that login (and that id, where it
// was kept) only if it is no newer than the move.
func (s *Server) migAccount(m *Migration, login string, acc *MigAccount) (id int64, gen string) {
	if acc.UserGen != "" {
		return acc.UserID, acc.UserGen
	}
	_ = s.db.QueryRow(`SELECT u.id, u.gen FROM users u, migrations m WHERE u.login = ?1 AND m.id = ?2 AND (?3 = 0 OR u.id = ?3)
		AND u.created_at <= COALESCE(m.finished_at, unixepoch())`, login, m.ID, acc.UserID).Scan(&id, &gen)
	return id, gen
}

// panelAddress is where clients sign in, for mails.
func (s *Server) panelAddress() string {
	if u := s.panelURL(); u != "" {
		return u
	}
	ip4, _ := detectIPs()
	if d := s.dnsSettings(); d.IP4 != "" {
		ip4 = d.IP4
	}
	if ip4 == "" {
		return ""
	}
	return "https://" + ip4 + ":8888"
}

var errNoSender = errors.New("no sender address: set one to send mail")

// mailAccess sends a moved client the panel address, login and password.
func (s *Server) mailAccess(from, login, email, pw string) error {
	return s.mailAccessLetter(from, login, email, pw, true)
}

// mailAccessLetter sends a user the panel's address, their login and a new
// password; moved says the hosting came over from another server.
func (s *Server) mailAccessLetter(from, login, email, pw string, moved bool) error {
	if !s.canMail() {
		return errors.New("mail is not set up on this server")
	}
	if from == "" {
		from = s.mailFrom()
	}
	if from == "" {
		// root@host is refused by receivers that check SPF: no mail at all.
		return errNoSender
	}
	name := s.branding().public().Name
	var first, last string
	_ = s.db.QueryRow(`SELECT first_name, last_name FROM users WHERE login = ?`, login).Scan(&first, &last)
	who := fullName(first, last)
	var sites []string
	rows, err := s.db.Query(`SELECT s.domain FROM sites s JOIN sysusers su ON su.id = s.sysuser_id
		JOIN users u ON u.id = su.panel_user_id WHERE u.login = ? ORDER BY s.domain`, login)
	if err == nil {
		for rows.Next() {
			var d string
			if rows.Scan(&d) == nil {
				sites = append(sites, d)
			}
		}
		rows.Close()
	}
	addr := s.panelAddress()
	l := letter{Lang: "uk", Subject: "[" + name + "] Доступ до панелі керування", Title: "Ваш доступ до панелі керування", Hello: greeting("uk", who),
		Body: "Ваш хостинг перенесено на новий сервер з панеллю керування " + name + ".",
		Rows: []letterRow{{Key: "Панель", Value: addr}, {Key: "Логін", Value: login, Code: true}, {Key: "Пароль", Value: pw, Code: true}},
		Note: "Паролі FTP, SFTP, баз даних і пошти лишилися ті самі. Пароль до панелі радимо змінити після першого входу (Профіль).",
		Foot: tr("uk", "mail.footer_billing", name)}
	if !moved {
		l.Body = "Ваші дані для входу в панель керування хостингом " + name + "."
		l.Note = "Це новий пароль до панелі: попередній більше не діє. Паролі FTP, SFTP, баз даних і пошти не змінилися. Пароль радимо змінити після входу (Профіль)."
	}
	if len(sites) > 0 {
		l.Rows = append(l.Rows, letterRow{Key: "Ваші сайти", Value: strings.Join(sites, ", ")})
	}
	if addr != "" {
		l.Button, l.URL = tr("uk", "mail.open"), addr
	}
	return s.sendLetter(from, mailTo(who, email), l)
}

// handleImportSendAccess mails moved clients their access, when the
// administrator is ready (usually once the domains point here). Each gets a
// new password at that moment: one shown earlier may have been passed on or
// changed since. The e-mail also becomes the account's contact.
func (s *Server) handleImportSendAccess(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	m, err := s.migration(id)
	if err != nil {
		apiError(w, 404, "not_found")
		return
	}
	var in struct {
		From     string `json:"from"` // the sender; "" for the panel's own
		Accounts []struct {
			Login string `json:"login"`
			Email string `json:"email"`
		} `json:"accounts"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	from := strings.TrimSpace(in.From)
	if from != "" {
		if a, err := mail.ParseAddress(from); err != nil || strings.ContainsAny(from, "\r\n") {
			apiError(w, 400, "invalid_email", "from")
			return
		} else {
			from = a.String()
		}
	} else if from = s.mailFrom(); from == "" {
		apiError(w, 400, "mail_no_sender")
		return
	}
	for _, a := range in.Accounts {
		if e, err := mail.ParseAddress(strings.TrimSpace(a.Email)); err != nil || e.Address != strings.TrimSpace(a.Email) {
			apiError(w, 400, "invalid_email", a.Login)
			return
		}
		if acc := m.Accounts[a.Login]; acc == nil || acc.Result == "" {
			apiError(w, 400, "bad_request", a.Login)
			return
		}
	}
	u := userFrom(r)
	type result struct {
		Login string `json:"login"`
		Error string `json:"error,omitempty"`
	}
	out := []result{}
	for _, a := range in.Accounts {
		email := strings.TrimSpace(a.Email)
		acc := m.Accounts[a.Login]
		uid, gen := s.migAccount(m, a.Login, acc)
		pw := genPassword()
		stored := false
		hash, err := auth.HashPassword(pw)
		if err == nil && gen == "" {
			err = errors.New("the account is no longer here")
		}
		if err == nil {
			err = s.inTx(func(tx *sql.Tx) error {
				res, err := tx.Exec(`UPDATE users SET password_hash = ?, password_changed_at = unixepoch(), email = ? WHERE id = ? AND gen = ? AND login = ?`, hash, email, uid, gen, a.Login)
				if err != nil {
					return err
				}
				if n, _ := res.RowsAffected(); n != 1 {
					return errors.New("the account is no longer here")
				}
				_, err = tx.Exec(`DELETE FROM sessions WHERE user_id = ?`, uid)
				return err
			})
			stored = err == nil
		}
		if stored {
			acc.UserID, acc.UserGen = uid, gen
			err = s.mailAccess(from, a.Login, email, pw)
		}
		acc.Email = email
		if err != nil {
			// A password that was stored and not delivered is shown, to pass
			// on by hand; one that was not stored is never shown.
			if stored {
				acc.Result = "password:" + pw
			}
			out = append(out, result{a.Login, err.Error()})
			s.audit(r, u, "migrate.send_access", a.Login, false, err.Error())
			continue
		}
		acc.Result = "mailed"
		out = append(out, result{Login: a.Login})
		s.audit(r, u, "migrate.send_access", a.Login, true, email)
	}
	if b, err := json.Marshal(m.Accounts); err == nil {
		_, _ = s.db.Exec(`UPDATE migrations SET accounts = ? WHERE id = ?`, string(b), m.ID)
	}
	writeJSON(w, 200, map[string]any{"results": out})
}
