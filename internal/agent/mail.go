package agent

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Mail: Postfix (SMTP), Dovecot (IMAP, POP3, LMTP delivery, SASL), Rspamd
// (spam filter and DKIM signing, as a milter) and Roundcube (webmail).
// Mailboxes are virtual: one system user, vmail, owns every Maildir under
// /var/mail/sova/<domain>/<local>. The panel's database is the source of
// truth; mail.apply writes all maps from one spec.
const (
	MailRoot       = "/var/mail/sova"
	mailUser       = "vmail"
	postfixSova    = "/etc/postfix/sova"
	dovecotUsers   = "/etc/dovecot/sova-users"
	dovecotConf    = "/etc/dovecot/dovecot.conf"
	dovecotSieve   = "/etc/dovecot/sova-sieve"
	rspamdDKIMDir  = "/var/lib/rspamd/dkim"
	mailSelfSigned = "/etc/sova/mail"
	DKIMSelector   = "sova"
	RCListen       = "127.0.0.1:8891"
	rcUser         = "sova-rc"
	rcSocket       = "/run/php/sova-rc.sock"
	rcNginx        = "/etc/nginx/conf.d/sova-roundcube.conf"
)

var mailLocalRe = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9._+-]{0,62}[a-z0-9])?$`)

// ValidMailLocal accepts the part of an address before @ (lowercase).
func ValidMailLocal(l string) bool {
	return mailLocalRe.MatchString(l) && !strings.Contains(l, "..")
}

// ValidMailAddress accepts local@domain with a valid domain.
func ValidMailAddress(a string) bool {
	l, d, ok := strings.Cut(a, "@")
	return ok && ValidMailLocal(l) && ValidMailDomain(d)
}

// ValidMailDomain excludes the internal Postfix forwarding domain.
func ValidMailDomain(d string) bool {
	return ValidDomain(d) && !strings.EqualFold(d, mailForwardDomain)
}

// A mailbox password is a SHA512-CRYPT hash as made here, or, moved from
// another server, a hash with Dovecot's scheme in front: the user keeps the
// password, and the next change stores SHA512-CRYPT again.
var mailHashRe = regexp.MustCompile(`^(\$6\$[./0-9A-Za-z$]{8,200}|\{(SHA512-CRYPT|SHA256-CRYPT|MD5-CRYPT|BLF-CRYPT|CRYPT)\}\$(1|5|6|2[aby])\$[./0-9A-Za-z$]{8,200}|\{CRAM-MD5\}[0-9a-f]{64})$`)

func ValidMailHash(h string) bool { return mailHashRe.MatchString(h) }

func mailHashField(h string) string {
	if strings.HasPrefix(h, "{") {
		return h
	}
	return "{SHA512-CRYPT}" + h
}

type MailBoxSpec struct {
	Local        string   `json:"local"`
	Hash         string   `json:"hash"` // SHA512-CRYPT
	QuotaMB      int      `json:"quota_mb"`
	Forward      []string `json:"forward"`
	KeepCopy     bool     `json:"keep_copy"`
	RelayForward bool     `json:"relay_forward"`
	// Autoreply is sent once a day per sender while set.
	AutoSubject string `json:"auto_subject"`
	AutoBody    string `json:"auto_body"`
}

type MailAliasSpec struct {
	Local   string   `json:"local"`
	Targets []string `json:"targets"`
}

type MailDomainSpec struct {
	Name     string          `json:"name"`
	CatchAll string          `json:"catch_all"` // address or ""
	Boxes    []MailBoxSpec   `json:"boxes"`
	Aliases  []MailAliasSpec `json:"aliases"`
}

// MailSpec is the complete desired state of mail on this server.
type MailSpec struct {
	Hostname  string           `json:"hostname"`
	CertFile  string           `json:"cert_file"` // "" → self-signed
	KeyFile   string           `json:"key_file"`
	MaxSizeMB int              `json:"max_size_mb"`
	Domains   []MailDomainSpec `json:"domains"`
	// Relay sends all outgoing mail through another SMTP server, for hosts
	// whose provider blocks port 25.
	Relay *MailRelay `json:"relay,omitempty"`
	// Learn: moving a letter to Junk or back teaches the filter (SOVA Antispam).
	Learn bool `json:"learn,omitempty"`
}

type MailRelay struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	User     string `json:"user"`
	Password string `json:"password"`
}

var relayUserRe = regexp.MustCompile(`^[A-Za-z0-9._@+=-]{1,128}$`)

func (r *MailRelay) Validate() error {
	if !(ValidDomain(r.Host) || net.ParseIP(r.Host).To4() != nil) || r.Port < 1 || r.Port > 65535 {
		return errors.New("invalid relay host or port")
	}
	if (r.User == "") != (r.Password == "") {
		return errors.New("relay user and password go together")
	}
	if r.User != "" && (!relayUserRe.MatchString(r.User) || len(r.Password) > 256 || strings.ContainsAny(r.Password, "\r\n")) {
		return errors.New("invalid relay user or password")
	}
	return nil
}

type MailApplyResult struct {
	DKIM  map[string]string `json:"dkim"` // domain → TXT value for sova._domainkey
	Steps []string          `json:"steps"`
}

type MailStatus struct {
	Installed bool              `json:"installed"`
	Webmail   bool              `json:"webmail"`
	Units     map[string]string `json:"units"`
	Dovecot   string            `json:"dovecot"`
	Queue     int               `json:"queue"`
	Hostname  string            `json:"hostname"` // the system's FQDN, a default
}

func (s *MailSpec) Validate() error {
	if !ValidDomain(s.Hostname) {
		return fmt.Errorf("invalid mail host name %q", s.Hostname)
	}
	if (s.CertFile == "") != (s.KeyFile == "") {
		return errors.New("certificate and key go together")
	}
	if s.CertFile != "" && (!strings.HasPrefix(s.CertFile, SSLRoot+"/") || !strings.HasPrefix(s.KeyFile, SSLRoot+"/") ||
		strings.Contains(s.CertFile, "..") || strings.Contains(s.KeyFile, "..")) {
		return errors.New("certificate outside the panel's SSL folder")
	}
	if s.Relay != nil {
		if err := s.Relay.Validate(); err != nil {
			return err
		}
	}
	if s.MaxSizeMB < 1 || s.MaxSizeMB > 200 {
		return errors.New("message size limit must be 1…200 MB")
	}
	seen := map[string]bool{}
	for _, d := range s.Domains {
		if !ValidMailDomain(d.Name) || seen[d.Name] {
			return fmt.Errorf("invalid or repeated mail domain %q", d.Name)
		}
		seen[d.Name] = true
		if d.CatchAll != "" && !ValidMailAddress(d.CatchAll) {
			return fmt.Errorf("%s: invalid catch-all address", d.Name)
		}
		locals := map[string]bool{}
		for _, b := range d.Boxes {
			if !ValidMailLocal(b.Local) || locals[b.Local] {
				return fmt.Errorf("%s: invalid or repeated mailbox %q", d.Name, b.Local)
			}
			locals[b.Local] = true
			if !ValidMailHash(b.Hash) {
				return fmt.Errorf("%s@%s: bad password hash", b.Local, d.Name)
			}
			if b.QuotaMB < 0 || b.QuotaMB > 1<<20 {
				return fmt.Errorf("%s@%s: bad quota", b.Local, d.Name)
			}
			for _, f := range b.Forward {
				if !ValidMailAddress(f) {
					return fmt.Errorf("%s@%s: invalid forward address %q", b.Local, d.Name, f)
				}
			}
			if len(b.AutoSubject) > 200 || len(b.AutoBody) > 8000 || strings.ContainsAny(b.AutoSubject, "\r\n") {
				return fmt.Errorf("%s@%s: autoreply too long", b.Local, d.Name)
			}
		}
		for _, a := range d.Aliases {
			if !ValidMailLocal(a.Local) || locals[a.Local] {
				return fmt.Errorf("%s: invalid alias %q or it is a mailbox", d.Name, a.Local)
			}
			locals[a.Local] = true
			if len(a.Targets) == 0 {
				return fmt.Errorf("%s@%s: alias without targets", a.Local, d.Name)
			}
			for _, t := range a.Targets {
				if !ValidMailAddress(t) {
					return fmt.Errorf("%s@%s: invalid target %q", a.Local, d.Name, t)
				}
			}
		}
	}
	return nil
}

func mailInstalled() bool {
	return installed("postfix") && installed("dovecot-core") && installed("rspamd") && fileExists(postfixSova+"/domains")
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// dovecotMajor returns "2.3" or "2.4" (their configuration syntax differs).
func dovecotMajor(ctx context.Context) string {
	out, err := run(ctx, 10*time.Second, "dovecot", "--version")
	if err != nil {
		return ""
	}
	v := strings.Fields(string(out))
	if len(v) == 0 {
		return ""
	}
	p := strings.SplitN(v[0], ".", 3)
	if len(p) < 2 {
		return ""
	}
	return p[0] + "." + p[1]
}

func systemFQDN(ctx context.Context) string {
	out, _ := run(ctx, 5*time.Second, "hostname", "-f")
	h := strings.ToLower(strings.TrimSpace(string(out)))
	if ValidDomain(h) {
		return h
	}
	return ""
}

func handleMailStatus(ctx context.Context, _ json.RawMessage) (any, error) {
	st := MailStatus{Installed: mailInstalled(), Units: map[string]string{}, Hostname: systemFQDN(ctx)}
	if !st.Installed {
		return st, nil
	}
	st.Webmail = installed("roundcube-core") && fileExists(rcNginx)
	for _, u := range []string{"postfix", "dovecot", "rspamd"} {
		out, _ := run(ctx, 10*time.Second, "systemctl", "is-active", u)
		st.Units[u] = strings.TrimSpace(string(out))
	}
	st.Dovecot = dovecotMajor(ctx)
	if q, err := mailQueue(ctx); err == nil {
		st.Queue = len(q)
	}
	return st, nil
}

// ---- install ----

type MailInstallParams struct {
	Hostname string `json:"hostname"`
	Webmail  bool   `json:"webmail"`
}

func handleMailInstall(ctx context.Context, raw json.RawMessage) (any, error) {
	var p MailInstallParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if !ValidDomain(p.Hostname) {
		return nil, fmt.Errorf("invalid mail host name %q", p.Hostname)
	}
	var steps []string
	// Postfix asks questions on install; answer them up front.
	sel := "postfix postfix/main_mailer_type select Internet Site\npostfix postfix/mailname string " + p.Hostname + "\n"
	if _, err := runInput(ctx, time.Minute, sel, "debconf-set-selections"); err != nil {
		return nil, fmt.Errorf("debconf: %w", err)
	}
	if _, err := writeIfChanged("/etc/mailname", []byte(p.Hostname+"\n"), 0o644); err != nil {
		return nil, err
	}
	// Unbound on a port of its own, set before the package starts it (port
	// 53 may belong to BIND or systemd-resolved).
	if _, err := writeIfChanged("/etc/unbound/unbound.conf.d/sova.conf", []byte(unboundConf), 0o644); err != nil {
		return nil, err
	}
	pkgs := []string{"postfix", "dovecot-core", "dovecot-imapd", "dovecot-pop3d", "dovecot-lmtpd", "dovecot-sieve", "rspamd", "redis-server", "unbound"}
	if err := installQuietly(ctx, pkgs); err != nil {
		return nil, err
	}
	steps = append(steps, "installed Postfix, Dovecot and Rspamd")
	if _, err := user.Lookup(mailUser); err != nil {
		if out, err := run(ctx, time.Minute, "useradd", "--system", "--user-group", "--home-dir", MailRoot, "--shell", "/usr/sbin/nologin", mailUser); err != nil {
			return nil, fmt.Errorf("useradd vmail: %v: %s", err, out)
		}
	}
	uid, gid, err := lookupIDs(mailUser)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(MailRoot, 0o750); err != nil {
		return nil, err
	}
	_ = os.Chown(MailRoot, uid, gid)
	_ = os.Chmod(MailRoot, 0o750)

	if err := writeRspamdBase(); err != nil {
		return nil, err
	}
	if p.Webmail {
		if err := installRoundcube(ctx); err != nil {
			return nil, fmt.Errorf("webmail: %w", err)
		}
		steps = append(steps, "installed Roundcube webmail")
	}
	// A first, empty apply writes every configuration file.
	res, err := mailApply(ctx, &MailSpec{Hostname: p.Hostname, MaxSizeMB: 25})
	if err != nil {
		return nil, err
	}
	for _, u := range []string{"redis-server", "unbound", "postfix", "dovecot", "rspamd"} {
		if out, err := run(ctx, time.Minute, "systemctl", "enable", "--now", u); err != nil {
			return nil, fmt.Errorf("start %s: %v: %s", u, err, strings.TrimSpace(string(out)))
		}
	}
	refreshF2B(ctx)
	return MailApplyResult{DKIM: res.DKIM, Steps: append(steps, res.Steps...)}, nil
}

func runInput(ctx context.Context, timeout time.Duration, input, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := execCommand(ctx, name, args...)
	cmd.Stdin = strings.NewReader(input)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.Bytes(), err
}

func lookupIDs(name string) (int, int, error) {
	u, err := user.Lookup(name)
	if err != nil {
		return 0, 0, err
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	return uid, gid, nil
}

func writeRspamdBase() error {
	if _, err := rspamdWorkers(); err != nil {
		return err
	}
	files := map[string]string{
		// Sign mail from authenticated users and from this server (sites'
		// PHP mail) for every domain that has a key.
		"/etc/rspamd/local.d/dkim_signing.conf": `# Managed by SOVA
