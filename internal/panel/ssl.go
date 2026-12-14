package panel

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"sova/internal/agent"
)

// Cert is a site's certificate as the API shows it.
type Cert struct {
	SiteID     int64       `json:"site_id"`
	Domain     string      `json:"domain,omitempty"`
	Kind       string      `json:"kind"`
	Challenge  string      `json:"challenge"`
	Names      []string    `json:"names"`
	Status     string      `json:"status"`
	Error      string      `json:"error"`
	Issuer     string      `json:"issuer"`
	CertNames  []string    `json:"cert_names"`
	NotBefore  int64       `json:"not_before"`
	NotAfter   int64       `json:"not_after"`
	AutoRenew  bool        `json:"auto_renew"`
	DNSRecords []dnsRecord `json:"dns_records"`
	UpdatedAt  int64       `json:"updated_at"`
	orderURL   string
}

const certCols = `c.site_id, s.domain, c.kind, c.challenge, c.names, c.status, c.error, c.issuer, c.cert_names, c.not_before, c.not_after,
	c.auto_renew, c.dns_records, c.updated_at, c.order_url`

func scanCert(row interface{ Scan(...any) error }) (*Cert, error) {
	var c Cert
	var names, certNames, records string
	err := row.Scan(&c.SiteID, &c.Domain, &c.Kind, &c.Challenge, &names, &c.Status, &c.Error, &c.Issuer, &certNames, &c.NotBefore, &c.NotAfter,
		&c.AutoRenew, &records, &c.UpdatedAt, &c.orderURL)
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(names), &c.Names)
	_ = json.Unmarshal([]byte(certNames), &c.CertNames)
	_ = json.Unmarshal([]byte(records), &c.DNSRecords)
	if c.Names == nil {
		c.Names = []string{}
	}
	if c.CertNames == nil {
		c.CertNames = []string{}
	}
	if c.DNSRecords == nil {
		c.DNSRecords = []dnsRecord{}
	}
	return &c, nil
}

func (s *Server) loadCert(siteID int64) (*Cert, error) {
	return scanCert(s.db.QueryRow(`SELECT `+certCols+` FROM certificates c JOIN sites s ON s.id = c.site_id WHERE c.site_id = ?`, siteID))
}

// siteNames are the host names a site answers to, main name first.
func siteNames(x *Site) []string {
	names := []string{x.Domain}
	if x.WWW != "none" {
		names = append(names, "www."+x.Domain)
	}
	return append(names, x.Aliases...)
}

// certNames are the names a site's certificate may carry: its own, and for
// an administrator the mail host name under its domain.
func (s *Server) certNames(r *http.Request, x *Site) []string {
	names := siteNames(x)
	if h := s.mailHostOf(x.Domain); h != "" && userFrom(r).IsAdmin() && !slices.Contains(names, h) {
		names = append(names, h)
	}
	return names
}

func (s *Server) handleSiteSSL(w http.ResponseWriter, r *http.Request) {
	x, ok := s.siteFor(w, r)
	if !ok {
		return
	}
	c, err := s.loadCert(x.ID)
	if errors.Is(err, sql.ErrNoRows) {
		c = nil
	} else if err != nil {
		apiError(w, 500, "internal")
		return
	}
	writeJSON(w, 200, map[string]any{
		"certificate": c,
		"names":       s.certNames(r, x),
		"force_https": x.ForceHTTPS,
		"hsts":        x.HSTS,
		// DNS-01 runs by itself when this server's DNS serves the domain.
		"dns_local": s.allLocal(r.Context(), []string{x.Domain}),
	})
}

