package panel

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestViaNginx(t *testing.T) {
	var got string
	portal := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = "portal" })
	h := viaNginx(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = clientIP(r) }), portal)
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("X-Real-IP", "203.0.113.9")
	req.Header.Set("X-Forwarded-Proto", "https")
	h.ServeHTTP(httptest.NewRecorder(), req)
	if got != "203.0.113.9" {
		t.Errorf("client ip %q", got)
	}
	got = ""
	req.Header.Set("X-Forwarded-Proto", "http")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if got != "" || w.Code != 403 {
		t.Errorf("plain http reached the panel: %d", w.Code)
	}
}

func TestViaNginxBilling(t *testing.T) {
	got := ""
	h := viaNginx(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { got = "panel" }),
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) { got = "portal" }))
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("X-Real-IP", "203.0.113.9")
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Sova-Site", "billing")
	h.ServeHTTP(httptest.NewRecorder(), req)
	if got != "portal" {
		t.Errorf("billing site served by %q", got)
	}
}

func TestPortalAPI(t *testing.T) {
	for _, c := range []struct {
		path, method string
		ok           bool
	}{
		{"/api/billing/me", "GET", true},
		{"/api/billing/invoices/5/claim", "POST", true},
		{"/api/billing/invoices/5/paid", "POST", false},
		{"/api/users", "GET", false},
		{"/api/firewall", "PUT", false},
		{"/api/billing", "GET", false},
	} {
		if portalAPI(c.path, c.method) != c.ok {
			t.Errorf("%s %s: want %v", c.method, c.path, c.ok)
		}
	}
}