enabled = true;
path = "` + rspamdDKIMDir + `/$domain.$selector.key";
selector = "` + DKIMSelector + `";
allow_username_mismatch = true;
# Sites' PHP mail: the envelope is www-data@host, the From header the site.
allow_hdrfrom_mismatch_local = true;
sign_local = true;
sign_authenticated = true;
use_esld = false;
try_fallback = true;
`,
		"/etc/rspamd/local.d/arc.conf": `# Managed by SOVA
enabled = false;
`,
		// Add a header (X-Spam: Yes) above 6, reject above 15.
		"/etc/rspamd/local.d/actions.conf": `# Managed by SOVA
reject = 15;
add_header = 6;
greylist = null;
`,
		"/etc/rspamd/local.d/milter_headers.conf": `# Managed by SOVA
use = ["x-spam-status", "authentication-results"];
extended_spam_headers = false;
`,
		// Redis keeps Bayes statistics (it learns from mail scored clearly).
		"/etc/rspamd/local.d/redis.conf": `# Managed by SOVA
servers = "127.0.0.1:6379";
`,
		"/etc/rspamd/local.d/classifier-bayes.conf": `# Managed by SOVA
autolearn = true;
`,
		"/etc/rspamd/local.d/greylist.conf": `# Managed by SOVA
