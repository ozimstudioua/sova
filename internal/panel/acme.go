package panel

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"golang.org/x/crypto/acme"

	"sova/internal/agent"
	"sova/internal/buildinfo"
)

const LetsEncrypt = "https://acme-v02.api.letsencrypt.org/directory"

// renewBefore: certificates are renewed this long before they expire.
const renewBefore = 30 * 24 * time.Hour

type dnsRecord struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// acmeClient returns a client with a registered account, creating one on
// first use. The account key is kept per CA directory in the settings table.
func (s *Server) acmeClient(ctx context.Context) (*acme.Client, error) {
	dir := s.cfg.ACMEDirectory
	httpc := &http.Client{Timeout: 60 * time.Second}
	if s.cfg.ACMECAFile != "" {
		pool, _ := x509.SystemCertPool()
		if pool == nil {
			pool = x509.NewCertPool()
		}
		b, err := os.ReadFile(s.cfg.ACMECAFile)
		if err != nil {
			return nil, err
		}
		pool.AppendCertsFromPEM(b)
		httpc.Transport = &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}, Proxy: http.ProxyFromEnvironment}
	}

	keyName := "acme.key:" + dir
	var keyPEM string
	err := s.db.QueryRow(`SELECT value FROM settings WHERE key = ?`, keyName).Scan(&keyPEM)
	var key *ecdsa.PrivateKey
	if errors.Is(err, sql.ErrNoRows) {
		if key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err != nil {
			return nil, err
		}
		der, _ := x509.MarshalECPrivateKey(key)
		keyPEM = string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}))
		if _, err := s.db.Exec(`INSERT INTO settings (key, value) VALUES (?, ?)`, keyName, keyPEM); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	} else {
		blk, _ := pem.Decode([]byte(keyPEM))
		if blk == nil {
			return nil, errors.New("damaged ACME account key")
		}
		if key, err = x509.ParseECPrivateKey(blk.Bytes); err != nil {
			return nil, err
		}
	}
	c := &acme.Client{Key: key, DirectoryURL: dir, HTTPClient: httpc, UserAgent: "sova/" + buildinfo.Version}
	if _, err := c.GetReg(ctx, ""); err != nil {
		if !errors.Is(err, acme.ErrNoAccount) {
			return nil, fmt.Errorf("certificate authority: %w", err)
		}
		if _, err := c.Register(ctx, &acme.Account{}, acme.AcceptTOS); err != nil && !errors.Is(err, acme.ErrAccountAlreadyExists) {
			return nil, fmt.Errorf("register with the certificate authority: %w", err)
		}
	}
	return c, nil
}

// ---- tasks ----

// taskSSLIssue gets a certificate. HTTP-01 runs to the end; DNS-01 stops after
// publishing the TXT records the owner must add, and ssl.dns_continue finishes it.
func (s *Server) taskSSLIssue(ctx context.Context, siteID int64, logf func(string, ...any)) error {
	c, err := s.loadCert(siteID)
	if err != nil {
		return err
	}
	_, _ = s.db.Exec(`UPDATE certificates SET status = 'pending', error = '', last_attempt = unixepoch(), updated_at = unixepoch() WHERE site_id = ?`, siteID)
	err = s.issue(ctx, siteID, c, logf)
	if err != nil {
		// A busy database is what fails most often here: the mark is tried
		// again, so the certificate is not left "being issued" for good.
		for i := 0; i < 5; i++ {
			if _, e := s.db.Exec(`UPDATE certificates SET status = 'error', error = ?, failures = failures + 1, updated_at = unixepoch() WHERE site_id = ?`, err.Error(), siteID); e == nil {
				break
			}
			time.Sleep(2 * time.Second)
		}
	}
	return err
}

// staleIssues: a certificate "being issued" with no task left to issue it
// (the task failed before it could say so, or the panel stopped) is an
// error to try again, not a wait without end. DNS-01 waiting for its
// records to be added is left alone.
func (s *Server) staleIssues() {
	_, _ = s.db.Exec(`UPDATE certificates SET status = 'error', error = 'the issue was interrupted: try again', updated_at = unixepoch()
		WHERE status = 'pending' AND updated_at < unixepoch() - 600 AND (challenge = 'http' OR dns_records = '[]')
		  AND NOT EXISTS (SELECT 1 FROM tasks t WHERE t.site_id = certificates.site_id AND t.status IN ('queued', 'running'))`)
}

