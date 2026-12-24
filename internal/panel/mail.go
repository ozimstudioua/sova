package panel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"sova/internal/agent"
	"sova/internal/auth"
)

// Mail: domains, mailboxes and aliases live in the panel's database;
// every change queues one mail.apply that hands the agent the whole state.

type MailSettings struct {
	Hostname   string `json:"hostname"`
	CertSiteID int64  `json:"cert_site_id"` // 0: self-signed
	MaxSizeMB  int    `json:"max_size_mb"`
	// Relay: send outgoing mail through another SMTP server.
	Relay *agent.MailRelay `json:"relay,omitempty"`
	// From: the sender of the panel's own letters, when a service takes them.
	From string `json:"from,omitempty"`
}

func (st MailSettings) public() MailSettings {
	if st.Relay != nil {
		r := *st.Relay
		if r.Password != "" {
			r.Password = secretMask
		}
		st.Relay = &r
	}
	return st
}

func (s *Server) mailSettings() MailSettings {
	st := MailSettings{MaxSizeMB: 25}
	s.getSetting("mail", &st)
	if st.MaxSizeMB == 0 {
		st.MaxSizeMB = 25
	}
	return st
}

func (s *Server) mailStatus(ctx context.Context) agent.MailStatus {
	var st agent.MailStatus
	_ = s.agent.Call(ctx, "mail.status", nil, &st)
	return st
}

type MailDomain struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	UserID    *int64 `json:"user_id"`
	CatchAll  string `json:"catch_all"`
	DKIM      string `json:"dkim"`
	Boxes     int    `json:"boxes"`
	Aliases   int    `json:"aliases"`
	CreatedAt int64  `json:"created_at"`
}

type MailBox struct {
	ID           int64    `json:"id"`
	DomainID     int64    `json:"domain_id"`
	Local        string   `json:"local"`
	Address      string   `json:"address"`
	QuotaMB      int      `json:"quota_mb"`
	Enabled      bool     `json:"enabled"`
	Forward      []string `json:"forward"`
	KeepCopy     bool     `json:"keep_copy"`
	RelayForward bool     `json:"relay_forward"`
	Paused       int64    `json:"forward_paused"` // since when the panel holds forwarding back
	PausedWhy    string   `json:"forward_paused_why"`
	AutoSubject  string   `json:"auto_subject"`
	AutoBody     string   `json:"auto_body"`
	Note         string   `json:"note"`
	UsedBytes    int64    `json:"used_bytes"`
	CreatedAt    int64    `json:"created_at"`
	hash         string
}

type MailAlias struct {
	ID       int64    `json:"id"`
	DomainID int64    `json:"domain_id"`
	Local    string   `json:"local"`
	Address  string   `json:"address"`
	Targets  []string `json:"targets"`
}

const mailDomainCols = `d.id, d.name, d.user_id, d.catch_all, d.dkim, d.created_at,
	(SELECT COUNT(*) FROM mail_boxes b WHERE b.domain_id = d.id),
	(SELECT COUNT(*) FROM mail_aliases a WHERE a.domain_id = d.id)`

func scanMailDomain(row interface{ Scan(...any) error }) (*MailDomain, error) {
	var d MailDomain
	var uid sql.NullInt64
	if err := row.Scan(&d.ID, &d.Name, &uid, &d.CatchAll, &d.DKIM, &d.CreatedAt, &d.Boxes, &d.Aliases); err != nil {
		return nil, err
	}
	if uid.Valid {
		d.UserID = &uid.Int64
	}
	return &d, nil
}