enabled = false;
`,
		// Blocklists (Spamhaus and others) refuse queries from public and
		// provider resolvers: ask our own Unbound, which resolves directly.
		"/etc/rspamd/local.d/options.inc": `# Managed by SOVA
dns {
  nameserver = ["127.0.0.1:` + unboundPort + `"];
}
`,
	}
	for p, body := range files {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if _, err := writeIfChanged(p, []byte(body), 0o644); err != nil {
			return err
		}
	}
	return nil
}

const unboundPort = "5335"

const unboundConf = `# Managed by SOVA: a private resolver for the spam filter's blocklist lookups.
server:
    interface: 127.0.0.1
    port: ` + unboundPort + `
    access-control: 127.0.0.0/8 allow
    do-not-query-localhost: no
`

// ---- apply ----

func handleMailApply(ctx context.Context, raw json.RawMessage) (any, error) {
	var spec MailSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return nil, err
	}
	if !mailInstalled() && !installed("postfix") {
		return nil, errors.New("the mail server is not installed")
	}
	return mailApply(ctx, &spec)
}

func mailApply(ctx context.Context, spec *MailSpec) (*MailApplyResult, error) {
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	res := &MailApplyResult{DKIM: map[string]string{}}
	if err := mailDirs(); err != nil {
		return nil, err
	}
	if err := writeRspamdBase(); err != nil {
		return nil, err
	}
	if _, err := writeIfChanged("/etc/mailname", []byte(spec.Hostname+"\n"), 0o644); err != nil {
		return nil, err
	}
	uid, gid, err := lookupIDs(mailUser)
	if err != nil {
		return nil, fmt.Errorf("vmail user: %w", err)
	}
	cert, key := spec.CertFile, spec.KeyFile
	if cert == "" {
		cert, key = mailSelfSigned+"/mail.crt", mailSelfSigned+"/mail.key"
		if err := ensureMailSelfSigned(spec.Hostname, cert, key); err != nil {
			return nil, err
		}
	}

	// Postfix lookup tables.
	sort.Slice(spec.Domains, func(i, j int) bool { return spec.Domains[i].Name < spec.Domains[j].Name })
	var domains, boxes, aliases, senders, users bytes.Buffer
	forwards := mailForwardConfig{Enabled: true, Routes: map[string]mailForwardRoute{}}
	for _, d := range spec.Domains {
		fmt.Fprintf(&domains, "%s OK\n", d.Name)
		owners := map[string][]string{} // address → logins allowed to send as it
		for _, b := range d.Boxes {
			addr := b.Local + "@" + d.Name
			fmt.Fprintf(&boxes, "%s %s/%s/Maildir/\n", addr, d.Name, b.Local)
			owners[addr] = append(owners[addr], addr)
			targets := b.Forward
			if b.RelayForward && len(targets) > 0 {
				key := mailForwardKey(addr)
				forwards.Routes[key] = mailForwardRoute{From: addr, To: targets}
				targets = []string{key + "@" + mailForwardDomain}
			}
			switch {
			case len(targets) > 0 && b.KeepCopy:
				fmt.Fprintf(&aliases, "%s %s,%s\n", addr, addr, strings.Join(targets, ","))
			case len(targets) > 0:
				fmt.Fprintf(&aliases, "%s %s\n", addr, strings.Join(targets, ","))
			case d.CatchAll != "":
				// Without this, the catch-all would take mail for real mailboxes too.
				fmt.Fprintf(&aliases, "%s %s\n", addr, addr)
			}
			extra := ""
			if b.QuotaMB > 0 {
				extra = quotaField(ctx, b.QuotaMB)
			}
			fmt.Fprintf(&users, "%s:%s::::::%s\n", addr, mailHashField(b.Hash), extra)
		}
		for _, a := range d.Aliases {
			addr := a.Local + "@" + d.Name
			fmt.Fprintf(&aliases, "%s %s\n", addr, strings.Join(a.Targets, ","))
			for _, t := range a.Targets {
				if strings.HasSuffix(t, "@"+d.Name) {
					owners[addr] = append(owners[addr], t)
				}
			}
		}
		if d.CatchAll != "" {
			fmt.Fprintf(&aliases, "@%s %s\n", d.Name, d.CatchAll)
		}
		keys := make([]string, 0, len(owners))
		for k := range owners {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(&senders, "%s %s\n", k, strings.Join(owners[k], ","))
		}
	}
	if err := configureMailForwarding(ctx, forwards, gid); err != nil {
		return nil, err
	}
	tables := map[string][]byte{"domains": domains.Bytes(), "mailboxes": boxes.Bytes(), "aliases": aliases.Bytes(), "senders": senders.Bytes()}
	for name, body := range tables {
		p := postfixSova + "/" + name
		if _, err := writeIfChanged(p, append([]byte("# Managed by SOVA\n"), body...), 0o644); err != nil {
			return nil, err
		}
		if out, err := run(ctx, time.Minute, "postmap", p); err != nil {
			return nil, fmt.Errorf("postmap %s: %v: %s", name, err, strings.TrimSpace(string(out)))
		}
	}

	if err := writeRelayPasswd(ctx, spec.Relay); err != nil {
		return nil, err
	}
	if err := configurePostfix(ctx, spec, cert, key); err != nil {
		return nil, err
	}

	// Dovecot: users, configuration, global sieve.
	dgid := gid
	if g, err := user.LookupGroup("dovecot"); err == nil {
		dgid, _ = strconv.Atoi(g.Gid)
	}
	if err := writeOwned(dovecotUsers, users.Bytes(), 0o640, 0, dgid); err != nil {
		return nil, err
	}
	major := dovecotMajor(ctx)
	conf := dovecotConfig(major, spec, cert, key, uid)
	// What differs in learning only is taken on the go: a restart would leave
	// Postfix without a place to check passwords, and it stops taking letters
	// from people for a while when somebody sends one at that moment.
	was, _ := os.ReadFile(dovecotConf)
	reloadDovecot := string(was) == conf || string(was) == dovecotLearning(major, conf)
	if spec.Learn {
		if err := writeLearnScripts(ctx); err != nil {
			return nil, err
		}
		conf = dovecotLearning(major, conf)
	}
	if _, err := os.Stat(dovecotConf + ".dist"); err != nil {
		if b, err := os.ReadFile(dovecotConf); err == nil && !bytes.HasPrefix(b, []byte("# Managed by SOVA")) {
			_ = os.WriteFile(dovecotConf+".dist", b, 0o644)
		}
	}
	dovecotChanged, err := writeIfChanged(dovecotConf, []byte(conf), 0o644)
	if err != nil {
		return nil, err
	}
	spamSieve := dovecotSieve + "/spam.sieve"
	if ch, err := writeIfChanged(spamSieve, []byte(`# Managed by SOVA: mail marked as spam goes to Junk.