func (s *Server) siteBusy(siteID int64) bool {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM tasks WHERE site_id = ? AND status IN ('queued', 'running') AND kind LIKE 'ssl.%'`, siteID).Scan(&n)
	return n > 0
}

func (s *Server) handleSSLLetsEncrypt(w http.ResponseWriter, r *http.Request) {
	x, ok := s.siteFor(w, r)
	if !ok {
		return
	}
	var in struct {
		Names     []string `json:"names"`
		Challenge string   `json:"challenge"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if x.Status == "deleting" || s.siteBusy(x.ID) {
		apiError(w, 409, "site_busy")
		return
	}
	if in.Challenge != "http" && in.Challenge != "dns" {
		apiError(w, 400, "bad_request")
		return
	}
	own := s.certNames(r, x)
	var names []string
	for _, n := range in.Names {
		n = strings.ToLower(strings.TrimSpace(n))
		base := strings.TrimPrefix(n, "*.")
		if !agent.ValidCertName(n) || !slices.Contains(own, base) {
			apiError(w, 400, "invalid_cert_name", n)
			return
		}
		if strings.HasPrefix(n, "*.") && in.Challenge != "dns" {
			apiError(w, 400, "wildcard_needs_dns")
			return
		}
		if !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		apiError(w, 400, "invalid_cert_name", "")
		return
	}
	b, _ := json.Marshal(names)
	u := userFrom(r)
	if err := s.changeAndQueue("ssl.issue", &x.ID, u, x.Domain, nil, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO certificates (site_id, kind, challenge, names, status) VALUES (?, 'letsencrypt', ?, ?, 'pending')
		ON CONFLICT(site_id) DO UPDATE SET challenge = excluded.challenge, names = excluded.names, status = 'pending', error = '',
		order_url = '', dns_records = '[]', auto_renew = 1, updated_at = unixepoch()`, x.ID, in.Challenge, string(b))
		return err
	}); err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, u, "ssl.issue", x.Domain, true, strings.Join(names, " "))
	writeJSON(w, 202, map[string]bool{"ok": true})
}

func (s *Server) handleSSLDNSContinue(w http.ResponseWriter, r *http.Request) {
	x, ok := s.siteFor(w, r)
	if !ok {
		return
	}
	if s.siteBusy(x.ID) {
		apiError(w, 409, "site_busy")
		return
	}
	if _, err := s.enqueue("ssl.dns_continue", &x.ID, userFrom(r), x.Domain, nil); err != nil {
		apiError(w, 500, "internal")
		return
	}
	writeJSON(w, 202, map[string]bool{"ok": true})
}

func (s *Server) handleSSLCustom(w http.ResponseWriter, r *http.Request) {
	x, ok := s.siteFor(w, r)
	if !ok {
		return
	}
	var in struct {
		Cert string `json:"cert"`
		Key  string `json:"key"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if x.Status == "deleting" || s.siteBusy(x.ID) {
		apiError(w, 409, "site_busy")
		return
	}
	if strings.TrimSpace(in.Key) == "" || strings.TrimSpace(in.Cert) == "" {
		apiError(w, 400, "cert_invalid", "certificate and private key are both required")
		return
	}
	// The agent checks the pair before anything is recorded.
	var info agent.CertInfo
	if err := s.agent.Call(r.Context(), "ssl.install", agent.SSLInstallParams{SiteID: x.ID, Cert: in.Cert, Key: in.Key, Domain: x.Domain}, &info); err != nil {
		apiError(w, 400, "cert_invalid", strings.TrimPrefix(err.Error(), "agent: "))
		return
	}
	names, _ := json.Marshal(info.Names)
	u := userFrom(r)
	if err := s.changeAndQueue("site.apply", &x.ID, u, x.Domain, nil, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO certificates (site_id, kind, challenge, names, status, issuer, cert_names, not_before, not_after, auto_renew)
		VALUES (?, 'custom', '', ?, 'active', ?, ?, ?, ?, 0)
		ON CONFLICT(site_id) DO UPDATE SET kind = 'custom', challenge = '', names = excluded.names, status = 'active', error = '',
		issuer = excluded.issuer, cert_names = excluded.cert_names, not_before = excluded.not_before, not_after = excluded.not_after,
		auto_renew = 0, order_url = '', dns_records = '[]', failures = 0, updated_at = unixepoch()`,
			x.ID, string(names), info.Issuer, string(names), info.NotBefore, info.NotAfter)
		if err != nil {
			return err
		}
		_, err = tx.Exec("UPDATE sites SET status='pending' WHERE id=?", x.ID)
		return err
	}); err != nil {
		apiError(w, 500, "internal")
		return
	}
	if s.mailSettings().CertSiteID == x.ID {
		if err := s.mailChange(u, nil, nil); err != nil {
			apiError(w, 500, "internal")
			return
		}
	}
	s.audit(r, u, "ssl.custom", x.Domain, true, info.Issuer)
	writeJSON(w, 200, info)
}

func (s *Server) handleSSLOptions(w http.ResponseWriter, r *http.Request) {
	x, ok := s.siteFor(w, r)
	if !ok {
		return
	}
	var in struct {
		ForceHTTPS *bool `json:"force_https"`
		HSTS       *bool `json:"hsts"`
		AutoRenew  *bool `json:"auto_renew"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.ForceHTTPS != nil {
		x.ForceHTTPS = *in.ForceHTTPS
	}
	if in.HSTS != nil {
		x.HSTS = *in.HSTS
	}
	apply := in.ForceHTTPS != nil || in.HSTS != nil
	err := s.inTx(func(tx *sql.Tx) error {
		if in.AutoRenew != nil {
			if _, err := tx.Exec("UPDATE certificates SET auto_renew=? WHERE site_id=? AND kind='letsencrypt'", *in.AutoRenew, x.ID); err != nil {
				return err
			}
		}
		if !apply {
			return nil
		}
		if _, err := tx.Exec("UPDATE sites SET force_https=?,hsts=?,status='pending',updated_at=unixepoch() WHERE id=?", x.ForceHTTPS, x.HSTS, x.ID); err != nil {
			return err
		}
		_, err := enqueueTx(tx, "site.apply", &x.ID, userFrom(r), x.Domain, nil)
		return err
	})
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	if apply {
		s.wakeFor("site.apply")
	}
	s.audit(r, userFrom(r), "ssl.options", x.Domain, true, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleSSLDelete(w http.ResponseWriter, r *http.Request) {
	x, ok := s.siteFor(w, r)
	if !ok {
		return
	}
	if s.siteBusy(x.ID) {
		apiError(w, 409, "site_busy")
		return
	}
	u := userFrom(r)
	if r.URL.Query().Get("request") == "1" {
		// Drop a waiting DNS-01 order only; an installed certificate stays.
		_, _ = s.db.Exec(`DELETE FROM certificates WHERE site_id = ? AND not_after = 0`, x.ID)
		_, _ = s.db.Exec(`UPDATE certificates SET status = 'active', error = '', order_url = '', dns_records = '[]', updated_at = unixepoch()
			WHERE site_id = ? AND status IN ('awaiting_dns', 'error')`, x.ID)
		writeJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	if _, err := s.enqueue("ssl.remove", &x.ID, u, x.Domain, nil); err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, u, "ssl.remove", x.Domain, true, "")
	writeJSON(w, 202, map[string]bool{"ok": true})
}

// handleCertificates lists every site with its certificate state, for the SSL page.
func (s *Server) handleCertificates(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	where, args := "WHERE s.trashed = 0", []any{}
	if !u.IsAdmin() {
		where, args = "WHERE s.trashed = 0 AND u.panel_user_id = ?", []any{u.ID}
	}
	rows, err := s.db.Query(`SELECT s.id, s.domain, `+strings.ReplaceAll(certColsNullable, "\n", " ")+`
		FROM sites s JOIN sysusers u ON u.id = s.sysuser_id LEFT JOIN certificates c ON c.site_id = s.id `+where+` ORDER BY s.domain`, args...)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	defer rows.Close()
	type item struct {
		SiteID int64  `json:"site_id"`
		Domain string `json:"domain"`
		Cert   *Cert  `json:"certificate"`
	}
	list := []item{}
	for rows.Next() {
		var it item
		var kind, challenge, names, status, errText, issuer, certNames, records sql.NullString
		var nb, na, upd sql.NullInt64
		var auto sql.NullBool
		if rows.Scan(&it.SiteID, &it.Domain, &kind, &challenge, &names, &status, &errText, &issuer, &certNames, &nb, &na, &auto, &records, &upd) != nil {
			continue
		}
		if kind.Valid {
			c := &Cert{SiteID: it.SiteID, Kind: kind.String, Challenge: challenge.String, Status: status.String, Error: errText.String,
				Issuer: issuer.String, NotBefore: nb.Int64, NotAfter: na.Int64, AutoRenew: auto.Bool, UpdatedAt: upd.Int64}
			_ = json.Unmarshal([]byte(names.String), &c.Names)
			_ = json.Unmarshal([]byte(certNames.String), &c.CertNames)
			_ = json.Unmarshal([]byte(records.String), &c.DNSRecords)
			it.Cert = c
		}
		list = append(list, it)
	}
	writeJSON(w, 200, list)
}

const certColsNullable = `c.kind, c.challenge, c.names, c.status, c.error, c.issuer, c.cert_names, c.not_before, c.not_after,
	c.auto_renew, c.dns_records, c.updated_at`

// expiringCerts counts installed certificates that expire within d and
// will not renew by themselves, or whose renewal keeps failing.
func (s *Server) expiringCerts(d time.Duration) int {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM certificates WHERE not_after > 0 AND not_after < ? AND status <> 'removing'`,
		time.Now().Add(d).Unix()).Scan(&n)
	return n
}