func splitList(s string) []string {
	out := []string{}
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

type mailReader interface {
	Query(string, ...any) (*sql.Rows, error)
}

func mailBoxes(db mailReader, domainID int64, domain string) ([]*MailBox, error) {
	rows, err := db.Query(`SELECT id, domain_id, local, password_hash, quota_mb, enabled, forward, keep_copy, relay_forward, forward_paused, forward_paused_why, auto_subject, auto_body, note, created_at
		FROM mail_boxes WHERE domain_id = ? ORDER BY local`, domainID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []*MailBox{}
	for rows.Next() {
		var b MailBox
		var fwd string
		if err := rows.Scan(&b.ID, &b.DomainID, &b.Local, &b.hash, &b.QuotaMB, &b.Enabled, &fwd, &b.KeepCopy, &b.RelayForward, &b.Paused, &b.PausedWhy, &b.AutoSubject, &b.AutoBody, &b.Note, &b.CreatedAt); err != nil {
			return nil, err
		} else {
			b.Forward = splitList(fwd)
			b.Address = b.Local + "@" + domain
			list = append(list, &b)
		}
	}
	return list, rows.Err()
}

func mailAliases(db mailReader, domainID int64, domain string) ([]*MailAlias, error) {
	rows, err := db.Query(`SELECT id, domain_id, local, targets FROM mail_aliases WHERE domain_id = ? ORDER BY local`, domainID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []*MailAlias{}
	for rows.Next() {
		var a MailAlias
		var t string
		if err := rows.Scan(&a.ID, &a.DomainID, &a.Local, &t); err != nil {
			return nil, err
		} else {
			a.Targets = splitList(t)
			a.Address = a.Local + "@" + domain
			list = append(list, &a)
		}
	}
	return list, rows.Err()
}

// mailCertFiles returns the certificate files of the chosen site, if it has one.
func (s *Server) mailCertFiles(st MailSettings) (string, string) {
	if st.CertSiteID == 0 {
		return "", ""
	}
	var status string
	var notAfter int64
	if s.db.QueryRow(`SELECT status, not_after FROM certificates WHERE site_id = ?`, st.CertSiteID).Scan(&status, &notAfter) != nil || notAfter == 0 {
		return "", ""
	}
	// Until it carries the mail host name (being reissued), the self-signed
	// certificate stays.
	covers := false
	for _, o := range s.mailCertOptions(st.Hostname) {
		covers = covers || (o.SiteID == st.CertSiteID && o.Covers)
	}
	if !covers {
		return "", ""
	}
	return agent.SSLCertPath(st.CertSiteID), agent.SSLKeyPath(st.CertSiteID)
}

func (s *Server) mailSpec() (*agent.MailSpec, error) {
	st := s.mailSettings()
	spec := &agent.MailSpec{Hostname: st.Hostname, MaxSizeMB: st.MaxSizeMB, Domains: []agent.MailDomainSpec{}, Relay: st.Relay, Learn: s.antispamLearns()}
	spec.CertFile, spec.KeyFile = s.mailCertFiles(st)
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT ` + mailDomainCols + ` FROM mail_domains d ORDER BY d.name`)
	if err != nil {
		return nil, err
	}
	var doms []*MailDomain
	for rows.Next() {
		d, err := scanMailDomain(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		doms = append(doms, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, d := range doms {
		ds := agent.MailDomainSpec{Name: d.Name, CatchAll: d.CatchAll, Boxes: []agent.MailBoxSpec{}, Aliases: []agent.MailAliasSpec{}}
		bs, err := mailBoxes(tx, d.ID, d.Name)
		if err != nil {
			return nil, err
		}
		for _, b := range bs {
			if !b.Enabled {
				continue
			}
			if b.Paused != 0 {
				b.Forward = nil // letters stay in the mailbox
			}
			ds.Boxes = append(ds.Boxes, agent.MailBoxSpec{Local: b.Local, Hash: b.hash, QuotaMB: b.QuotaMB, Forward: b.Forward,
				KeepCopy: b.KeepCopy, RelayForward: b.RelayForward, AutoSubject: b.AutoSubject, AutoBody: b.AutoBody})
		}
		as, err := mailAliases(tx, d.ID, d.Name)
		if err != nil {
			return nil, err
		}
		for _, a := range as {
			ds.Aliases = append(ds.Aliases, agent.MailAliasSpec{Local: a.Local, Targets: a.Targets})
		}
		spec.Domains = append(spec.Domains, ds)
	}
	return spec, nil
}

// mailChange commits the desired state and its work together.
func (s *Server) mailChange(u *User, purge *agent.MailPurgeParams, change func(*sql.Tx) error) error {
	err := s.inTx(func(tx *sql.Tx) error {
		if change != nil {
			if err := change(tx); err != nil {
				return err
			}
		}
		var queued bool
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM tasks WHERE kind='mail.apply' AND status='queued')").Scan(&queued); err != nil {
			return err
		}
		if !queued {
			if _, err := enqueueTx(tx, "mail.apply", nil, u, "mail", nil); err != nil {
				return err
			}
		}
		if purge != nil {
			_, err := enqueueTx(tx, "mail.purge", nil, u, strings.TrimPrefix(purge.Local+"@"+purge.Domain, "@"), purge)
			return err
		}
		return nil
	})
	if err == nil {
		s.wakeFor("mail.apply")
	}
	return err
}

func (s *Server) mailExec(u *User, purge *agent.MailPurgeParams, query string, args ...any) (sql.Result, error) {
	var res sql.Result
	err := s.mailChange(u, purge, func(tx *sql.Tx) error {
		var err error
		res, err = tx.Exec(query, args...)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return errChanged
		}
		return nil
	})
	return res, err
}

func (s *Server) taskMail(ctx context.Context, kind, params string, logf func(string, ...any)) error {
	switch kind {
	case "mail.install":
		var p agent.MailInstallParams
		if err := json.Unmarshal([]byte(params), &p); err != nil {
			return err
		}
		logf("installing Postfix, Dovecot, Rspamd%s", map[bool]string{true: " and Roundcube", false: ""}[p.Webmail])
		var res agent.MailApplyResult
		if err := s.agent.CallTimeout(ctx, 40*time.Minute, "mail.install", p, &res); err != nil {
			return err
		}
		for _, st := range res.Steps {
			logf("%s", st)
		}
		s.mailFirewall(ctx, logf)
		return s.applyMail(ctx, logf)
	case "mail.webmail":
		logf("installing Roundcube")
		if err := s.agent.CallTimeout(ctx, 30*time.Minute, "mail.webmail_install", nil, nil); err != nil {
			return err
		}
		return s.applyMail(ctx, logf)
	case "mail.apply":
		return s.applyMail(ctx, logf)
	case "mail.purge":
		var p agent.MailPurgeParams
		if err := json.Unmarshal([]byte(params), &p); err != nil {
			return err
		}
		// The name may be in use again: then what is stored belongs to the
		// new owner and stays.
		var n int
		var readErr error
		if p.Local == "" {
			readErr = s.db.QueryRow(`SELECT COUNT(*) FROM mail_domains WHERE name = ?`, p.Domain).Scan(&n)
		} else {
			readErr = s.db.QueryRow(`SELECT COUNT(*) FROM mail_boxes b JOIN mail_domains d ON d.id = b.domain_id WHERE d.name = ? AND b.local = ?`, p.Domain, p.Local).Scan(&n)
		}
		if readErr != nil {
			return readErr
		}
		if n > 0 {
			logf("%s exists again: its mail is not deleted", strings.TrimPrefix(p.Local+"@"+p.Domain, "@"))
			return nil
		}
		logf("deleting stored mail of %s", strings.TrimPrefix(p.Local+"@"+p.Domain, "@"))
		return s.agent.CallTimeout(ctx, 30*time.Minute, "mail.purge", p, nil)
	}
	return fmt.Errorf("unknown task %q", kind)
}

func (s *Server) applyMail(ctx context.Context, logf func(string, ...any)) error {
	spec, err := s.mailSpec()
	if err != nil {
		return err
	}
	var res agent.MailApplyResult
	if err := s.agent.CallTimeout(ctx, 10*time.Minute, "mail.apply", spec, &res); err != nil {
		return err
	}
	for _, st := range res.Steps {
		logf("%s", st)
	}
	for dom, txt := range res.DKIM {
		var old string
		var id int64
		if s.db.QueryRow(`SELECT id, dkim FROM mail_domains WHERE name = ?`, dom).Scan(&id, &old) != nil {
			continue
		}
		if old != txt {
			_, _ = s.db.Exec(`UPDATE mail_domains SET dkim = ? WHERE id = ?`, txt, id)
			if n := s.addMailRecords(id, nil); n > 0 {
				logf("%s: %d DNS record(s) added to the zone", dom, n)
			}
		}
	}
	// New domains and mailboxes get their antispam rules with this.
	if err := s.antispamSync(ctx); err != nil {
		logf("antispam: %v", err)
	}
	return nil
}

// mailFirewall opens the mail ports when the firewall is on.
func (s *Server) mailFirewall(ctx context.Context, logf func(string, ...any)) {
	s.openFirewall(ctx, "tcp", mailPorts, "Mail", logf)
}

const mailPorts = "25,465,587,110,143,993,995"

// ---- DNS records ----

type MailRecord struct {
	agent.DNSRecord
	Host   string `json:"host"`   // full name
	Status string `json:"status"` // ok, missing, different, unknown
	Found  string `json:"found"`
}

// relaySPF: the SPF include of relay services whose value is fixed and
// documented. Others show it in their dashboards, per account.
// Brevo is no longer offered in the interface; its line stays for servers
// that already send through it.
var relaySPF = map[string]string{
	"smtp-pulse.com":       "mxsspf.sendpulse.com",
	"smtp-relay.brevo.com": "spf.brevo.com",
	"mail.smtp2go.com":     "spf.smtp2go.com",
	"smtp.mailgun.org":     "mailgun.org",
	"smtp.eu.mailgun.org":  "mailgun.org",
	"smtp.sendgrid.net":    "sendgrid.net",
}

// relayInclude is the SPF include for a relay host, "" if it has none fixed.
func relayInclude(host string) string {
	if strings.HasPrefix(host, "email-smtp.") && strings.HasSuffix(host, ".amazonaws.com") {
		return "amazonses.com"
	}
	return relaySPF[host]
}

// mailRecords are the records a mail domain needs.
func (s *Server) mailRecords(d *MailDomain) []agent.DNSRecord {
	st := s.mailSettings()
	dns := s.dnsSettings()
	spf := "v=spf1 a mx"
	if dns.IP4 != "" {
		spf += " ip4:" + dns.IP4
	}
	if dns.IP6 != "" {
		spf += " ip6:" + dns.IP6
	}
	if st.Relay != nil {
		if inc := relayInclude(st.Relay.Host); inc != "" {
			spf += " include:" + inc
		}
	}
	spf += " ~all"
	recs := []agent.DNSRecord{
		{Name: "@", Type: "MX", TTL: 3600, Priority: 10, Value: st.Hostname + "."},
		{Name: "@", Type: "TXT", TTL: 3600, Value: spf},
		{Name: "_dmarc", Type: "TXT", TTL: 3600, Value: "v=DMARC1; p=none; adkim=r; aspf=r"},
	}
	if d.DKIM != "" {
		recs = append(recs, agent.DNSRecord{Name: agent.DKIMSelector + "._domainkey", Type: "TXT", TTL: 3600, Value: d.DKIM})
	}
	// The mail host's address, when it lives in this domain.
	if rel, ok := strings.CutSuffix(st.Hostname, "."+d.Name); ok {
		if dns.IP4 != "" {
			recs = append(recs, agent.DNSRecord{Name: rel, Type: "A", TTL: 3600, Value: dns.IP4})
		}
		if dns.IP6 != "" {
			recs = append(recs, agent.DNSRecord{Name: rel, Type: "AAAA", TTL: 3600, Value: dns.IP6})
		}
	}
	return recs
}

// addMailRecords puts the mail records into the domain's zone when the
// panel serves it, without replacing records the owner set: an existing MX,
// SPF or DMARC stays. Returns how many records were added.
func (s *Server) addMailRecords(domainID int64, u *User) int {
	d, err := scanMailDomain(s.db.QueryRow(`SELECT `+mailDomainCols+` FROM mail_domains d WHERE d.id = ?`, domainID))
	if err != nil {
		return 0
	}
	zid, zone, _, ok := s.zoneOf(d.Name)
	if !ok {
		return 0
	}
	rel := func(name string) string {
		full := d.Name
		if name != "@" {
			full = name + "." + d.Name
		}
		if full == zone {
			return "@"
		}
		return strings.TrimSuffix(full, "."+zone)
	}
	existing := s.zoneRecords(zid)
	has := func(name, typ, prefix string) bool {
		for _, r := range existing {
			if r.Name == name && r.Type == typ && strings.HasPrefix(r.Value, prefix) {
				return true
			}
		}
		return false
	}
	added := 0
	records := s.mailRecords(d)
	err = s.inTx(func(tx *sql.Tx) error {
		for _, r := range records {
			r.Name = rel(r.Name)
			prefix := ""
			switch {
			case r.Type == "MX", r.Type == "A", r.Type == "AAAA":
				prefix = ""
			case strings.HasPrefix(r.Value, "v=spf1"):
				prefix = "v=spf1"
			case strings.HasPrefix(r.Value, "v=DMARC1"):
				prefix = "v=DMARC1"
			case strings.HasPrefix(r.Value, "v=DKIM1"):
				// A new key replaces the old one.
				if _, err := tx.Exec(`DELETE FROM dns_records WHERE zone_id = ? AND name = ? AND type = 'TXT' AND value LIKE 'v=DKIM1%' AND value <> ?`, zid, r.Name, r.Value); err != nil {
					return err
				}
				prefix = r.Value
			}
			if has(r.Name, r.Type, prefix) {
				continue
			}
			if r.Validate() != nil {
				continue
			}
			if _, err := tx.Exec(`INSERT INTO dns_records (zone_id, name, type, ttl, priority, value) VALUES (?,?,?,?,?,?)`,
				zid, r.Name, r.Type, r.TTL, r.Priority, r.Value); err != nil {
				return err
			}
			added++
		}
		if added > 0 {
			return queueZoneTx(tx, zid, u, zone)
		}
		return nil
	})
	if err != nil {
		s.log.Error("mail DNS", "err", err)
		return 0
	}
	if added > 0 {
		s.wakeFor("dns.apply")
	}
	return added
}

func (s *Server) resolver(srv string) *net.Resolver {
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		d := net.Dialer{Timeout: 4 * time.Second}
		return d.DialContext(ctx, network, srv)
	}}
}

// checkMailRecords looks the expected records up through public resolvers.
func (s *Server) checkMailRecords(ctx context.Context, d *MailDomain) []MailRecord {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	res := s.resolver(s.cfg.DNSResolvers[0])
	out := []MailRecord{}
	for _, r := range s.mailRecords(d) {
		host := d.Name
		if r.Name != "@" {
			host = r.Name + "." + d.Name
		}
		m := MailRecord{DNSRecord: r, Host: host, Status: "missing"}
		switch r.Type {
		case "MX":
			mxs, err := res.LookupMX(ctx, rooted(host))
			for _, mx := range mxs {
				if strings.EqualFold(strings.TrimSuffix(mx.Host, "."), strings.TrimSuffix(r.Value, ".")) || s.leadsHere(ctx, res, mx.Host) {
					m.Status = "ok"
				}
				m.Found = strings.TrimSpace(m.Found + " " + strings.TrimSuffix(mx.Host, "."))
			}
			if m.Status != "ok" && len(mxs) > 0 {
				m.Status = "different"
			}
			if err != nil && !isNotFound(err) {
				m.Status = "unknown"
			}
		case "TXT":
			txts, err := res.LookupTXT(ctx, rooted(host))
			prefix, _, _ := strings.Cut(r.Value, ";")
			prefix, _, _ = strings.Cut(prefix, " ")
			for _, t := range txts {
				norm := func(v string) string { return strings.ReplaceAll(v, " ", "") }
				if norm(t) == norm(r.Value) || sameMailTXT(r.Value, t) {
					m.Status, m.Found = "ok", t
					break
				}
				if strings.HasPrefix(t, prefix) {
					m.Status, m.Found = "different", t
				}
			}
			if err != nil && !isNotFound(err) {
				m.Status = "unknown"
			}
		case "A", "AAAA":
			ips, err := res.LookupIPAddr(ctx, rooted(host))
			for _, ip := range ips {
				if ip.IP.Equal(net.ParseIP(r.Value)) {
					m.Status = "ok"
				}
			}
			if m.Status != "ok" && len(ips) > 0 {
				m.Status = "different"
				m.Found = ips[0].IP.String()
			}
			if err != nil && !isNotFound(err) {
				m.Status = "unknown"
			}
		}
		out = append(out, m)
	}
	return out
}

// leadsHere: whether a mail host name points to this server, under
// another name than the panel's (mail.example.com for example.com).
func (s *Server) leadsHere(ctx context.Context, res *net.Resolver, host string) bool {
	dns := s.dnsSettings()
	ips, _ := res.LookupIPAddr(ctx, rooted(strings.TrimSuffix(host, ".")))
	for _, ip := range ips {
		if (dns.IP4 != "" && ip.IP.Equal(net.ParseIP(dns.IP4))) || (dns.IP6 != "" && ip.IP.Equal(net.ParseIP(dns.IP6))) {
			return true
		}
	}
	return false
}

// sameMailTXT: whether a found SPF or DMARC record says what the wanted
// one does, written otherwise: SPF terms in another order, DMARC tags in
// another order or left at their defaults, DMARC reports added.
func sameMailTXT(want, got string) bool {
	lw, lg := strings.ToLower(strings.TrimSpace(want)), strings.ToLower(strings.TrimSpace(got))
	switch {
	case strings.HasPrefix(lw, "v=spf1"):
		if !strings.HasPrefix(lg, "v=spf1") {
			return false
		}
		set := func(v string) map[string]bool {
			m := map[string]bool{}
			for _, f := range strings.Fields(v) {
				m[f] = true
			}
			return m
		}
		a, b := set(lw), set(lg)
		if len(a) != len(b) {
			return false
		}
		for k := range a {
			if !b[k] {
				return false
			}
		}
		return true
	case strings.HasPrefix(lw, "v=dmarc1"):
		if !strings.HasPrefix(lg, "v=dmarc1") {
			return false
		}
		tags := func(v string) map[string]string {
			m := map[string]string{"adkim": "r", "aspf": "r", "pct": "100"}
			for _, part := range strings.Split(v, ";") {
				k, val, ok := strings.Cut(strings.TrimSpace(part), "=")
				if ok {
					m[strings.TrimSpace(k)] = strings.TrimSpace(val)
				}
			}
			return m
		}
		a, b := tags(lw), tags(lg)
		for k, v := range a {
			if b[k] != v {
				return false
			}
		}
		return true
	}
	return false
}

func isNotFound(err error) bool {
	var de *net.DNSError
	return errors.As(err, &de) && de.IsNotFound
}

// ---- access ----

func (s *Server) mailDomainFor(w http.ResponseWriter, r *http.Request, id int64) (*MailDomain, bool) {
	d, err := scanMailDomain(s.db.QueryRow(`SELECT `+mailDomainCols+` FROM mail_domains d WHERE d.id = ?`, id))
	u := userFrom(r)
	if err != nil || (!u.IsAdmin() && (d.UserID == nil || *d.UserID != u.ID)) {
		apiError(w, 404, "not_found")
		return nil, false
	}
	return d, true
}

func pathID(r *http.Request, name string) int64 {
	id, _ := strconv.ParseInt(r.PathValue(name), 10, 64)
	return id
}

// ---- API ----

func (s *Server) handleMail(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	where, args := "", []any{}
	if !u.IsAdmin() {
		where, args = "WHERE d.user_id = ?", []any{u.ID}
	}
	rows, err := s.db.Query(`SELECT `+mailDomainCols+` FROM mail_domains d `+where+` ORDER BY d.name`, args...)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	doms := []*MailDomain{}
	for rows.Next() {
		d, err := scanMailDomain(rows)
		if err != nil {
			rows.Close()
			apiError(w, 500, "internal")
			return
		}
		doms = append(doms, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		apiError(w, 500, "internal")
		return
	}
	st := s.mailStatus(r.Context())
	set := s.mailSettings()
	out := map[string]any{
		"installed": st.Installed, "webmail": st.Webmail, "domains": doms, "hostname": set.Hostname, "apps_port": s.appsPort(),
	}
	owner := u.ID
	if u.IsAdmin() {
		owner = 0
	}
	out["issues"] = s.mailIssues(owner)
	if u.IsAdmin() {
		out["status"] = st
		out["watch"] = s.mailWatchState()
		out["settings"] = set.public()
		out["port25"] = s.port25()
		if !st.Installed {
			out["other_mta"], out["from"], out["email"] = otherMTA(), s.mailFrom(), u.Email
		}
		out["certificates"] = s.mailCertOptions(set.Hostname)
		dns := s.dnsSettings()
		out["ip4"], out["ip6"] = dns.IP4, dns.IP6
		out["ptr"] = s.reverseOf(r.Context(), dns.IP4)
	}
	writeJSON(w, 200, out)
}

// ptrCache keeps the answer for a couple of minutes: the mail page asks on
// every visit, and a resolver that does not answer held it for 5 s each time.
var ptrCache = struct {
	sync.Mutex
	m map[string]ptrAnswer
}{m: map[string]ptrAnswer{}}

type ptrAnswer struct {
	name string
	at   time.Time
}

const ptrFor = 2 * time.Minute

func (s *Server) reverseOf(ctx context.Context, ip string) string {
	if ip == "" {
		return ""
	}
	ptrCache.Lock()
	a, ok := ptrCache.m[ip]
	ptrCache.Unlock()
	if ok && time.Since(a.at) < ptrFor {
		return a.name
	}
	lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	names, err := lookupPTR(lctx, s.cfg.DNSResolvers[0], ip)
	name := ""
	if err == nil && len(names) > 0 {
		name = strings.TrimSuffix(names[0], ".")
	}
	// A page closed meanwhile says nothing of the resolver.
	if ctx.Err() == nil {
		ptrCache.Lock()
		if len(ptrCache.m) > 64 {
			clear(ptrCache.m)
		}
		ptrCache.m[ip] = ptrAnswer{name, time.Now()}
		ptrCache.Unlock()
	}
	return name
}

// lookupPTR asks the DNS server srv for the PTR of ip, as mail servers
// elsewhere see it. Not net.Resolver: it answers from /etc/hosts first,
// where hosting providers put a name of their own for the server's address.
func lookupPTR(ctx context.Context, srv, ip string) ([]string, error) {
	arpa, err := dnsmessage.NewName(reverseName(ip))
	if err != nil {
		return nil, err
	}
	id := uint16(time.Now().UnixNano())
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: id, RecursionDesired: true})
	b.EnableCompression()
	if err := b.StartQuestions(); err != nil {
		return nil, err
	}
	if err := b.Question(dnsmessage.Question{Name: arpa, Type: dnsmessage.TypePTR, Class: dnsmessage.ClassINET}); err != nil {
		return nil, err
	}
	q, err := b.Finish()
	if err != nil {
		return nil, err
	}
	d := net.Dialer{Timeout: 4 * time.Second}
	c, err := d.DialContext(ctx, "udp", srv)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(dl)
	}
	if _, err := c.Write(q); err != nil {
		return nil, err
	}
	buf := make([]byte, 1232)
	for {
		n, err := c.Read(buf)
		if err != nil {
			return nil, err
		}
		var p dnsmessage.Parser
		h, err := p.Start(buf[:n])
		if err != nil || h.ID != id || !h.Response {
			continue // not the answer to this question
		}
		if err := p.SkipAllQuestions(); err != nil {
			return nil, err
		}
		var names []string
		for {
			ah, err := p.AnswerHeader()
			if err != nil {
				break
			}
			if ah.Type != dnsmessage.TypePTR {
				if err := p.SkipAnswer(); err != nil {
					break
				}
				continue
			}
			r, err := p.PTRResource()
			if err != nil {
				break
			}
			names = append(names, r.PTR.String())
		}
		return names, nil
	}
}

// reverseName is the in-addr.arpa or ip6.arpa name of ip.
func reverseName(ip string) string {
	a := net.ParseIP(ip)
	if a == nil {
		return ""
	}
	if v4 := a.To4(); v4 != nil {
		return fmt.Sprintf("%d.%d.%d.%d.in-addr.arpa.", v4[3], v4[2], v4[1], v4[0])
	}
	const hex = "0123456789abcdef"
	var sb strings.Builder
	for i := len(a) - 1; i >= 0; i-- {
		sb.WriteByte(hex[a[i]&0xf])
		sb.WriteByte('.')
		sb.WriteByte(hex[a[i]>>4])
		sb.WriteByte('.')
	}
	return sb.String() + "ip6.arpa."
}

type mailCertOption struct {
	SiteID int64    `json:"site_id"`
	Domain string   `json:"domain"`
	Names  []string `json:"names"`
	Covers bool     `json:"covers"` // valid for the mail host name
	// Addable: a Let's Encrypt certificate of the mail host's parent domain;
	// choosing it adds the mail host name to it.
	Addable bool  `json:"addable"`
	Expires int64 `json:"expires"`
}

// mailHostOf is the mail host name when it lives under the site's domain
// (mail.example.com for example.com): the site's certificate may carry it.
func (s *Server) mailHostOf(domain string) string {
	h := s.mailSettings().Hostname
	if h != "" && strings.HasSuffix(h, "."+domain) {
		return h
	}
	return ""
}

func (s *Server) mailCertOptions(host string) []mailCertOption {
	rows, err := s.db.Query(`SELECT s.id, s.domain, c.cert_names, c.not_after, c.kind FROM certificates c JOIN sites s ON s.id = c.site_id WHERE c.not_after > 0 ORDER BY s.domain`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	list := []mailCertOption{}
	for rows.Next() {
		var o mailCertOption
		var names, kind string
		if rows.Scan(&o.SiteID, &o.Domain, &names, &o.Expires, &kind) != nil {
			continue
		}
		_ = json.Unmarshal([]byte(names), &o.Names)
		for _, n := range o.Names {
			if n == host || (strings.HasPrefix(n, "*.") && strings.Count(host, ".") > 0 && host[strings.Index(host, "."):] == n[1:]) {
				o.Covers = true
			}
		}
		o.Addable = !o.Covers && kind == "letsencrypt" && strings.HasSuffix(host, "."+o.Domain)
		list = append(list, o)
	}
	return list
}

// addMailHostToCert reissues a site's Let's Encrypt certificate with the
// mail host name added, so mail can use it.
func (s *Server) addMailHostToCert(siteID int64, host string, u *User) error {
	var raw, domain string
	if err := s.db.QueryRow(`SELECT c.names, s.domain FROM certificates c JOIN sites s ON s.id = c.site_id WHERE c.site_id = ? AND c.kind = 'letsencrypt'`, siteID).Scan(&raw, &domain); err != nil {
		return err
	}
	var names []string
	_ = json.Unmarshal([]byte(raw), &names)
	if slices.Contains(names, host) {
		return nil
	}
	b, _ := json.Marshal(append(names, host))
	return s.changeAndQueue("ssl.issue", &siteID, u, domain, nil, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE certificates SET names = ?, status = 'pending', error = '', order_url = '', dns_records = '[]', updated_at = unixepoch() WHERE site_id = ?`,
			string(b), siteID)
		return err
	})
}