require ["fileinto"];
if header :contains "X-Spam" "Yes" {
  fileinto "Junk";
  stop;
}
`), 0o644); err != nil {
		return nil, err
	} else if ch || !fileExists(dovecotSieve+"/spam.svbin") {
		if out, err := run(ctx, time.Minute, "sievec", spamSieve); err != nil {
			return nil, fmt.Errorf("sievec: %v: %s", err, strings.TrimSpace(string(out)))
		}
	}
	if out, err := run(ctx, time.Minute, "doveconf", "-n"); err != nil {
		return nil, fmt.Errorf("dovecot configuration: %s", strings.TrimSpace(lastLines(string(out), 5)))
	}

	// Maildirs and personal sieve scripts (autoreplies).
	for _, d := range spec.Domains {
		for _, b := range d.Boxes {
			home := filepath.Join(MailRoot, d.Name, b.Local)
			if err := mkdirOwned(filepath.Join(MailRoot, d.Name), uid, gid); err != nil {
				return nil, err
			}
			if err := mkdirOwned(home, uid, gid); err != nil {
				return nil, err
			}
			if err := writeAutoreply(home, b, d.Name, uid, gid); err != nil {
				return nil, err
			}
		}
	}

	// DKIM keys: one per domain, kept when the domain comes back.
	rsUID, rsGID, rsErr := lookupIDs("_rspamd")
	for _, d := range spec.Domains {
		kp := fmt.Sprintf("%s/%s.%s.key", rspamdDKIMDir, d.Name, DKIMSelector)
		txt, err := ensureDKIMKey(kp)
		if err != nil {
			return nil, err
		}
		if rsErr == nil {
			_ = os.Chown(kp, rsUID, rsGID)
		}
		res.DKIM[d.Name] = txt
	}

	// Reload what runs.
	if out, err := run(ctx, time.Minute, "postfix", "check"); err != nil {
		return nil, fmt.Errorf("postfix check: %v: %s", err, strings.TrimSpace(string(out)))
	}
	var failures []error
	for _, unit := range []string{"postfix", "rspamd", "dovecot"} {
		action := "reload-or-restart"
		if unit == "dovecot" && dovecotChanged && !reloadDovecot {
			action = "restart"
		}
		if out, err := run(ctx, time.Minute, "systemctl", action, unit); err != nil {
			failures = append(failures, fmt.Errorf("%s %s: %w: %s", action, unit, err, strings.TrimSpace(string(out))))
		}
	}
	if err := errors.Join(failures...); err != nil {
		return nil, err
	}
	if fileExists(rcNginx) {
		if err := writeRoundcubeConfig(spec.Hostname); err != nil {
			return nil, err
		}
	}
	res.Steps = append(res.Steps, fmt.Sprintf("mail: %d domain(s), %d mailbox line(s)", len(spec.Domains), strings.Count(boxes.String(), "\n")))
	return res, nil
}

func lastLines(s string, n int) string {
	l := strings.Split(strings.TrimSpace(s), "\n")
	if len(l) > n {
		l = l[len(l)-n:]
	}
	return strings.Join(l, "\n")
}

func quotaField(ctx context.Context, mb int) string {
	if dovecotMajor(ctx) == "2.3" {
		return fmt.Sprintf("userdb_quota_rule=*:storage=%dM", mb)
	}
	return fmt.Sprintf("userdb_quota_storage_size=%dM", mb)
}

func writeOwned(path string, data []byte, mode os.FileMode, uid, gid int) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	if err := os.Chown(tmp, uid, gid); err != nil {
		return err
	}
	_ = os.Chmod(tmp, mode)
	return os.Rename(tmp, path)
}

func mkdirOwned(p string, uid, gid int) error {
	if err := os.Mkdir(p, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	fi, err := os.Lstat(p)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a folder", p)
	}
	return os.Chown(p, uid, gid)
}

const relayPasswd = postfixSova + "/relay_passwd"

func relayDest(r *MailRelay) string {
	return "[" + r.Host + "]:" + strconv.Itoa(r.Port)
}

// writeRelayPasswd keeps the relay's sign-in readable by root only.
func writeRelayPasswd(ctx context.Context, r *MailRelay) error {
	if r == nil || r.User == "" {
		_ = os.Remove(relayPasswd)
		_ = os.Remove(relayPasswd + ".db")
		return nil
	}
	if !installed("libsasl2-modules") {
		if err := aptGet(ctx, "install", "-y", "libsasl2-modules"); err != nil {
			return err
		}
	}
	if err := writeOwned(relayPasswd, []byte(relayDest(r)+" "+r.User+":"+r.Password+"\n"), 0o600, 0, 0); err != nil {
		return err
	}
	if out, err := run(ctx, time.Minute, "postmap", relayPasswd); err != nil {
		return fmt.Errorf("postmap relay: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return os.Chmod(relayPasswd+".db", 0o600)
}

func relaySettings(r *MailRelay) []string {
	if r == nil {
		return []string{"relayhost=", "smtp_sasl_auth_enable=no", "smtp_tls_wrappermode=no", "smtp_tls_security_level=may"}
	}
	out := []string{"relayhost=" + relayDest(r), "smtp_tls_security_level=encrypt",
		"smtp_tls_wrappermode=" + map[bool]string{true: "yes", false: "no"}[r.Port == 465]}
	if r.User != "" {
		out = append(out, "smtp_sasl_auth_enable=yes", "smtp_sasl_password_maps=hash:"+relayPasswd,
			"smtp_sasl_security_options=noanonymous", "smtp_sasl_tls_security_options=noanonymous")
	} else {
		out = append(out, "smtp_sasl_auth_enable=no")
	}
	return out
}

func postconfSettings(spec *MailSpec, cert, key string) []string {
	return append(relaySettings(spec.Relay), []string{
		"myhostname=" + spec.Hostname,
		"myorigin=/etc/mailname",
		"mydestination=localhost",
		"mynetworks=127.0.0.0/8 [::1]/128",
		"inet_interfaces=all",
		"inet_protocols=all",
		"virtual_mailbox_domains=hash:" + postfixSova + "/domains",
		"virtual_mailbox_maps=hash:" + postfixSova + "/mailboxes",
		"virtual_alias_maps=hash:" + postfixSova + "/aliases",
		"virtual_transport=lmtp:unix:private/dovecot-lmtp",
		"smtpd_sender_login_maps=hash:" + postfixSova + "/senders",
		"smtpd_tls_cert_file=" + cert,
		"smtpd_tls_key_file=" + key,
		"smtpd_tls_security_level=may",
		"smtpd_tls_protocols=>=TLSv1.2",
		"smtpd_tls_mandatory_protocols=>=TLSv1.2",
		"smtpd_tls_auth_only=yes",
		"smtpd_sasl_type=dovecot",
		"smtpd_sasl_path=private/auth",
		"smtpd_sasl_auth_enable=no",
		"smtpd_helo_required=yes",
		"disable_vrfy_command=yes",
		"smtpd_relay_restrictions=permit_mynetworks permit_sasl_authenticated defer_unauth_destination",
		"smtpd_recipient_restrictions=permit_mynetworks permit_sasl_authenticated reject_unauth_destination reject_unknown_recipient_domain",
		"smtpd_helo_restrictions=permit_mynetworks permit_sasl_authenticated reject_invalid_helo_hostname reject_non_fqdn_helo_hostname",
		"smtpd_sender_restrictions=permit_mynetworks reject_non_fqdn_sender reject_unknown_sender_domain",
		"message_size_limit=" + strconv.Itoa(spec.MaxSizeMB*1024*1024),
		"mailbox_size_limit=0",
		"recipient_delimiter=+",
		"smtpd_milters=inet:127.0.0.1:11332",
		"non_smtpd_milters=inet:127.0.0.1:11332",
		"milter_default_action=accept",
		"milter_protocol=6",
		"milter_mail_macros=i {mail_addr} {client_addr} {client_name} {auth_authen}",
		"smtputf8_enable=no",
	}...)
}

// handleMailPort25 says whether this server can reach other mail servers
// directly: many providers block outgoing port 25.
func handleMailPort25(ctx context.Context, _ json.RawMessage) (any, error) {
	hosts := []string{"gmail-smtp-in.l.google.com:25", "mx00.mail.com:25", "mta5.am0.yahoodns.net:25"}
	res := make(chan bool, len(hosts))
	for _, h := range hosts {
		go func() {
			d := net.Dialer{Timeout: 8 * time.Second}
			c, err := d.DialContext(ctx, "tcp4", h)
			if err == nil {
				c.Close()
			}
			res <- err == nil
		}()
	}
	for range hosts {
		if <-res {
			return true, nil
		}
	}
	return false, nil
}

// Options of the submission services (587 STARTTLS, 465 TLS): sign-in
// required, and only as an address the account owns.
var submissionOpts = []string{
	"smtpd_tls_security_level=encrypt",
	"smtpd_sasl_auth_enable=yes",
	"smtpd_tls_auth_only=yes",
	"smtpd_client_restrictions=permit_sasl_authenticated,reject",
	"smtpd_helo_restrictions=",
	"smtpd_sender_restrictions=reject_sender_login_mismatch,permit_sasl_authenticated,reject",
	"smtpd_relay_restrictions=permit_sasl_authenticated,reject",
	"smtpd_recipient_restrictions=permit_sasl_authenticated,reject",
	"milter_macro_daemon_name=ORIGINATING",
}

func configurePostfix(ctx context.Context, spec *MailSpec, cert, key string) error {
	args := append([]string{"-e"}, postconfSettings(spec, cert, key)...)
	if out, err := run(ctx, time.Minute, "postconf", args...); err != nil {
		return fmt.Errorf("postconf: %v: %s", err, strings.TrimSpace(string(out)))
	}
	for _, svc := range []struct{ name, extra string }{{"submission", ""}, {"submissions", "smtpd_tls_wrappermode=yes"}} {
		line := svc.name + "/inet=" + svc.name + " inet n - y - - smtpd"
		if out, err := run(ctx, time.Minute, "postconf", "-M", line); err != nil {
			return fmt.Errorf("postconf -M: %v: %s", err, strings.TrimSpace(string(out)))
		}
		opts := append([]string{"syslog_name=postfix/" + svc.name}, submissionOpts...)
		if svc.extra != "" {
			opts = append(opts, svc.extra)
		}
		for _, o := range opts {
			if out, err := run(ctx, time.Minute, "postconf", "-P", svc.name+"/inet/"+o); err != nil {
				return fmt.Errorf("postconf -P: %v: %s", err, strings.TrimSpace(string(out)))
			}
		}
	}
	return nil
}

func dovecotConfig(major string, spec *MailSpec, cert, key string, vmailUID int) string {
	if major == "2.3" {
		return fmt.Sprintf(`# Managed by SOVA (Dovecot 2.3). The distribution's file is kept as dovecot.conf.dist.
