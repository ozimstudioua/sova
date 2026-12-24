package panel

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// The site monitor opens every enabled site once a minute, the way a
// visitor would, but through this server's own web server (it dials this
// host, whatever the domain's DNS says): it answers "does the site work
// here", and a domain not pointed here yet is no false alarm. The
// certificate is checked against the site's name, so an expired or wrong
// one counts as down.
//
// Apart from that, every few minutes the domain is looked up in DNS the way
// visitors' resolvers do. A domain that is not found or points to another
// server is shown as a note next to the site, not as an outage: during a
// move or behind a CDN that is expected.

const (
	monitorEvery   = time.Minute
	monitorTimeout = 20 * time.Second
	monitorFailsUp = 3 // failed checks in a row before a site counts as down
	dnsEvery       = 5 * time.Minute
)

var (
	errCertExpired = errors.New("certificate expired")
	errCertName    = errors.New("certificate is not valid for the site")
)

// SiteHealth is the last check of one site.
type SiteHealth struct {
	Up        bool   `json:"up"`
	Code      int    `json:"code,omitempty"`  // HTTP status
	Error     string `json:"error,omitempty"` // why it is down
	MS        int64  `json:"ms"`              // time to the first byte
	CheckedAt int64  `json:"checked_at"`
	DownSince int64  `json:"down_since,omitempty"`
	// DNS: "" when the domain points here (or is not checked yet), "none"
	// when it is not found, "cloudflare" when it points to Cloudflare's proxy,
	// which does not tell the server behind it, "elsewhere" for other addresses.
	DNS    string   `json:"dns,omitempty"`
	DNSIPs []string `json:"dns_ips,omitempty"`
	fails  int
	dnsAt  time.Time
}

type siteMonitor struct {
	mu     sync.Mutex
	health map[int64]*SiteHealth
}

func (m *siteMonitor) get(id int64) *SiteHealth {
	m.mu.Lock()
	defer m.mu.Unlock()
	if h := m.health[id]; h != nil && h.CheckedAt > 0 {
		c := *h
		return &c
	}
	return nil
}

type monitorTarget struct {
	id     int64
	domain string
	https  bool
}