func (s *Server) handleMailInstall(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Hostname string `json:"hostname"`
		Webmail  bool   `json:"webmail"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.Hostname = normDomain(in.Hostname)
	if !agent.ValidDomain(in.Hostname) {
		apiError(w, 400, "invalid_domain")
		return
	}
	set := s.mailSettings()
	set.Hostname = in.Hostname
	if err := s.setSetting("mail", set); err != nil {
		apiError(w, 500, "internal")
		return
	}
	u := userFrom(r)
	id, _ := s.enqueue("mail.install", nil, u, in.Hostname, agent.MailInstallParams{Hostname: in.Hostname, Webmail: in.Webmail})
	s.audit(r, u, "mail.install", in.Hostname, true, "")
	writeJSON(w, 202, map[string]int64{"task_id": id})
}

func (s *Server) handleWebmailInstall(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	id, _ := s.enqueue("mail.webmail", nil, u, "Roundcube", nil)
	s.audit(r, u, "mail.webmail_install", "", true, "")
	writeJSON(w, 202, map[string]int64{"task_id": id})
}

func (s *Server) handleMailSettings(w http.ResponseWriter, r *http.Request) {
	var in MailSettings
	if !readJSON(w, r, &in) {
		return
	}
	in.Hostname = normDomain(in.Hostname)
	if !agent.ValidDomain(in.Hostname) {
		apiError(w, 400, "invalid_domain")
		return
	}
	if in.MaxSizeMB < 1 || in.MaxSizeMB > 200 {
		apiError(w, 400, "bad_request", "max_size_mb")
		return
	}
	relay, err := s.readRelay(in.Relay)
	if err != nil {
		apiError(w, 400, "invalid_relay", err.Error())
		return
	}
	in.Relay, in.From = relay, ""
	if relay != nil {
		in.From = s.mailSettings().From
	}
	if in.CertSiteID != 0 {
		var n int
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM certificates WHERE site_id = ? AND not_after > 0`, in.CertSiteID).Scan(&n)
		if n == 0 {
			apiError(w, 400, "bad_request", "cert_site_id")
			return
		}
	}
	addHost := false
	if in.CertSiteID != 0 {
		for _, o := range s.mailCertOptions(in.Hostname) {
			if o.SiteID == in.CertSiteID && !o.Covers {
				if !o.Addable {
					apiError(w, 400, "bad_request", "cert_site_id")
					return
				}
				addHost = true
			}
		}
	}
	b, err := json.Marshal(in)
	if err == nil {
		_, err = s.mailExec(userFrom(r), nil, "INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", "mail", string(b))
	}
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	u := userFrom(r)
	if addHost {
		// Mail switches to it once the reissued certificate is installed.
		if err := s.addMailHostToCert(in.CertSiteID, in.Hostname, u); err != nil {
			apiError(w, 500, "internal")
			return
		}
	}
	s.mailRelayChanged(r.Context())
	detail := ""
	if in.Relay != nil {
		detail = "relay " + in.Relay.Host
	}
	s.audit(r, u, "mail.settings", in.Hostname, true, detail)
	writeJSON(w, 200, in.public())
}