protocols = imap pop3 lmtp
listen = *, ::
mail_location = maildir:%[1]s/%%d/%%n/Maildir
mail_home = %[1]s/%%d/%%n
mail_uid = %[2]s
mail_gid = %[2]s
first_valid_uid = %[3]d
last_valid_uid = %[3]d
mail_plugins = quota
mailbox_list_index = yes

auth_mechanisms = plain login
disable_plaintext_auth = yes
auth_username_format = %%Lu
ssl = yes
ssl_cert = <%[4]s
ssl_key = <%[5]s
ssl_min_protocol = TLSv1.2
ssl_prefer_server_ciphers = yes

passdb {
  driver = passwd-file
  args = %[6]s
}
userdb {
  driver = passwd-file
  args = %[6]s
}

namespace inbox {
  inbox = yes
  separator = /
  mailbox Drafts {
    special_use = \Drafts
    auto = subscribe
  }
  mailbox Junk {
    special_use = \Junk
    auto = subscribe
  }
  mailbox Sent {
    special_use = \Sent
    auto = subscribe
  }
  mailbox Trash {
    special_use = \Trash
    auto = subscribe
  }
}

service lmtp {
  unix_listener /var/spool/postfix/private/dovecot-lmtp {
    mode = 0600
    user = postfix
    group = postfix
  }
}
service auth {
  unix_listener /var/spool/postfix/private/auth {
    mode = 0660
    user = postfix
    group = postfix
  }
}

