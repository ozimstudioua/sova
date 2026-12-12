package agent

import "testing"

func TestParseZoneText(t *testing.T) {
	text := `$ORIGIN example.com.
$TTL 1h
@   IN SOA ns1.example.com. hostmaster.example.com. ( 2024010101 ; serial
        3600 900 1209600 300 )
    IN NS  ns1.provider.net.
    IN MX  10 mail
@ 300 IN A 192.0.2.1
www  CNAME @
mail IN A 192.0.2.2
     IN AAAA 2001:db8::2
_dmarc TXT "v=DMARC1; p=none"
long TXT ( "part one "
           "part \"two\"" )
_sip._tcp SRV 10 5 5060 sip.example.com.
@ CAA 0 issue "letsencrypt.org"
ptr PTR host.example.net.
other.org. A 192.0.2.9
_acme-challenge TXT "x"
$INCLUDE other.db
sub 30 A 192.0.2.3
x 1w2d A 192.0.2.4
`
	recs, skipped := ParseZoneText(text, "example.com")
	want := map[string]DNSRecord{
		"@ NS":          {Name: "@", Type: "NS", TTL: 3600, Value: "ns1.provider.net"},
		"@ MX":          {Name: "@", Type: "MX", TTL: 3600, Priority: 10, Value: "mail.example.com"},
		"@ A":           {Name: "@", Type: "A", TTL: 300, Value: "192.0.2.1"},
		"www CNAME":     {Name: "www", Type: "CNAME", TTL: 3600, Value: "@"},
		"mail A":        {Name: "mail", Type: "A", TTL: 3600, Value: "192.0.2.2"},
		"mail AAAA":     {Name: "mail", Type: "AAAA", TTL: 3600, Value: "2001:db8::2"},
		"_dmarc TXT":    {Name: "_dmarc", Type: "TXT", TTL: 3600, Value: "v=DMARC1; p=none"},
		"long TXT":      {Name: "long", Type: "TXT", TTL: 3600, Value: `part one part "two"`},
		"_sip._tcp SRV": {Name: "_sip._tcp", Type: "SRV", TTL: 3600, Priority: 10, Weight: 5, Port: 5060, Value: "sip.example.com"},
		"@ CAA":         {Name: "@", Type: "CAA", TTL: 3600, Value: "issue letsencrypt.org"},
		"sub A":         {Name: "sub", Type: "A", TTL: 60, Value: "192.0.2.3"},
		"x A":           {Name: "x", Type: "A", TTL: 604800, Value: "192.0.2.4"},
	}
	got := map[string]DNSRecord{}
	for _, r := range recs {
		got[r.Name+" "+r.Type] = r
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s: got %+v, want %+v", k, got[k], w)
		}
	}
	if len(recs) != len(want) {
		t.Errorf("got %d records: %+v", len(recs), recs)
	}
	reasons := map[string]int{}
	for _, s := range skipped {
		reasons[s.Reason]++
	}
	if reasons[SkipUnsupported] != 1 || reasons[SkipOutside] != 1 || reasons[SkipACME] != 1 || reasons[SkipDirective] != 1 {
		t.Errorf("skipped: %+v", skipped)
	}
}

func TestParseDigOutput(t *testing.T) {
	text := `example.com.		3600	IN	SOA	ns1.example.com. h.example.com. 1 2 3 4 5
example.com.		3600	IN	A	192.0.2.1
www.example.com.	300	IN	CNAME	example.com.
example.com.		3600	IN	TXT	"v=spf1 " "mx -all"
`
	recs, skipped := ParseZoneText(text, "example.com.")
	if len(recs) != 3 || len(skipped) != 0 {
		t.Fatalf("%+v %+v", recs, skipped)
	}
	if recs[1].Value != "@" || recs[2].Value != "v=spf1 mx -all" {
		t.Errorf("%+v", recs)
	}
}

func TestParseTTL(t *testing.T) {
	for in, want := range map[string]int{"3600": 3600, "1h": 3600, "1h30m": 5400, "2W": 1209600, "1d1s": 86401} {
		if v, ok := parseTTL(in); !ok || v != want {
			t.Errorf("%s: %d %v", in, v, ok)
		}
	}
	for _, in := range []string{"", "h", "1x", "A", "IN", "10h5"} {
		if _, ok := parseTTL(in); ok {
			t.Errorf("%s accepted", in)
		}
	}
}