func (s *Server) handleMailDomainCreate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name   string `json:"name"`
		UserID int64  `json:"user_id"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.Name = normDomain(in.Name)
	if !agent.ValidMailDomain(in.Name) {
		apiError(w, 400, "invalid_domain")
		return
	}
	if err := s.checkLimit(userFrom(r), "mail_domains"); err != nil {
		limitError(w, err)
		return
	}
	if !s.mailStatus(r.Context()).Installed {
		apiError(w, 409, "mail_not_installed")
		return
	}
	u := userFrom(r)
	var owner any
	if u.IsAdmin() {
		if in.UserID > 0 {
			owner = in.UserID
		}
	} else {
		var n int
		_ = s.db.QueryRow(`SELECT COUNT(*)`+siteFrom+`WHERE u.panel_user_id = ? AND (s.domain = ?2 OR s.domain LIKE '%.' || ?2
			OR s.id IN (SELECT site_id FROM site_aliases WHERE name = ?2))`, u.ID, in.Name).Scan(&n)
		if n == 0 || !s.domainFree(u, in.Name) {
			apiError(w, 403, "domain_not_yours")
			return
		}
		owner = u.ID
	}
	if s.mailPurgePending(in.Name, "") {
		apiError(w, 409, "mail_purge_pending")
		return
	}
	res, err := s.mailExec(u, nil, `INSERT INTO mail_domains (name, user_id) VALUES (?, ?)`, in.Name, owner)
	if err != nil {
		apiError(w, 409, "mail_domain_exists")
		return
	}
	id, _ := res.LastInsertId()
	s.audit(r, u, "mail.domain_create", in.Name, true, "")
	writeJSON(w, 201, map[string]int64{"id": id})
}

func (s *Server) handleMailDomain(w http.ResponseWriter, r *http.Request) {
	d, ok := s.mailDomainFor(w, r, pathID(r, "id"))
	if !ok {
		return
	}
	boxes, err := mailBoxes(s.db, d.ID, d.Name)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	aliases, err := mailAliases(s.db, d.ID, d.Name)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	var usage map[string]int64
	_ = s.agent.Call(r.Context(), "mail.usage", nil, &usage)
	for _, b := range boxes {
		b.UsedBytes = usage[b.Address]
	}
	_, zone, _, inZone := s.zoneOf(d.Name)
	writeJSON(w, 200, map[string]any{
		"domain":    d,
		"boxes":     boxes,
		"aliases":   aliases,
		"zone":      map[bool]string{true: zone, false: ""}[inZone],
		"hostname":  s.mailSettings().Hostname,
		"relay":     relayHost(s.mailSettings().Relay),
		"webmail":   s.mailStatus(r.Context()).Webmail,
		"apps_port": s.appsPort(),
	})
}

func (s *Server) handleMailDomainDNS(w http.ResponseWriter, r *http.Request) {
	d, ok := s.mailDomainFor(w, r, pathID(r, "id"))
	if !ok {
		return
	}
	if r.Method == http.MethodPost {
		n := s.addMailRecords(d.ID, userFrom(r))
		s.audit(r, userFrom(r), "mail.dns_add", d.Name, true, strconv.Itoa(n))
		writeJSON(w, 200, map[string]int{"added": n})
		return
	}
	writeJSON(w, 200, s.checkMailRecords(r.Context(), d))
}

func (s *Server) handleMailDomainUpdate(w http.ResponseWriter, r *http.Request) {
	d, ok := s.mailDomainFor(w, r, pathID(r, "id"))
	if !ok {
		return
	}
	var in struct {
		CatchAll string `json:"catch_all"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.CatchAll = strings.ToLower(strings.TrimSpace(in.CatchAll))
	if in.CatchAll != "" && !agent.ValidMailAddress(in.CatchAll) {
		apiError(w, 400, "invalid_address", in.CatchAll)
		return
	}
	if _, err := s.mailExec(userFrom(r), nil, `UPDATE mail_domains SET catch_all = ? WHERE id = ?`, in.CatchAll, d.ID); err != nil {
		apiError(w, 500, "internal")
		return
	}
	u := userFrom(r)
	s.audit(r, u, "mail.domain_update", d.Name, true, "catch-all "+in.CatchAll)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleMailDomainDelete(w http.ResponseWriter, r *http.Request) {
	d, ok := s.mailDomainFor(w, r, pathID(r, "id"))
	if !ok {
		return
	}
	u := userFrom(r)
	var purge *agent.MailPurgeParams
	if r.URL.Query().Get("purge") == "1" {
		purge = &agent.MailPurgeParams{Domain: d.Name}
	}
	if _, err := s.mailExec(u, purge, "DELETE FROM mail_domains WHERE id=?", d.ID); err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, u, "mail.domain_delete", d.Name, true, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

type mailBoxInput struct {
	Local        string   `json:"local"`
	Password     string   `json:"password"`
	QuotaMB      int      `json:"quota_mb"`
	Enabled      bool     `json:"enabled"`
	Forward      []string `json:"forward"`
	KeepCopy     bool     `json:"keep_copy"`
	RelayForward bool     `json:"relay_forward"`
	AutoSubject  string   `json:"auto_subject"`
	AutoBody     string   `json:"auto_body"`
	Note         string   `json:"note"`
}

func cleanAddresses(list []string) ([]string, string) {
	out := []string{}
	for _, a := range list {
		a = strings.ToLower(strings.TrimSpace(a))
		if a == "" {
			continue
		}
		if !agent.ValidMailAddress(a) {
			return nil, a
		}
		if !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out, ""
}

func (s *Server) checkMailBox(w http.ResponseWriter, in *mailBoxInput, existingID int64) bool {
	create := existingID == 0
	in.Local = strings.ToLower(strings.TrimSpace(in.Local))
	if create && !agent.ValidMailLocal(in.Local) {
		apiError(w, 400, "invalid_mail_local")
		return false
	}
	if (create || in.Password != "") && len(in.Password) < 8 {
		apiError(w, 400, "weak_password")
		return false
	}
	if in.QuotaMB < 0 || in.QuotaMB > 1<<20 {
		apiError(w, 400, "bad_request", "quota_mb")
		return false
	}
	var bad string
	if in.Forward, bad = cleanAddresses(in.Forward); bad != "" {
		apiError(w, 400, "invalid_address", bad)
		return false
	}
	if len(in.Forward) == 0 {
		in.RelayForward = false
	}
	if in.RelayForward && s.mailSettings().Relay == nil {
		var alreadyEnabled bool
		_ = s.db.QueryRow("SELECT relay_forward FROM mail_boxes WHERE id = ?", existingID).Scan(&alreadyEnabled)
		if !alreadyEnabled {
			apiError(w, 400, "mail_forward_relay_required")
			return false
		}
	}
	in.AutoSubject = strings.TrimSpace(strings.NewReplacer("\r", " ", "\n", " ").Replace(in.AutoSubject))
	if len(in.AutoSubject) > 200 || len(in.AutoBody) > 8000 || len(in.Note) > 500 {
		apiError(w, 400, "bad_request", "too long")
		return false
	}
	if in.AutoBody != "" && in.AutoSubject == "" {
		in.AutoSubject = "Auto-reply"
	}
	return true
}

func (s *Server) localTaken(domainID int64, local string, exceptBox, exceptAlias int64) bool {
	var n int
	_ = s.db.QueryRow(`SELECT (SELECT COUNT(*) FROM mail_boxes WHERE domain_id = ?1 AND local = ?2 AND id <> ?3) +
		(SELECT COUNT(*) FROM mail_aliases WHERE domain_id = ?1 AND local = ?2 AND id <> ?4)`, domainID, local, exceptBox, exceptAlias).Scan(&n)
	return n > 0
}

func (s *Server) handleMailBoxCreate(w http.ResponseWriter, r *http.Request) {
	d, ok := s.mailDomainFor(w, r, pathID(r, "id"))
	if !ok {
		return
	}
	var in mailBoxInput
	if !readJSON(w, r, &in) || !s.checkMailBox(w, &in, 0) {
		return
	}
	if err := s.checkLimit(userFrom(r), "mailboxes"); err != nil {
		limitError(w, err)
		return
	}
	if s.localTaken(d.ID, in.Local, 0, 0) {
		apiError(w, 409, "mail_address_taken")
		return
	}
	if s.mailPurgePending(d.Name, in.Local) {
		apiError(w, 409, "mail_purge_pending")
		return
	}
	res, err := s.mailExec(userFrom(r), nil, `INSERT INTO mail_boxes (domain_id, local, password_hash, quota_mb, enabled, forward, keep_copy, relay_forward, auto_subject, auto_body, note)
		VALUES (?,?,?,?,?,?,?,?,?,?,?)`, d.ID, in.Local, auth.SHA512Crypt(in.Password), in.QuotaMB, in.Enabled,
		strings.Join(in.Forward, ","), in.KeepCopy, in.RelayForward, in.AutoSubject, in.AutoBody, in.Note)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	id, _ := res.LastInsertId()
	u := userFrom(r)
	s.audit(r, u, "mail.box_create", in.Local+"@"+d.Name, true, "")
	writeJSON(w, 201, map[string]int64{"id": id})
}

func (s *Server) boxFor(w http.ResponseWriter, r *http.Request) (*MailDomain, int64, string, bool) {
	var domainID int64
	var local string
	bid := pathID(r, "bid")
	if s.db.QueryRow(`SELECT domain_id, local FROM mail_boxes WHERE id = ?`, bid).Scan(&domainID, &local) != nil {
		apiError(w, 404, "not_found")
		return nil, 0, "", false
	}
	d, ok := s.mailDomainFor(w, r, domainID)
	return d, bid, local, ok
}

func (s *Server) handleMailBoxUpdate(w http.ResponseWriter, r *http.Request) {
	d, bid, local, ok := s.boxFor(w, r)
	if !ok {
		return
	}
	// What the request does not name stays as it is: a new password alone must
	// not turn the mailbox off.
	var in mailBoxInput
	var forward string
	if s.db.QueryRow(`SELECT quota_mb, enabled, forward, keep_copy, relay_forward, auto_subject, auto_body, note FROM mail_boxes WHERE id = ?`, bid).
		Scan(&in.QuotaMB, &in.Enabled, &forward, &in.KeepCopy, &in.RelayForward, &in.AutoSubject, &in.AutoBody, &in.Note) != nil {
		apiError(w, 404, "not_found")
		return
	}
	in.Forward = strings.FieldsFunc(forward, func(c rune) bool { return c == ',' })
	if !readJSON(w, r, &in) || !s.checkMailBox(w, &in, bid) {
		return
	}
	hash := ""
	if in.Password != "" {
		hash = auth.SHA512Crypt(in.Password)
	}
	_, err := s.mailExec(userFrom(r), nil, `UPDATE mail_boxes SET forward_paused=CASE WHEN forward<>?1 OR relay_forward<>?2 THEN 0 ELSE forward_paused END, quota_mb=?3, enabled=?4, forward=?1, keep_copy=?5, relay_forward=?2, auto_subject=?6, auto_body=?7, note=?8, password_hash=COALESCE(NULLIF(?9,''),password_hash) WHERE id=?10`,
		strings.Join(in.Forward, ","), in.RelayForward, in.QuotaMB, in.Enabled, in.KeepCopy, in.AutoSubject, in.AutoBody, in.Note, hash, bid)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	u := userFrom(r)
	det := ""
	if in.Password != "" {
		det = "password changed"
	}
	s.audit(r, u, "mail.box_update", local+"@"+d.Name, true, det)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleMailBoxDelete(w http.ResponseWriter, r *http.Request) {
	d, bid, local, ok := s.boxFor(w, r)
	if !ok {
		return
	}
	u := userFrom(r)
	var purge *agent.MailPurgeParams
	if r.URL.Query().Get("purge") == "1" {
		purge = &agent.MailPurgeParams{Domain: d.Name, Local: local}
	}
	if _, err := s.mailExec(u, purge, "DELETE FROM mail_boxes WHERE id=?", bid); err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, u, "mail.box_delete", local+"@"+d.Name, true, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleMailAliasSave(w http.ResponseWriter, r *http.Request) {
	var d *MailDomain
	var aid int64
	var ok bool
	if r.PathValue("aid") != "" {
		aid = pathID(r, "aid")
		var domainID int64
		if s.db.QueryRow(`SELECT domain_id FROM mail_aliases WHERE id = ?`, aid).Scan(&domainID) != nil {
			apiError(w, 404, "not_found")
			return
		}
		d, ok = s.mailDomainFor(w, r, domainID)
	} else {
		d, ok = s.mailDomainFor(w, r, pathID(r, "id"))
	}
	if !ok {
		return
	}
	var in struct {
		Local   string   `json:"local"`
		Targets []string `json:"targets"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.Local = strings.ToLower(strings.TrimSpace(in.Local))
	if !agent.ValidMailLocal(in.Local) {
		apiError(w, 400, "invalid_mail_local")
		return
	}
	targets, bad := cleanAddresses(in.Targets)
	if bad != "" || len(targets) == 0 {
		apiError(w, 400, "invalid_address", bad)
		return
	}
	if s.localTaken(d.ID, in.Local, 0, aid) {
		apiError(w, 409, "mail_address_taken")
		return
	}
	var err error
	if aid == 0 {
		_, err = s.mailExec(userFrom(r), nil, `INSERT INTO mail_aliases (domain_id, local, targets) VALUES (?,?,?)`, d.ID, in.Local, strings.Join(targets, ","))
	} else {
		_, err = s.mailExec(userFrom(r), nil, `UPDATE mail_aliases SET local = ?, targets = ? WHERE id = ?`, in.Local, strings.Join(targets, ","), aid)
	}
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	u := userFrom(r)
	s.audit(r, u, "mail.alias_save", in.Local+"@"+d.Name, true, strings.Join(targets, ", "))
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleMailAliasDelete(w http.ResponseWriter, r *http.Request) {
	aid := pathID(r, "aid")
	var domainID int64
	var local string
	if s.db.QueryRow(`SELECT domain_id, local FROM mail_aliases WHERE id = ?`, aid).Scan(&domainID, &local) != nil {
		apiError(w, 404, "not_found")
		return
	}
	d, ok := s.mailDomainFor(w, r, domainID)
	if !ok {
		return
	}
	if _, err := s.mailExec(userFrom(r), nil, `DELETE FROM mail_aliases WHERE id = ?`, aid); err != nil {
		apiError(w, 500, "internal")
		return
	}
	u := userFrom(r)
	s.audit(r, u, "mail.alias_delete", local+"@"+d.Name, true, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleMailQueue(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		var in agent.MailQueueActionParams
		if !readJSON(w, r, &in) {
			return
		}
		err := s.agent.Call(r.Context(), "mail.queue_action", in, nil)
		s.audit(r, userFrom(r), "mail.queue_"+in.Action, in.ID, err == nil, "")
		if err != nil {
			apiError(w, 502, "agent_error", err.Error())
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	var list []agent.MailQueueItem
	if err := s.agent.Call(r.Context(), "mail.queue", nil, &list); err != nil {
		apiError(w, 502, "agent_error", err.Error())
		return
	}
	writeJSON(w, 200, list)
}

var port25Cache struct {
	sync.Mutex
	ok      *bool
	at      time.Time
	running bool
}

// port25 says whether outgoing port 25 is open (nil: not known yet). The
// check runs in the background at most hourly, so the page never waits.
func (s *Server) port25() *bool {
	port25Cache.Lock()
	defer port25Cache.Unlock()
	if !port25Cache.running && time.Since(port25Cache.at) > time.Hour {
		port25Cache.running = true
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
			defer cancel()
			var ok bool
			err := s.agent.CallTimeout(ctx, 30*time.Second, "mail.port25", nil, &ok)
			port25Cache.Lock()
			defer port25Cache.Unlock()
			port25Cache.running, port25Cache.at = false, time.Now()
			if err == nil {
				port25Cache.ok = &ok
			}
		}()
	}
	return port25Cache.ok
}

func relayHost(r *agent.MailRelay) string {
	if r == nil {
		return ""
	}
	return r.Host
}

// mailPurgePending: stored mail of the domain (or of one address in it) is
// still waiting to be deleted, so the name cannot be taken again yet.
func (s *Server) mailPurgePending(domain, local string) bool {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM tasks WHERE kind = 'mail.purge' AND status IN ('queued', 'running')
		AND (target = ?1 OR (?2 != '' AND target = ?2 || '@' || ?1) OR (?2 = '' AND target LIKE '%@' || ?1))`, domain, local).Scan(&n)
	return n > 0
}