protocol imap {
  mail_plugins = $mail_plugins imap_quota
}
protocol lmtp {
  mail_plugins = $mail_plugins sieve
  postmaster_address = postmaster@%[7]s
}

plugin {
  quota = maildir:User quota
  quota_rule = *:storage=0
  quota_grace = 10%%%%
  quota_status_success = DUNNO
  sieve = file:~/sieve;active=~/.dovecot.sieve
  sieve_before = %[8]s/spam.sieve
  sieve_vacation_dont_check_recipient = yes
}
`, MailRoot, mailUser, vmailUID, cert, key, dovecotUsers, spec.Hostname, dovecotSieve)
	}
	return fmt.Sprintf(`# Managed by SOVA (Dovecot 2.4). The distribution's file is kept as dovecot.conf.dist.
dovecot_config_version = 2.4.0
dovecot_storage_version = 2.4.0
protocols = imap pop3 lmtp
listen = *, ::
mail_driver = maildir
mail_home = %[1]s/%%{user | domain}/%%{user | username}
mail_path = ~/Maildir
mail_uid = %[2]s
mail_gid = %[2]s
first_valid_uid = %[3]d
last_valid_uid = %[3]d
mailbox_list_index = yes

auth_mechanisms = plain login
auth_allow_cleartext = no
auth_username_format = %%{user | lower}
ssl = yes
ssl_server_cert_file = %[4]s
ssl_server_key_file = %[5]s
ssl_min_protocol = TLSv1.2

