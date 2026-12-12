package panel

import "testing"

func TestMissingRules(t *testing.T) {
	have := []FWRule{
		{Action: "allow", Proto: "tcp", Ports: "22", Source: "203.0.113.5", Enabled: true}, // SSH kept to one address
		{Action: "allow", Proto: "tcp", Ports: "80,443", Enabled: true},
		{Action: "allow", Proto: "tcp", Ports: "8888", Enabled: false}, // switched off: does not count
		{Action: "deny", Proto: "udp", Ports: "53", Enabled: true},     // a block does not count either
	}
	defaults := []FWRule{
		{Proto: "tcp", Ports: "22", Comment: "SSH"},
		{Proto: "tcp", Ports: "8888,8889", Comment: "SOVA"},
		{Proto: "tcp", Ports: "80,443", Comment: "HTTP"},
		{Proto: "icmp", Comment: "ping"},
		{Proto: "both", Ports: "53", Comment: "DNS"},
	}
	var got []string
	for _, r := range missingRules(have, defaults) {
		got = append(got, r.Comment)
	}
	if want := "SOVA ping DNS"; join(got) != want {
		t.Errorf("got %q, want %q", join(got), want)
	}
}

func join(s []string) string {
	out := ""
	for i, x := range s {
		if i > 0 {
			out += " "
		}
		out += x
	}
	return out
}
