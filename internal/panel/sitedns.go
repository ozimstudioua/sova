package panel

import (
	"context"
	"errors"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/publicsuffix"
)

// Before sites move, the administrator needs to know where each domain's
// records are changed: the name servers say whose DNS it is, which the
// address alone does not.

type dnsLookup interface {
	LookupNS(ctx context.Context, name string) ([]*net.NS, error)
	LookupIPAddr(ctx context.Context, name string) ([]net.IPAddr, error)
	LookupCNAME(ctx context.Context, name string) (string, error)
}

type nameServer struct {
	Name string   `json:"name"`
	IPs  []string `json:"ips"`
}

type siteDomain struct {
	Name   string `json:"name"`
	SiteID int64  `json:"site_id"`
	// Zone is the domain that is delegated to the name servers.
	Zone string   `json:"zone"`
	NS   []string `json:"ns"`
	// DNS says who answers for the zone: here (this server), cloudflare,
	// external, none (not delegated) or unknown (no answer).
	DNS   string   `json:"dns"`
	Local bool     `json:"local"` // the panel has a zone of this name
	IPs   []string `json:"ips"`
	CNAME string   `json:"cname,omitempty"`
	// State: here, cloudflare, elsewhere, none or unknown.
	State string `json:"state"`
}

func notFound(err error) bool {
	var de *net.DNSError
	return errors.As(err, &de) && !de.IsTimeout
}

// within runs one lookup under its own time limit.
func within[T any](ctx context.Context, f func(context.Context, string) (T, error), name string) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return f(ctx, rooted(name))
}

// lookupDomains fills in what DNS says of each name.
func lookupDomains(ctx context.Context, res dnsLookup, list []siteDomain, local map[string]bool) []nameServer {
	var mu sync.Mutex
	sem := make(chan struct{}, 16)
	// Sites of one domain ask for its name servers once.
	type answer struct {
		once  sync.Once
		names []string
		err   error
	}
	zones := map[string]*answer{}
	nsOf := func(zone string) ([]string, error) {
		mu.Lock()
		a := zones[zone]
		if a == nil {
			a = &answer{}
			zones[zone] = a
		}
		mu.Unlock()
		a.once.Do(func() {
			ns, err := within(ctx, res.LookupNS, zone)
			a.err = err
			for _, n := range ns {
				a.names = append(a.names, strings.ToLower(strings.TrimSuffix(n.Host, ".")))
			}
			slices.Sort(a.names)
		})
		return a.names, a.err
	}
	each := func(n int, f func(i int)) {
		var wg sync.WaitGroup
		for i := range n {
			wg.Add(1)
			sem <- struct{}{}
			go func() {
				defer func() { <-sem; wg.Done() }()
				f(i)
			}()
		}
		wg.Wait()
	}
	each(len(list), func(i int) {
		d := &list[i]
		d.IPs, d.NS = []string{}, []string{}
		addrs, err := within(ctx, res.LookupIPAddr, d.Name)
		switch {
		case err != nil && notFound(err):
			d.State = "none"
		case err != nil:
			d.State = "unknown"
		case len(addrs) == 0:
			d.State = "none"
		default:
			cf := true
			d.State = "elsewhere"
			for _, a := range addrs {
				d.IPs = append(d.IPs, a.IP.String())
				cf = cf && isCloudflare(a.IP)
				if local[a.IP.String()] {
					d.State = "here"
				}
			}
			if cf && d.State != "here" {
				d.State = "cloudflare"
			}
		}
		if c, err := within(ctx, res.LookupCNAME, d.Name); err == nil {
			if c = strings.ToLower(strings.TrimSuffix(c, ".")); c != d.Name {
				d.CNAME = c
			}
		}
		d.Zone, err = publicsuffix.EffectiveTLDPlusOne(d.Name)
		if err != nil {
			d.Zone = d.Name
		}
		var names []string
		// A subdomain may be handed to other name servers. The NS of a CNAME
		// would be those of its target, so such a name is not asked.
		if d.Name != d.Zone && d.Name != "www."+d.Zone && d.CNAME == "" {
			if ns, err := nsOf(d.Name); err == nil && len(ns) > 0 {
				d.Zone, names = d.Name, ns
			}
		}
		if names == nil {
			names, err = nsOf(d.Zone)
		}
		switch {
		case len(names) > 0:
			d.NS, d.DNS = names, "external"
		case err == nil || notFound(err):
			d.DNS = "none"
		default:
			d.DNS = "unknown"
		}
	})

	var hosts []string
	for _, d := range list {
		hosts = append(hosts, d.NS...)
	}
	slices.Sort(hosts)
	hosts = slices.Compact(hosts)
	servers := make([]nameServer, len(hosts))
	each(len(hosts), func(i int) {
		servers[i] = nameServer{Name: hosts[i], IPs: []string{}}
		addrs, err := within(ctx, res.LookupIPAddr, hosts[i])
		if err != nil {
			return
		}
		for _, a := range addrs {
			servers[i].IPs = append(servers[i].IPs, a.IP.String())
		}
		slices.Sort(servers[i].IPs)
	})
	here := map[string]bool{}
	for _, n := range servers {
		here[n.Name] = slices.ContainsFunc(n.IPs, func(ip string) bool { return local[ip] })
	}
	for i := range list {
		d := &list[i]
		if d.DNS != "external" {
			continue
		}
		switch {
		case slices.ContainsFunc(d.NS, func(n string) bool { return here[n] }):
			d.DNS = "here"
		case slices.ContainsFunc(d.NS, func(n string) bool { return strings.HasSuffix(n, ".ns.cloudflare.com") }):
			d.DNS = "cloudflare"
		}
	}
	return servers
}

func (s *Server) siteDomains(ctx context.Context) ([]siteDomain, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name FROM (
			SELECT id, domain AS name, id AS site, 0 AS rank FROM sites WHERE status != 'deleting'
			UNION ALL SELECT id, 'www.' || domain, id, 1 FROM sites WHERE status != 'deleting' AND www != 'none'
			UNION ALL SELECT s.id, a.name, s.id, 2 FROM site_aliases a JOIN sites s ON s.id = a.site_id WHERE s.status != 'deleting'
		) ORDER BY site, rank, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []siteDomain{}
	for rows.Next() {
		var d siteDomain
		if err := rows.Scan(&d.SiteID, &d.Name); err != nil {
			return nil, err
		}
		// A wildcard is not a name to ask about.
		if d.Name = strings.ToLower(d.Name); !strings.Contains(d.Name, "*") {
			list = append(list, d)
		}
	}
	return list, rows.Err()
}

func (s *Server) handleSiteDNS(w http.ResponseWriter, r *http.Request) {
	list, err := s.siteDomains(r.Context())
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	zones := map[string]bool{}
	rows, err := s.db.QueryContext(r.Context(), `SELECT name FROM dns_zones WHERE status != 'deleting'`)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if rows.Scan(&name) == nil {
			zones[name] = true
		}
	}
	rows.Close()
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(2 * time.Minute))
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	servers := lookupDomains(ctx, s.publicResolver(), list, s.ownAddrs())
	for i := range list {
		list[i].Local = zones[list[i].Zone]
	}
	ip4, ip6 := detectIPs()
	if d := s.dnsSettings(); d.IP4 != "" {
		ip4, ip6 = d.IP4, d.IP6
	}
	writeJSON(w, 200, map[string]any{"domains": list, "servers": servers, "ip4": ip4, "ip6": ip6})
}