func (s *Server) issue(ctx context.Context, siteID int64, c *Cert, logf func(string, ...any)) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	if c.Challenge == "http" {
		logf("checking that %s open on this server", strings.Join(c.Names, ", "))
		if err := s.precheckHTTP(ctx, c.Names); err != nil {
			return err
		}
	}
	client, err := s.acmeClient(ctx)
	if err != nil {
		return err
	}
	logf("ordering a certificate for %s", strings.Join(c.Names, ", "))
	order, err := client.AuthorizeOrder(ctx, acme.DomainIDs(c.Names...))
	if err != nil {
		return acmeErr(err)
	}

	if c.Challenge == "dns" && s.allLocal(ctx, c.Names) {
		return s.issueDNSLocal(ctx, client, siteID, c, order, logf)
	}
	if c.Challenge == "dns" {
		var records []dnsRecord
		for _, u := range order.AuthzURLs {
			z, err := client.GetAuthorization(ctx, u)
			if err != nil {
				return acmeErr(err)
			}
			if z.Status == acme.StatusValid {
				continue
			}
			ch := findChallenge(z, "dns-01")
			if ch == nil {
				return errors.New("the certificate authority offered no DNS check")
			}
			v, err := client.DNS01ChallengeRecord(ch.Token)
			if err != nil {
				return err
			}
			records = append(records, dnsRecord{Name: "_acme-challenge." + z.Identifier.Value, Value: v})
		}
		if len(records) > 0 {
			b, _ := json.Marshal(records)
			_, err := s.db.Exec(`UPDATE certificates SET status = 'awaiting_dns', order_url = ?, dns_records = ?, updated_at = unixepoch() WHERE site_id = ?`,
				order.URI, string(b), siteID)
			for _, r := range records {
				logf("add TXT record %s = %s", r.Name, r.Value)
			}
			return err
		}
		return s.finish(ctx, client, siteID, c, order, logf)
	}

	for _, u := range order.AuthzURLs {
		z, err := client.GetAuthorization(ctx, u)
		if err != nil {
			return acmeErr(err)
		}
		if z.Status == acme.StatusValid {
			continue
		}
		ch := findChallenge(z, "http-01")
		if ch == nil {
			return fmt.Errorf("%s: wildcard names need the DNS check", z.Identifier.Value)
		}
		resp, err := client.HTTP01ChallengeResponse(ch.Token)
		if err != nil {
			return err
		}
		if err := s.agent.Call(ctx, "acme.challenge", agent.ACMEChallengeParams{Token: ch.Token, Value: resp}, nil); err != nil {
			return err
		}
		logf("%s: waiting for the certificate authority to check", z.Identifier.Value)
		_, err = client.Accept(ctx, ch)
		if err == nil {
			_, err = client.WaitAuthorization(ctx, z.URI)
		}
		_ = s.agent.Call(context.Background(), "acme.challenge", agent.ACMEChallengeParams{Token: ch.Token}, nil)
		if err != nil {
			return acmeErr(err)
		}
	}
	return s.finish(ctx, client, siteID, c, order, logf)
}