// monitorTargets lists the sites to check: all of them or an error.
func (s *Server) monitorTargets() ([]monitorTarget, error) {
	rows, err := s.db.Query(`SELECT s.id, s.domain, COALESCE(c.not_after, 0) > unixepoch()
		FROM sites s LEFT JOIN certificates c ON c.site_id = s.id
		WHERE s.enabled = 1 AND s.monitor = 1 AND s.status = 'active'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []monitorTarget
	for rows.Next() {
		var t monitorTarget
		if err := rows.Scan(&t.id, &t.domain, &t.https); err != nil {
			return nil, err
		}
		list = append(list, t)
	}
	return list, rows.Err()
}

// monitorClient dials this server for any name.
func (s *Server) monitorClient() *http.Client {
	host := "127.0.0.1"
	d := &net.Dialer{Timeout: 5 * time.Second}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			_, port, _ := net.SplitHostPort(addr)
			c, err := d.DialContext(ctx, "tcp4", net.JoinHostPort(host, port))
			if err != nil {
				// nginx may listen on the public address only.
				if ip := s.dnsSettings().IP4; ip != "" {
					return d.DialContext(ctx, "tcp4", net.JoinHostPort(ip, port))
				}
			}
			return c, err
		},
		// The chain is not checked against public roots: an admin may install
		// a certificate of their own CA on purpose. What breaks visitors either
		// way is checked: the name and the dates.
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: true,
			VerifyConnection: func(cs tls.ConnectionState) error {
				if len(cs.PeerCertificates) == 0 {
					return errors.New("no certificate")
				}
				leaf := cs.PeerCertificates[0]
				if time.Now().After(leaf.NotAfter) {
					return errCertExpired
				}
				if err := leaf.VerifyHostname(cs.ServerName); err != nil {
					return errCertName
				}
				return nil
			},
		},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: monitorTimeout,
		DisableKeepAlives:     true,
		MaxIdleConns:          -1,
	}
	return &http.Client{
		Transport: tr,
		Timeout:   monitorTimeout,
		// Follow redirects within the site (to https, to www); stop at the first
		// one that leaves it: that is the site's own business.
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			// Redirects are dialled on loopback, even for public hostnames.
			port := req.URL.Port()
			if len(via) >= 5 || req.URL.User != nil || (req.URL.Scheme != "http" && req.URL.Scheme != "https") || (port != "" && port != "80" && port != "443") {
				return http.ErrUseLastResponse
			}
			first := strings.TrimPrefix(via[0].URL.Hostname(), "www.")
			if strings.TrimPrefix(req.URL.Hostname(), "www.") != first {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}
}

func checkSite(ctx context.Context, c *http.Client, t monitorTarget) (int, int64, error) {
	scheme := "http"
	if t.https {
		scheme = "https"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, (&url.URL{Scheme: scheme, Host: t.domain, Path: "/"}).String(), nil)
	if err != nil {
		return 0, 0, err
	}
	req.Header.Set("User-Agent", "SOVA-monitor/1 (+site check from its own server)")
	start := time.Now()
	resp, err := c.Do(req)
	ms := time.Since(start).Milliseconds()
	if err != nil {
		return 0, ms, err
	}
	resp.Body.Close()
	if resp.StatusCode >= 500 {
		return resp.StatusCode, ms, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return resp.StatusCode, ms, nil
}

// shortReason turns a client error into a few words for a notification.
// ownAddrs: this server's addresses, the interfaces' and the public ones
// set in DNS settings (behind NAT they differ).
func (s *Server) ownAddrs() map[string]bool {
	out := map[string]bool{}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok {
				out[n.IP.String()] = true
			}
		}
	}
	d := s.dnsSettings()
	for _, ip := range []string{d.IP4, d.IP6} {
		if p := net.ParseIP(ip); p != nil {
			out[p.String()] = true
		}
	}
	return out
}

// publicResolver asks the first public resolver, as visitors' resolvers
// would, not the server's own: that one may remember "no such name" for
// hours after a record is added.
func (s *Server) publicResolver() *net.Resolver {
	if len(s.cfg.DNSResolvers) == 0 || s.cfg.DNSResolvers[0] == "" {
		return net.DefaultResolver
	}
	srv := s.cfg.DNSResolvers[0]
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		d := net.Dialer{Timeout: 5 * time.Second}
		return d.DialContext(ctx, network, srv)
	}}
}

// rooted ends a name with a dot, so that it is looked up as it is. Without
// it the resolver also tries the server's own domain behind the name, and with
// a wildcard record there (*.example.com for a server called srv.example.com)
// every name that does not resolve "points here".
func rooted(name string) string { return strings.TrimSuffix(name, ".") + "." }

// cloudflare are the addresses of its proxy, from cloudflare.com/ips
// (2026-12-14; they change once in years).
var cloudflare = func() []netip.Prefix {
	var out []netip.Prefix
	for _, p := range strings.Fields(`173.245.48.0/20 103.21.244.0/22 103.22.200.0/22 103.31.4.0/22
		141.101.64.0/18 108.162.192.0/18 190.93.240.0/20 188.114.96.0/20 197.234.240.0/22
		198.41.128.0/17 162.158.0.0/15 104.16.0.0/13 104.24.0.0/14 172.64.0.0/13 131.0.72.0/22
		2400:cb00::/32 2606:4700::/32 2803:f800::/32 2405:b500::/32 2405:8100::/32 2a06:98c0::/29 2c0f:f248::/32`) {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}()

func isCloudflare(ip net.IP) bool {
	a, ok := netip.AddrFromSlice(ip)
	return ok && slices.ContainsFunc(cloudflare, func(p netip.Prefix) bool { return p.Contains(a.Unmap()) })
}

// checkDNS looks the domain up. ok is false when
// the answer says nothing (a timeout, a broken resolver): the last result
// stays then.
func checkDNS(ctx context.Context, res *net.Resolver, domain string, local map[string]bool) (state string, ips []string, ok bool) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	addrs, err := res.LookupIPAddr(ctx, rooted(domain))
	if err != nil {
		var de *net.DNSError
		if errors.As(err, &de) && de.IsNotFound {
			return "none", nil, true
		}
		// SERVFAIL ("server misbehaving"): the domain's own DNS is broken,
		// visitors cannot reach it either. Only a timeout says nothing.
		if errors.As(err, &de) && !de.IsTimeout && ctx.Err() == nil {
			return "none", nil, true
		}
		return "", nil, false
	}
	for _, a := range addrs {
		if local[a.IP.String()] {
			return "", nil, true
		}
		ips = append(ips, a.IP.String())
	}
	if len(ips) == 0 {
		return "none", nil, true
	}
	if !slices.ContainsFunc(addrs, func(a net.IPAddr) bool { return !isCloudflare(a.IP) }) {
		return "cloudflare", nil, true
	}
	return "elsewhere", ips, true
}

func shortReason(err error) string {
	var cert x509.CertificateInvalidError
	var host x509.HostnameError
	var ne net.Error
	switch {
	case errors.Is(err, errCertExpired), errors.As(err, &cert) && cert.Reason == x509.Expired:
		return "certificate expired"
	case errors.Is(err, errCertName), errors.As(err, &cert), errors.As(err, &host):
		return "certificate is not valid for the site"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return "no answer in 20 s"
	case strings.Contains(err.Error(), "connection refused"):
		return "web server does not accept connections"
	}
	var tlsErr tls.RecordHeaderError
	if errors.As(err, &tlsErr) {
		return "TLS error"
	}
	msg := err.Error()
	if i := strings.LastIndex(msg, ": "); i >= 0 {
		msg = msg[i+2:]
	}
	if len(msg) > 80 {
		msg = msg[:80]
	}
	return msg
}

func (s *Server) monitorOnce(ctx context.Context, c *http.Client) {
	targets, err := s.monitorTargets()
	if err != nil {
		// What is known of the sites stays until the list can be read.
		s.log.Warn("site monitor", "err", err)
		return
	}
	local := s.ownAddrs()
	resolver := s.publicResolver()
	seen := map[int64]bool{}
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for _, t := range targets {
		seen[t.id] = true
		wg.Add(1)
		sem <- struct{}{}
		go func(t monitorTarget) {
			defer func() { <-sem; wg.Done() }()
			code, ms, err := checkSite(ctx, c, t)
			s.mon.mu.Lock()
			due := s.mon.health[t.id] == nil || time.Since(s.mon.health[t.id].dnsAt) >= dnsEvery
			s.mon.mu.Unlock()
			var dns string
			var dnsIPs []string
			var dnsOK bool
			if due {
				dns, dnsIPs, dnsOK = checkDNS(ctx, resolver, t.domain, local)
			}
			now := time.Now().Unix()
			s.mon.mu.Lock()
			defer s.mon.mu.Unlock()
			h := s.mon.health[t.id]
			if h == nil {
				h = &SiteHealth{Up: true}
				s.mon.health[t.id] = h
			}
			if dnsOK {
				h.DNS, h.DNSIPs, h.dnsAt = dns, dnsIPs, time.Now()
			}
			h.Code, h.MS, h.CheckedAt = code, ms, now
			if err == nil {
				h.Up, h.Error, h.fails, h.DownSince = true, "", 0, 0
				return
			}
			h.fails++
			h.Error = shortReason(err)
			if h.fails >= monitorFailsUp && h.Up {
				h.Up, h.DownSince = false, now
			}
		}(t)
	}
	wg.Wait()
	s.mon.mu.Lock()
	for id := range s.mon.health {
		if !seen[id] {
			delete(s.mon.health, id) // removed or switched off
		}
	}
	s.mon.mu.Unlock()
}

func (s *Server) siteMonitorLoop(ctx context.Context) {
	c := s.monitorClient()
	t := time.NewTicker(monitorEvery)
	defer t.Stop()
	for {
		if s.monitorOn() {
			s.monitorOnce(ctx, c)
		} else {
			s.mon.mu.Lock()
			s.mon.health = map[int64]*SiteHealth{}
			s.mon.mu.Unlock()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// monitorOn: the monitor runs unless the admin switched it off.
func (s *Server) monitorOn() bool {
	var off bool
	s.getSetting("monitor_off", &off)
	return !off
}

// downSites are the sites that failed their checks, for the overview and
// the notifications.
func (s *Server) downSites() []Issue {
	rows, err := s.db.Query(`SELECT id, domain FROM sites WHERE trashed = 0 AND monitor = 1`)
	if err != nil {
		return nil
	}
	names := map[int64]string{}
	for rows.Next() {
		var id int64
		var d string
		if rows.Scan(&id, &d) == nil {
			names[id] = d
		}
	}
	rows.Close()
	var out []Issue
	s.mon.mu.Lock()
	defer s.mon.mu.Unlock()
	for id, h := range s.mon.health {
		// A domain that does not lead here is no outage anyone sees: the
		// site list shows it, nobody is woken for it.
		// Only a site whose domain is known to point here: no answer from
		// DNS yet is not "here".
		if !h.Up && names[id] != "" && (h.DNS == "" || h.DNS == "cloudflare") && !h.dnsAt.IsZero() {
			out = append(out, Issue{"critical", "site_down", names[id], h.Error})
		}
	}
	return out
}

// siteHealth is the last check of a site that is monitored.
func (s *Server) siteHealth(x *Site) *SiteHealth {
	if !x.Monitor {
		return nil
	}
	return s.mon.get(x.ID)
}

// siteWatched: the monitor opens the site. One that is no longer opened has
// not come back to work.
func (s *Server) siteWatched(domain string) bool {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM sites WHERE domain = ? AND enabled = 1 AND monitor = 1 AND trashed = 0`, domain).Scan(&n)
	return n > 0 && s.monitorOn()
}

// handleSiteMonitor switches the monitor for one site. Nothing on the server
// changes, so the site is not set up again.
func (s *Server) handleSiteMonitor(w http.ResponseWriter, r *http.Request) {
	x, ok := s.siteFor(w, r)
	if !ok {
		return
	}
	var in struct {
		On *bool `json:"on"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.On == nil {
		apiError(w, 400, "bad_request")
		return
	}
	if _, err := s.db.Exec(`UPDATE sites SET monitor = ? WHERE id = ?`, *in.On, x.ID); err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, userFrom(r), "site.monitor", x.Domain, true, map[bool]string{true: "on", false: "off"}[*in.On])
	writeJSON(w, 200, map[string]bool{"on": *in.On})
}

func (s *Server) handleMonitor(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]bool{"on": s.monitorOn()})
}

func (s *Server) handleMonitorSettings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		On bool `json:"on"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	_ = s.setSetting("monitor_off", !in.On)
	s.audit(r, userFrom(r), "monitor", map[bool]string{true: "on", false: "off"}[in.On], true, "")
	writeJSON(w, 200, map[string]bool{"on": in.On})
}
