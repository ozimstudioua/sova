package agent

import (
	"strings"
	"testing"
)

func TestZoneRender(t *testing.T) {
	z := DNSZoneSpec{Name: "example.com", Serial: 2026121001, Hostmaster: "hostmaster.example.com", Records: []DNSRecord{
		{Name: "@", Type: "NS", TTL: 3600, Value: "ns1.example.com"},
		{Name: "@", Type: "A", TTL: 3600, Value: "203.0.113.5"},
		{Name: "www", Type: "CNAME", TTL: 3600, Value: "@"},
		{Name: "@", Type: "MX", TTL: 3600, Priority: 10, Value: "mail.example.com"},
		{Name: "@", Type: "TXT", TTL: 300, Value: `v=spf1 a mx "quoted" ~all`},
		{Name: "_sip._tcp", Type: "SRV", TTL: 300, Priority: 10, Weight: 5, Port: 5060, Value: "sip.example.com"},
		{Name: "@", Type: "CAA", TTL: 3600, Value: "issue letsencrypt.org"},
		{Name: "*.dev", Type: "A", TTL: 3600, Value: "203.0.113.6"},
	}}
	if err := z.Validate(); err != nil {
		t.Fatal(err)
	}
	out := string(RenderZone(&z))
	for _, want := range []string{
		"@\tIN\tSOA\tns1.example.com. hostmaster.example.com. (",
		"www\t3600\tIN\tCNAME\texample.com.",
		"@\t3600\tIN\tMX\t10 mail.example.com.",
		`"v=spf1 a mx \"quoted\" ~all"`,
		"_sip._tcp\t300\tIN\tSRV\t10 5 5060 sip.example.com.",
		`@	3600	IN	CAA	0 issue "letsencrypt.org"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("zone lacks %q:\n%s", want, out)
		}
	}
	long := strings.Repeat("a", 600)
	if got := txtChunks(long); strings.Count(got, `"`) != 6 {
		t.Errorf("600 chars must make 3 strings: %s", got)
	}
}

func TestZoneRejects(t *testing.T) {
	ns := DNSRecord{Name: "@", Type: "NS", TTL: 3600, Value: "ns1.example.com"}
	bad := []DNSRecord{
		{Name: "@", Type: "CNAME", TTL: 3600, Value: "x.com"},
		{Name: "a b", Type: "A", TTL: 3600, Value: "1.2.3.4"},
		{Name: "x", Type: "A", TTL: 3600, Value: "::1"},
		{Name: "x", Type: "AAAA", TTL: 3600, Value: "1.2.3.4"},
		{Name: "x", Type: "TXT", TTL: 3600, Value: "line\nbreak"},
		{Name: "x", Type: "CNAME", TTL: 3600, Value: "evil.com\n@ IN NS x"},
		{Name: "x", Type: "A", TTL: 10, Value: "1.2.3.4"},
		{Name: "x", Type: "CAA", TTL: 3600, Value: `issue "x"`},
		{Name: "x", Type: "PTR", TTL: 3600, Value: "a.com"},
		{Name: "a.*", Type: "A", TTL: 3600, Value: "1.2.3.4"},
	}
	for _, r := range bad {
		z := DNSZoneSpec{Name: "example.com", Serial: 1, Hostmaster: "hostmaster.example.com", Records: []DNSRecord{ns, r}}
		if z.Validate() == nil {
			t.Errorf("accepted %+v", r)
		}
	}
	z := DNSZoneSpec{Name: "example.com", Serial: 1, Hostmaster: "hostmaster.example.com", Records: []DNSRecord{ns,
		{Name: "w", Type: "CNAME", TTL: 3600, Value: "a.com"}, {Name: "w", Type: "A", TTL: 3600, Value: "1.2.3.4"}}}
	if z.Validate() == nil {
		t.Error("CNAME next to A accepted")
	}
	z = DNSZoneSpec{Name: "example.com", Serial: 1, Hostmaster: "hostmaster.example.com"}
	if z.Validate() == nil {
		t.Error("zone without NS accepted")
	}
}
