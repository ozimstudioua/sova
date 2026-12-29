package agent

import (
	"net/netip"
	"strings"
	"testing"
)

func TestShieldSpared(t *testing.T) {
	own := []netip.Addr{netip.MustParseAddr("198.51.100.7")}
	for ip, want := range map[string]string{"127.0.0.1": "local", "::1": "local", "10.1.2.3": "local", "fe80::1": "local", "0.0.0.0": "local", "198.51.100.7": "own",
		"203.0.113.9": "ignored", "2001:db8::5": "ignored", "203.0.114.9": "", "2001:db9::5": ""} {
		if got := spared(netip.MustParseAddr(ip), []string{"203.0.113.0/24", "2001:db8::/32"}, own); got != want {
			t.Errorf("%s: %q, want %q", ip, got, want)
		}
	}
}

func TestShieldJail(t *testing.T) {
	c := DefaultF2BConfig()
	if strings.Contains(renderF2B(c, nil, true), shieldJail) {
		t.Fatal("a jail nobody asked for")
	}
	c.Shield = true
	if out := renderF2B(c, nil, true); !strings.Contains(out, "[sova-shield]\nenabled = true\n") || !strings.Contains(out, "sova-nginx-deny[name=sova-shield]") {
		t.Fatal(out)
	}
	// Beside rules of the server's own a setting may stand in the section once.
	c.Beside = true
	_, sec, _ := strings.Cut(renderF2B(c, nil, false), "[sova-shield]\n")
	sec, _, _ = strings.Cut(sec, "\n[")
	seen := map[string]bool{}
	for _, l := range strings.Split(strings.TrimSpace(sec), "\n") {
		k, _, _ := strings.Cut(l, " = ")
		if seen[k] {
			t.Errorf("%s twice: %s", k, sec)
		}
		seen[k] = true
	}
}
