package panel

import (
	"context"
	"net"
	"os"
	"strings"
	"testing"
)

type fakeDNS struct {
	ns, ip, cname map[string]string
}

func (f fakeDNS) LookupNS(_ context.Context, n string) ([]*net.NS, error) {
	if h, ok := f.ns[n]; ok {
		return []*net.NS{{Host: h}}, nil
	}
	return nil, &net.DNSError{IsNotFound: true}
}

func (f fakeDNS) LookupIPAddr(_ context.Context, n string) ([]net.IPAddr, error) {
	if a, ok := f.ip[n]; ok {
		return []net.IPAddr{{IP: net.ParseIP(a)}}, nil
	}
	return nil, &net.DNSError{IsNotFound: true}
}

func (f fakeDNS) LookupCNAME(_ context.Context, n string) (string, error) {
	if c, ok := f.cname[n]; ok {
		return c, nil
	}
	return n, nil
}

func TestLookupDomains(t *testing.T) {
	res := fakeDNS{
		ns: map[string]string{
			"mine.com.ua.": "ns1.mine.com.ua.", "reg.com.": "ns.registrar.net.", "cf.com.": "bob.ns.cloudflare.com.",
			"sub.reg.com.": "ns1.mine.com.ua.", "other.net.": "ns.wrong.net.",
		},
		ip: map[string]string{
			"ns1.mine.com.ua.": "192.0.2.1", "ns.registrar.net.": "198.51.100.9", "mine.com.ua.": "192.0.2.1",
			"shop.mine.com.ua.": "203.0.113.5", "reg.com.": "203.0.113.5", "sub.reg.com.": "203.0.113.5",
			"cf.com.": "104.16.1.1", "cdn.reg.com.": "203.0.113.7",
		},
		cname: map[string]string{"cdn.reg.com.": "edge.other.net."},
	}
	var list []siteDomain
	for _, n := range []string{"mine.com.ua", "shop.mine.com.ua", "reg.com", "sub.reg.com", "cf.com", "cdn.reg.com", "gone.org"} {
		list = append(list, siteDomain{Name: n})
	}
	servers := lookupDomains(context.Background(), res, list, map[string]bool{"192.0.2.1": true})
	want := [][3]string{ // zone, who answers, where the name leads
		{"mine.com.ua", "here", "here"},
		{"mine.com.ua", "here", "elsewhere"},
		{"reg.com", "external", "elsewhere"},
		{"sub.reg.com", "here", "elsewhere"},
		{"cf.com", "cloudflare", "cloudflare"},
		{"reg.com", "external", "elsewhere"},
		{"gone.org", "none", "none"},
	}
	for i, d := range list {
		if got := [3]string{d.Zone, d.DNS, d.State}; got != want[i] {
			t.Errorf("%s: %v, want %v", d.Name, got, want[i])
		}
	}
	if list[5].CNAME != "edge.other.net" || len(servers) != 3 {
		t.Error(list[5].CNAME, servers)
	}
}

// The same, asked of the real DNS: SOVA_LIVE_DNS=1 go test -run LiveDomains -v.
func TestLiveDomains(t *testing.T) {
	if os.Getenv("SOVA_LIVE_DNS") == "" {
		t.Skip("asks the network")
	}
	list := []siteDomain{{Name: "sova.biz.ua"}, {Name: "docs.sovacp.pp.ua"}, {Name: "www.sova.biz.ua"}, {Name: "example.com"}, {Name: "no-such-name-7f3a.com"}}
	s := &Server{}
	s.cfg.DNSResolvers = []string{"1.1.1.1:53"}
	servers := lookupDomains(context.Background(), s.publicResolver(), list, map[string]bool{})
	t.Logf("%+v\n%+v", list, servers)
}

func TestSiteDomains(t *testing.T) {
	s, _ := twoClients(t)
	s.must(t, "UPDATE sites SET www='redirect' WHERE id=1")
	s.must(t, "UPDATE sites SET www='none' WHERE id=2")
	s.must(t, "INSERT INTO site_aliases(site_id,name) VALUES(2,'b2.com'),(2,'*.bohdan.com')")
	list, err := s.siteDomains(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range list {
		got = append(got, d.Name)
	}
	if want := "anna.com www.anna.com bohdan.com b2.com"; strings.Join(got, " ") != want {
		t.Fatal(got)
	}
}
