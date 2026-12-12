package panel

import (
	"net/http/httptest"
	"testing"
)

func TestTokenAllowedPath(t *testing.T) {
	for path, want := range map[string]bool{
		"/api/users":                true,
		"/api/users/5":              true,
		"/api/sites":                true,
		"/api/tokens":               false,
		"/api/tokens/3":             false,
		"/api/profile/password":     false,
		"/api/auth/impersonate/end": false,
		"/api/users/5/impersonate":  false,
		"/api/telegram":             false,
		"/api/update":               false,
		"/api/tokensx":              true, // only whole path parts count
	} {
		if got := tokenAllowedPath(httptest.NewRequest("GET", path, nil)); got != want {
			t.Errorf("%s: got %v", path, got)
		}
	}
}

func TestIPAllowed(t *testing.T) {
	for _, c := range []struct {
		list, ip string
		want     bool
	}{
		{"", "203.0.113.5", true},
		{"203.0.113.0/24", "203.0.113.5", true},
		{"203.0.113.0/24 2001:db8::/32", "2001:db8::1", true},
		{"203.0.113.0/24", "198.51.100.1", false},
		{"203.0.113.5", "::ffff:203.0.113.5", true},
		{"203.0.113.5", "bad", false},
	} {
		if got := ipAllowed(c.list, c.ip); got != c.want {
			t.Errorf("%q %s: got %v", c.list, c.ip, got)
		}
	}
}