passdb passwd-file {
  passwd_file_path = %[6]s
}
userdb passwd-file {
  passwd_file_path = %[6]s
}

namespace inbox {
  inbox = yes
  separator = /
  mailbox Drafts {
    special_use = \Drafts
    auto = subscribe
  }
  mailbox Junk {
    special_use = \Junk
    auto = subscribe
  }
  mailbox Sent {
    special_use = \Sent
    auto = subscribe
  }
  mailbox Trash {
    special_use = \Trash
    auto = subscribe
  }
}

service lmtp {
  unix_listener /var/spool/postfix/private/dovecot-lmtp {
    mode = 0600
    user = postfix
    group = postfix
  }
}
service auth {
  unix_listener /var/spool/postfix/private/auth {
    mode = 0660
    user = postfix
    group = postfix
  }
}

mail_plugins {
  quota = yes
}
quota "User quota" {
}
quota_storage_grace = 10M
protocol imap {
  mail_plugins {
    imap_quota = yes
  }
}
protocol lmtp {
  mail_plugins {
    sieve = yes
  }
  postmaster_address = postmaster@%[7]s
}

sieve_script personal {
  type = personal
  driver = file
  path = ~/sieve
  active_path = ~/.dovecot.sieve
}
sieve_script spam {
  type = before
  driver = file
  path = %[8]s/spam.sieve
}
sieve_vacation_check_recipient = no
`, MailRoot, mailUser, vmailUID, cert, key, dovecotUsers, spec.Hostname, dovecotSieve)
}

// writeAutoreply installs or removes the mailbox's vacation script.
func writeAutoreply(home string, b MailBoxSpec, domain string, uid, gid int) error {
	dir := filepath.Join(home, "sieve")
	script := filepath.Join(dir, "sova.sieve")
	active := filepath.Join(home, ".dovecot.sieve")
	if b.AutoSubject == "" && b.AutoBody == "" {
		if t, err := os.Readlink(active); err == nil && strings.HasSuffix(t, "sova.sieve") {
			_ = os.Remove(active)
		}
		_ = os.Remove(script)
		return nil
	}
	if err := mkdirOwned(dir, uid, gid); err != nil {
		return err
	}
	q := func(s string) string { return strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) }
	body := fmt.Sprintf(`# Managed by SOVA: autoreply