func (s *Server) taskSSLDNSContinue(ctx context.Context, siteID int64, logf func(string, ...any)) error {
	c, err := s.loadCert(siteID)
	if err != nil {
		return err
	}
	if c.Status != "awaiting_dns" || c.orderURL == "" {
		return errors.New("no certificate order is waiting for DNS records")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()

	logf("looking up the TXT records")
	if err := s.checkTXT(ctx, c.DNSRecords); err != nil {
		_, _ = s.db.Exec(`UPDATE certificates SET error = ?, updated_at = unixepoch() WHERE site_id = ?`, err.Error(), siteID)
		return err
	}
	_, _ = s.db.Exec(`UPDATE certificates SET status = 'pending', error = '', last_attempt = unixepoch() WHERE site_id = ?`, siteID)
	fail := func(err error) error {
		_, _ = s.db.Exec(`UPDATE certificates SET status = 'error', error = ?, failures = failures + 1, order_url = '', dns_records = '[]', updated_at = unixepoch() WHERE site_id = ?`, err.Error(), siteID)
		return err
	}
	client, err := s.acmeClient(ctx)
	if err != nil {
		return fail(err)
	}
	order, err := client.GetOrder(ctx, c.orderURL)
	if err != nil {
		return fail(acmeErr(err))
	}
	order.URI = c.orderURL
	if order.Status == acme.StatusInvalid {
		return fail(errors.New("the order expired or failed: request the certificate again"))
	}
	for _, u := range order.AuthzURLs {
		z, err := client.GetAuthorization(ctx, u)
		if err != nil {
			return fail(acmeErr(err))
		}
		if z.Status == acme.StatusValid {
			continue
		}
		ch := findChallenge(z, "dns-01")
		if ch == nil {
			return fail(errors.New("the certificate authority offered no DNS check"))
		}
		logf("%s: waiting for the certificate authority to check", z.Identifier.Value)
		if _, err := client.Accept(ctx, ch); err != nil {
			return fail(acmeErr(err))
		}
		if _, err := client.WaitAuthorization(ctx, z.URI); err != nil {
			return fail(acmeErr(err))
		}
	}
	if err := s.finish(ctx, client, siteID, c, order, logf); err != nil {
		return fail(err)
	}
	return nil
}

// allLocal reports whether this server's DNS answers for every name, so
// DNS-01 can run without the owner's help (and renew by itself).
func (s *Server) allLocal(ctx context.Context, names []string) bool {
	if len(names) == 0 || !s.dnsStatus(ctx).Active {
		return false
	}
	for _, n := range names {
		if _, _, _, ok := s.zoneOf(strings.TrimPrefix(n, "*.")); !ok {
			return false
		}
	}
	return true
}

// issueDNSLocal publishes the TXT records in the managed zones itself, waits
// until public resolvers see them, and removes them afterwards.
func (s *Server) issueDNSLocal(ctx context.Context, client *acme.Client, siteID int64, c *Cert, order *acme.Order, logf func(string, ...any)) error {
	type pending struct {
		ch   *acme.Challenge
		uri  string
		host string
	}
	var todo []pending
	var records []dnsRecord
	zones := map[int64]bool{}
	var recIDs []int64
	defer func() {
		for _, id := range recIDs {
			_, _ = s.db.Exec(`DELETE FROM dns_records WHERE id = ? AND acme = 1`, id)
		}
		for zid := range zones {
			_ = s.applyZone(context.Background(), zid, func(string, ...any) {})
		}
	}()
	for _, u := range order.AuthzURLs {
		z, err := client.GetAuthorization(ctx, u)
		if err != nil {
			return acmeErr(err)
		}
		if z.Status == acme.StatusValid {
			continue
		}
		ch := findChallenge(z, "dns-01")
		if ch == nil {
			return errors.New("the certificate authority offered no DNS check")
		}
		v, err := client.DNS01ChallengeRecord(ch.Token)
		if err != nil {
			return err
		}
		host := "_acme-challenge." + z.Identifier.Value
		zid, _, rel, ok := s.zoneOf(host)
		if !ok {
			return fmt.Errorf("%s: no managed zone", host)
		}
		res, err := s.db.Exec(`INSERT INTO dns_records (zone_id, name, type, ttl, value, acme) VALUES (?, ?, 'TXT', 60, ?, 1)`, zid, rel, v)
		if err != nil {
			return err
		}
		id, _ := res.LastInsertId()
		recIDs = append(recIDs, id)
		zones[zid] = true
		records = append(records, dnsRecord{Name: host, Value: v})
		todo = append(todo, pending{ch, z.URI, z.Identifier.Value})
	}
	if len(todo) > 0 {
		logf("publishing TXT records in this server's DNS")
		for zid := range zones {
			if err := s.applyZone(ctx, zid, logf); err != nil {
				return err
			}
		}
		// Wait until the records are visible from outside (secondaries, caches).
		var err error
		for i := 0; i < 18; i++ {
			if err = s.checkTXT(ctx, records); err == nil {
				break
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(10 * time.Second):
			}
		}
		if err != nil {
			return fmt.Errorf("%v. Is the domain delegated to this server's name servers?", err)
		}
		for _, p := range todo {
			logf("%s: waiting for the certificate authority to check", p.host)
			if _, err := client.Accept(ctx, p.ch); err != nil {
				return acmeErr(err)
			}
			if _, err := client.WaitAuthorization(ctx, p.uri); err != nil {
				return acmeErr(err)
			}
		}
	}
	return s.finish(ctx, client, siteID, c, order, logf)
}

// finish sends the CSR made by the agent, installs the certificate and turns HTTPS on.
func (s *Server) finish(ctx context.Context, client *acme.Client, siteID int64, c *Cert, order *acme.Order, logf func(string, ...any)) error {
	// Responses to GET and finalize need not carry the order's URL (RFC 8555
	// makes the Location header optional there), so remember it now.
	orderURL := order.URI
	order, err := client.WaitOrder(ctx, orderURL)
	if err != nil {
		return acmeErr(err)
	}
	var csr struct {
		CSR []byte `json:"csr"`
	}
	if err := s.agent.Call(ctx, "ssl.csr", agent.SSLCSRParams{SiteID: siteID, Names: c.Names}, &csr); err != nil {
		return err
	}
	logf("issuing the certificate")
	der, _, err := client.CreateOrderCert(ctx, order.FinalizeURL, csr.CSR, true)
	if err != nil {
		// The CA may still be processing the order; follow it by its URL.
		o, werr := client.WaitOrder(ctx, orderURL)
		if werr != nil || o.CertURL == "" {
			return acmeErr(err)
		}
		if der, err = client.FetchCert(ctx, o.CertURL, true); err != nil {
			return acmeErr(err)
		}
	}
	var chain strings.Builder
	for _, b := range der {
		_ = pem.Encode(&chain, &pem.Block{Type: "CERTIFICATE", Bytes: b})
	}
	return s.installCert(ctx, siteID, "letsencrypt", chain.String(), "", logf)
}

// installCert hands the certificate to the agent, records it and applies the site.
func (s *Server) installCert(ctx context.Context, siteID int64, kind, chain, key string, logf func(string, ...any)) error {
	var info agent.CertInfo
	if err := s.agent.Call(ctx, "ssl.install", agent.SSLInstallParams{SiteID: siteID, Cert: chain, Key: key}, &info); err != nil {
		return err
	}
	names, _ := json.Marshal(info.Names)
	_, err := s.db.Exec(`UPDATE certificates SET kind = ?, status = 'active', error = '', issuer = ?, cert_names = ?, not_before = ?, not_after = ?,
		order_url = '', dns_records = '[]', failures = 0, updated_at = unixepoch() WHERE site_id = ?`,
		kind, info.Issuer, string(names), info.NotBefore, info.NotAfter, siteID)
	if err != nil {
		return err
	}
	logf("certificate installed, valid until %s", time.Unix(info.NotAfter, 0).UTC().Format("2006-01-02"))
	if s.mailSettings().CertSiteID == siteID {
		if err := s.mailChange(nil, nil, nil); err != nil {
			return err
		} // Postfix and Dovecot pick up the new certificate
	}
	return s.taskSiteApply(ctx, siteID, logf)
}

func (s *Server) taskSSLRemove(ctx context.Context, siteID int64, logf func(string, ...any)) error {
	if _, err := s.db.Exec(`UPDATE certificates SET status = 'removing' WHERE site_id = ?`, siteID); err != nil {
		return err
	}
	if err := s.taskSiteApply(ctx, siteID, logf); err != nil {
		return err
	}
	// Mail that uses this certificate moves to its self-signed one before
	// the files go.
	if st := s.mailSettings(); st.CertSiteID == siteID {
		st.CertSiteID = 0
		if err := s.setSetting("mail", st); err != nil {
			return err
		}
		logf("mail now uses its self-signed certificate")
		if err := s.applyMail(ctx, logf); err != nil {
			logf("mail: %v", err)
		}
	}
	if err := s.agent.Call(ctx, "ssl.remove", agent.SSLRemoveParams{SiteID: siteID}, nil); err != nil {
		return err
	}
	_, err := s.db.Exec(`DELETE FROM certificates WHERE site_id = ?`, siteID)
	logf("certificate removed, the site serves HTTP only")
	return err
}

func findChallenge(z *acme.Authorization, typ string) *acme.Challenge {
	for _, ch := range z.Challenges {
		if ch.Type == typ {
			return ch
		}
	}
	return nil
}

// acmeErr turns CA errors into one readable line.
func acmeErr(err error) error {
	var ae *acme.AuthorizationError
	if errors.As(err, &ae) {
		var parts []string
		for _, e := range ae.Errors {
			if pe, ok := e.(*acme.Error); ok && pe.Detail != "" {
				parts = append(parts, pe.Detail)
			} else {
				parts = append(parts, e.Error())
			}
		}
		if len(parts) == 0 {
			parts = []string{"the check failed"}
		}
		return fmt.Errorf("%s: %s", ae.Identifier, strings.Join(parts, "; "))
	}
	var oe *acme.OrderError
	if errors.As(err, &oe) {
		return fmt.Errorf("the certificate order failed (%s)", oe.Status)
	}
	var pe *acme.Error
	if errors.As(err, &pe) {
		if pe.Detail != "" {
			return errors.New(pe.Detail)
		}
	}
	return err
}

// ---- checks before asking the CA ----

// IsGlobalUnicast includes shared and special-purpose networks. Exclude
// these too, including IPv6 transition prefixes and platform services.
var acmeSpecialNetworks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("168.63.129.16/32"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
}

var acmeIPv6Unicast = netip.MustParsePrefix("2000::/3")

func acmePublicIP(a netip.Addr) bool {
	if a.Zone() != "" {
		return false
	}
	a = a.Unmap()
	if !a.IsGlobalUnicast() || a.IsPrivate() || (a.Is6() && !acmeIPv6Unicast.Contains(a)) {
		return false
	}
	for _, p := range acmeSpecialNetworks {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

// Check every DNS answer at connection time, including on redirects. Dial
// only the checked address so a second lookup cannot change the destination.
func (s *Server) dialACMECheck(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || (port != "80" && port != "443") {
		return nil, errors.New("invalid HTTP-01 destination")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ips := s.publicLookup(ctx, host)
	if len(ips) == 0 {
		ips, err = net.DefaultResolver.LookupHost(ctx, rooted(host))
		if err != nil {
			return nil, err
		}
	}
	d := &net.Dialer{Timeout: 5 * time.Second}
	err = errors.New("no public HTTP-01 address")
	for _, ip := range ips {
		a, parseErr := netip.ParseAddr(ip)
		if parseErr != nil || !acmePublicIP(a) {
			continue
		}
		var c net.Conn
		c, err = d.DialContext(ctx, network, net.JoinHostPort(a.Unmap().String(), port))
		if err == nil {
			return c, nil
		}
	}
	return nil, err
}

func acmeCheckRedirect(req *http.Request, via []*http.Request) error {
	u := req.URL
	if len(via) > 10 || u.User != nil || !agent.ValidDomain(strings.ToLower(u.Hostname())) ||
		(u.Scheme != "http" && u.Scheme != "https") ||
		(u.Port() != "" && u.Port() != "80" && u.Port() != "443") ||
		u.EscapedPath() != via[0].URL.EscapedPath() || u.RawQuery != "" {
		return http.ErrUseLastResponse
	}
	return nil
}

// precheckHTTP puts a token in the challenge folder and fetches it through
// every name, so a wrong DNS record is reported before it costs a failed
// validation (Let's Encrypt limits those).
func (s *Server) precheckHTTP(ctx context.Context, names []string) error {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	token := "sova-check-" + base64.RawURLEncoding.EncodeToString(b)
	value := token + ".ok"
	if err := s.agent.Call(ctx, "acme.challenge", agent.ACMEChallengeParams{Token: token, Value: value}, nil); err != nil {
		return err
	}
	defer s.agent.Call(context.Background(), "acme.challenge", agent.ACMEChallengeParams{Token: token}, nil)

	// Names are looked up through public resolvers, the way the CA sees them:
	// the server's own resolver may still remember "no such name" for hours
	// after the record was added.
	client := &http.Client{
		Timeout:       10 * time.Second,
		CheckRedirect: acmeCheckRedirect,
		Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext:       s.dialACMECheck,
			// HTTP-01 may redirect to HTTPS before a valid certificate exists.
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		},
	}
	var bad []string
	for _, n := range names {
		if strings.HasPrefix(n, "*.") {
			continue
		}
		if !agent.ValidDomain(n) {
			return errors.New("invalid HTTP-01 name")
		}
		req, err := http.NewRequestWithContext(ctx, "GET", "http://"+n+"/.well-known/acme-challenge/"+token, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		ok := false
		if err == nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			resp.Body.Close()
			ok = resp.StatusCode == 200 && strings.TrimSpace(string(body)) == value
		}
		if !ok {
			ips := s.publicLookup(ctx, n)
			if len(ips) == 0 {
				bad = append(bad, n+" (no DNS record)")
			} else {
				bad = append(bad, n+" ("+strings.Join(ips, ", ")+")")
			}
		}
	}
	if len(bad) > 0 {
		here, _ := detectIPs()
		return fmt.Errorf("these names do not lead to this server yet: %s. Point their A/AAAA records at this server (%s), wait for DNS to update, or untick them", strings.Join(bad, "; "), here)
	}
	return nil
}

// publicLookup asks the public resolvers for a name's addresses.
func (s *Server) publicLookup(ctx context.Context, name string) []string {
	if net.ParseIP(name) != nil {
		return []string{name}
	}
	for _, srv := range s.cfg.DNSResolvers {
		res := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			d := net.Dialer{Timeout: 5 * time.Second}
			return d.DialContext(ctx, network, srv)
		}}
		if ips, err := res.LookupHost(ctx, rooted(name)); err == nil && len(ips) > 0 {
			return ips
		}
	}
	return nil
}

// checkTXT confirms every DNS-01 value is visible through public resolvers.
func (s *Server) checkTXT(ctx context.Context, records []dnsRecord) error {
	var missing []string
	for _, r := range records {
		found := false
		for _, srv := range s.cfg.DNSResolvers {
			res := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
				d := net.Dialer{Timeout: 5 * time.Second}
				return d.DialContext(ctx, network, srv)
			}}
			vals, err := res.LookupTXT(ctx, rooted(r.Name))
			if err == nil && slices.Contains(vals, r.Value) {
				found = true
				break
			}
		}
		if !found {
			missing = append(missing, r.Name)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return fmt.Errorf("TXT records not visible yet: %s. DNS changes can take up to an hour", strings.Join(slices.Compact(missing), ", "))
	}
	return nil
}

