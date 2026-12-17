package panel

import (
	"net/http"
	"net/netip"
	"testing"
)

func TestACMEPublicIP(t *testing.T) {
	for _, ip := range []string{
		"0.0.0.0", "127.0.0.1", "10.0.0.1", "172.20.0.1", "192.168.0.1",
		"169.254.169.254", "168.63.129.16", "100.100.100.200", "192.0.2.1",
		"198.18.0.1", "224.0.0.1", "240.0.0.1", "::", "::1", "fc00::1", "fe80::1",
		"::ffff:127.0.0.1", "::ffff:192.168.1.1", "64:ff9b::a00:1", "2002:7f00:1::",
		"2001:db8::1", "2606:4700:4700::1111%eth0",
	} {
		if acmePublicIP(netip.MustParseAddr(ip)) {
			t.Errorf("accepted %s", ip)
		}
	}
	for _, ip := range []string{"1.1.1.1", "::ffff:1.1.1.1", "2606:4700:4700::1111"} {
		if !acmePublicIP(netip.MustParseAddr(ip)) {
			t.Errorf("rejected %s", ip)
		}
	}
}

func TestACMECheckRedirect(t *testing.T) {
	const path = "/.well-known/acme-challenge/check"
	first, _ := http.NewRequest("GET", "http://example.com"+path, nil)
	for _, tc := range []struct {
		url   string
		allow bool
	}{
		{"https://example.com" + path, true},
		{"https://www.example.com:443" + path, true},
		{"http://example.com:81" + path, false},
		{"http://127.0.0.1" + path, false},
		{"http://[::1]" + path, false},
		{"https://user@example.com" + path, false},
		{"https://example.com/", false},
		{"http://example.com" + path + "?query", false},
	} {
		req, err := http.NewRequest("GET", tc.url, nil)
		if err != nil {
			t.Fatal(err)
		}
		if (acmeCheckRedirect(req, []*http.Request{first}) == nil) != tc.allow {
			t.Errorf("wrong redirect decision for %s", tc.url)
		}
	}
	if acmeCheckRedirect(first, make([]*http.Request, 11)) == nil {
		t.Error("allowed too many redirects")
	}
}