require ["vacation"];
vacation :days 1 :subject "%s" :from "%s@%s" "%s";
`, q(b.AutoSubject), b.Local, domain, q(b.AutoBody))
	if err := writeOwned(script, []byte(body), 0o600, uid, gid); err != nil {
		return err
	}
	_ = os.Remove(active)
	if err := os.Symlink("sieve/sova.sieve", active); err != nil {
		return err
	}
	return os.Lchown(active, uid, gid)
}

func ensureDKIMKey(path string) (string, error) {
	var key *rsa.PrivateKey
	if b, err := os.ReadFile(path); err == nil {
		if blk, _ := pem.Decode(b); blk != nil {
			if k, err := x509.ParsePKCS1PrivateKey(blk.Bytes); err == nil {
				key = k
			} else if k, err := x509.ParsePKCS8PrivateKey(blk.Bytes); err == nil {
				key, _ = k.(*rsa.PrivateKey)
			}
		}
	}
	if key == nil {
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			return "", err
		}
		key = k
		pemb := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
		if err := os.WriteFile(path, pemb, 0o640); err != nil {
			return "", err
		}
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return "", err
	}
	return "v=DKIM1; k=rsa; p=" + base64.StdEncoding.EncodeToString(der), nil
}

func ensureMailSelfSigned(host, certFile, keyFile string) error {
	if b, err := os.ReadFile(certFile); err == nil {
		if blk, _ := pem.Decode(b); blk != nil {
			if c, err := x509.ParseCertificate(blk.Bytes); err == nil && c.VerifyHostname(host) == nil && time.Until(c.NotAfter) > 30*24*time.Hour {
				return nil
			}
		}
	}
	certPEM, keyPEM, err := selfSignedPair(host)
	if err != nil {
		return err
	}
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		return err
	}
	return os.WriteFile(certFile, certPEM, 0o644)
}

// ---- queue ----

type MailQueueItem struct {
	ID         string   `json:"id"`
	Queue      string   `json:"queue"` // active, deferred, hold, incoming
	Arrival    int64    `json:"arrival"`
	Size       int64    `json:"size"`
	Sender     string   `json:"sender"`
	Recipients []string `json:"recipients"`
	Reason     string   `json:"reason"`
}

func mailQueue(ctx context.Context) ([]MailQueueItem, error) {
	out, err := run(ctx, 30*time.Second, "postqueue", "-j")
	if err != nil {
		return nil, fmt.Errorf("postqueue: %v: %s", err, strings.TrimSpace(string(out)))
	}
	list := []MailQueueItem{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var j struct {
			QueueName  string `json:"queue_name"`
			QueueID    string `json:"queue_id"`
			Arrival    int64  `json:"arrival_time"`
			Size       int64  `json:"message_size"`
			Sender     string `json:"sender"`
			Recipients []struct {
				Address string `json:"address"`
				Reason  string `json:"delay_reason"`
			} `json:"recipients"`
		}
		if json.Unmarshal(sc.Bytes(), &j) != nil {
			continue
		}
		it := MailQueueItem{ID: j.QueueID, Queue: j.QueueName, Arrival: j.Arrival, Size: j.Size, Sender: j.Sender, Recipients: []string{}}
		for _, r := range j.Recipients {
			it.Recipients = append(it.Recipients, r.Address)
			if it.Reason == "" {
				it.Reason = r.Reason
			}
		}
		list = append(list, it)
		if len(list) >= 1000 {
			break
		}
	}
	return list, nil
}

func handleMailQueue(ctx context.Context, _ json.RawMessage) (any, error) { return mailQueue(ctx) }

type MailQueueActionParams struct {
	Action string `json:"action"` // flush, delete, delete_all
	ID     string `json:"id"`
}

var queueIDRe = regexp.MustCompile(`^[0-9A-Za-z]{6,20}$`)

func handleMailQueueAction(ctx context.Context, raw json.RawMessage) (any, error) {
	var p MailQueueActionParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	var out []byte
	var err error
	switch p.Action {
	case "flush":
		out, err = run(ctx, time.Minute, "postqueue", "-f")
	case "delete":
		if !queueIDRe.MatchString(p.ID) {
			return nil, errors.New("bad queue id")
		}
		out, err = run(ctx, time.Minute, "postsuper", "-d", p.ID)
	case "delete_all":
		out, err = run(ctx, time.Minute, "postsuper", "-d", "ALL")
	default:
		return nil, errors.New("unknown action")
	}
	if err != nil {
		return nil, fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil, nil
}

// ---- usage and removal ----

// handleMailUsage returns bytes used per mailbox address.
func handleMailUsage(_ context.Context, _ json.RawMessage) (any, error) {
	usage := map[string]int64{}
	doms, _ := os.ReadDir(MailRoot)
	for _, d := range doms {
		if !d.IsDir() || !ValidDomain(d.Name()) {
			continue
		}
		boxes, _ := os.ReadDir(filepath.Join(MailRoot, d.Name()))
		for _, b := range boxes {
			if !b.IsDir() {
				continue
			}
			var total int64
			_ = filepath.WalkDir(filepath.Join(MailRoot, d.Name(), b.Name(), "Maildir"), func(_ string, e fs.DirEntry, err error) error {
				if err == nil && e.Type().IsRegular() {
					if fi, err := e.Info(); err == nil {
						total += fi.Size()
					}
				}
				return nil
			})
			usage[b.Name()+"@"+d.Name()] = total
		}
	}
	return usage, nil
}

type MailPurgeParams struct {
	Domain string `json:"domain"`
	Local  string `json:"local"` // "" → the whole domain
}

// handleMailPurge deletes stored mail of a removed mailbox or domain.
func handleMailPurge(_ context.Context, raw json.RawMessage) (any, error) {
	var p MailPurgeParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if !ValidDomain(p.Domain) || (p.Local != "" && !ValidMailLocal(p.Local)) {
		return nil, errors.New("bad address")
	}
	target := filepath.Join(MailRoot, p.Domain)
	if p.Local != "" {
		target = filepath.Join(target, p.Local)
	} else {
		_ = os.Remove(fmt.Sprintf("%s/%s.%s.key", rspamdDKIMDir, p.Domain, DKIMSelector))
	}
	return nil, os.RemoveAll(target)
}

// mailDirs creates SOVA's mail folders with explicit modes (the agent runs
// with umask 027, and Dovecot reads the global sieve script as vmail).
func mailDirs() error {
	for d, mode := range map[string]os.FileMode{postfixSova: 0o755, dovecotSieve: 0o755, rspamdDKIMDir: 0o750, mailSelfSigned: 0o750} {
		if err := os.MkdirAll(d, mode); err != nil {
			return err
		}
		if err := os.Chmod(d, mode); err != nil {
			return err
		}
	}
	if uid, gid, err := lookupIDs("_rspamd"); err == nil {
		_ = os.Chown(rspamdDKIMDir, uid, gid)
	}
	return nil
}