// ---- renewal ----

// renewer queues renewals for certificates close to expiry, at most one
// attempt per site every 12 hours.
func (s *Server) renewer(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		s.queueRenewals()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *Server) queueRenewals() {
	s.staleIssues()
	rows, err := s.db.Query(`SELECT c.site_id, s.domain, c.challenge, c.names FROM certificates c JOIN sites s ON s.id = c.site_id
		WHERE s.trashed = 0 AND c.kind = 'letsencrypt' AND c.challenge IN ('http', 'dns') AND c.auto_renew = 1 AND c.not_after > 0
		  AND c.status IN ('active', 'error') AND c.not_after < ? AND c.last_attempt < ?
		  AND NOT EXISTS (SELECT 1 FROM tasks t WHERE t.site_id = c.site_id AND t.status IN ('queued', 'running'))`,
		time.Now().Add(renewBefore).Unix(), time.Now().Add(-12*time.Hour).Unix())
	if err != nil {
		return
	}
	type item struct {
		id                int64
		domain, ch, names string
	}
	var list []item
	for rows.Next() {
		var x item
		if rows.Scan(&x.id, &x.domain, &x.ch, &x.names) == nil {
			list = append(list, x)
		}
	}
	rows.Close()
	for _, x := range list {
		if x.ch == "dns" {
			// Only zones served here renew by themselves; others need the owner.
			var names []string
			_ = json.Unmarshal([]byte(x.names), &names)
			if !s.allLocal(context.Background(), names) {
				continue
			}
		}
		err := s.inTx(func(tx *sql.Tx) error {
			if _, err := tx.Exec("UPDATE certificates SET last_attempt=unixepoch() WHERE site_id=?", x.id); err != nil {
				return err
			}
			_, err := enqueueTx(tx, "ssl.renew", &x.id, nil, x.domain, nil)
			return err
		})
		if err != nil {
			s.log.Error("queue renewal", "err", err)
		} else {
			s.wakeFor("ssl.renew")
		}
	}
}
