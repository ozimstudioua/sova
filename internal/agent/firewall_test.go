package agent

import (
	"net/netip"
	"strings"
	"testing"
)

func TestFirewallRules(t *testing.T) {
	bad := []FWRule{
		{Action: "allow", Proto: "tcp"},                     // opens everything
		{Action: "allow", Proto: "tcp", Ports: "0"},         // port 0
		{Action: "allow", Proto: "tcp", Ports: "90-80"},     // reversed
		{Action: "allow", Proto: "icmp", Ports: "80"},       // ports on icmp
		{Action: "deny", Proto: "tcp", Source: "1.2.3.4/8"}, // host bits
		{Action: "drop", Proto: "tcp", Ports: "1"},
		{Action: "allow", Proto: "tcp", Ports: "80; drop"},
		{Action: "allow", Proto: "sctp", Ports: "80"},
	}
	for _, r := range bad {
		if r.Validate() == nil {
			t.Errorf("accepted %+v", r)
		}
	}
	spec := FWSpec{Enabled: true, Policy: "drop", Rules: []FWRule{
		{Action: "deny", Proto: "any", Source: "203.0.113.0/24"},
		{Action: "allow", Proto: "tcp", Ports: "22,8888"},
		{Action: "allow", Proto: "both", Ports: "53"},
		{Action: "allow", Proto: "tcp", Ports: "3306", Source: "2001:db8::/32"},
	}}
	out, err := spec.Render()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"policy drop;", "ip saddr 203.0.113.0/24 counter drop comment \"r0\"", "meta l4proto tcp th dport { 22, 8888 } counter accept", "ip6 saddr 2001:db8::/32 meta l4proto tcp th dport { 3306 }"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	ip := netip.MustParseAddr
	cases := []struct {
		ip    string
		proto string
		port  int
		ok    bool
	}{
		{"198.51.100.7", "tcp", 22, true},
		{"203.0.113.9", "tcp", 22, false},
		{"198.51.100.7", "tcp", 3306, false},
		{"2001:db8::1", "tcp", 3306, true},
		{"198.51.100.7", "udp", 53, true},
		{"::ffff:203.0.113.9", "tcp", 8888, false},
	}
	for _, c := range cases {
		if got := spec.Allows(ip(c.ip), c.proto, c.port); got != c.ok {
			t.Errorf("%s %s/%d = %v", c.ip, c.proto, c.port, got)
		}
	}
	hits := parseHits([]byte(`{"nftables":[{"rule":{"comment":"r1","expr":[{"counter":{"packets":7,"bytes":1}},{"accept":null}]}}]}`))
	if len(hits) != 2 || hits[1] != 7 {
		t.Errorf("hits %v", hits)
	}
}

func TestMigrateHashes(t *testing.T) {
	for _, h := range []string{"$y$j9T$abcdefghijklmnop$ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789abcdef", "$6$saltsalt$" + strings.Repeat("a", 86)} {
		if !ValidCryptHash(h) {
			t.Errorf("rejected %q", h)
		}
	}
	for _, h := range []string{"", "!", "*", "$y$x:y", "plain", "$6$salt$a b"} {
		if ValidCryptHash(h) {
			t.Errorf("accepted %q", h)
		}
	}
	if !validDBAuth("mysql", DBAuth{Plugin: "mysql_native_password", Hash: "*A2039E8CC139A1234567890ABCDEF1234567890A"}) ||
		validDBAuth("mysql", DBAuth{Plugin: "unix_socket", Hash: "x"}) ||
		validDBAuth("mysql", DBAuth{Plugin: "ed25519", Hash: "a' OR 1"}) {
		t.Error("mysql auth check")
	}
	if !validDBAuth("pgsql", DBAuth{Hash: "SCRAM-SHA-256$4096:c2FsdA==$c3RvcmVk:c2VydmVy"}) || validDBAuth("pgsql", DBAuth{Hash: "secret'"}) {
		t.Error("pgsql auth check")
	}
}

func TestFirewallDecode(t *testing.T) {
	for _, raw := range []string{
		`null`, `{}`, `{"enable":true}`, `{"enabled":null}`, `{"enabled":"false"}`,
		`{"enabled":false,"typo":true}`, `{"enabled":false} {}`,
		`{"enabled":true,"rules":[{"port":"443"}]}`,
	} {
		if _, err := decodeFWSpec([]byte(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	off, err := decodeFWSpec([]byte(`{"enabled":false}`))
	if err != nil || off.Enabled {
		t.Fatalf("explicit disable: %+v, %v", off, err)
	}
	on, err := decodeFWSpec([]byte(`{"enabled":true,"policy":"drop","rules":[{"action":"allow","proto":"tcp","ports":"443"}],"confirm":true,"db_remote":true}`))
	if err != nil || !on.Enabled || !on.Confirm || !on.DBRemote || on.Policy != "drop" || len(on.Rules) != 1 || on.Rules[0].Ports != "443" {
		t.Fatalf("enable: %+v, %v", on, err)
	}
}
