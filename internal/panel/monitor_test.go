package panel

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"

	"sova/internal/store"
)

func TestCheckSite(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := &Server{db: db}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("x") == "" && r.Host[:4] == "fail" {
			w.WriteHeader(500)
		}
	}))
	defer srv.Close()
	port := mustPort(t, srv.URL)
	c := s.monitorClient()
	ctx := context.Background()

	// httptest's certificate names example.com; the client dials 127.0.0.1.
	if _, _, err := checkSite(ctx, c, monitorTarget{domain: "example.com:" + port, https: true}); err != nil {
		t.Errorf("working site: %v", err)
	}
	if _, _, err := checkSite(ctx, c, monitorTarget{domain: "other.test:" + port, https: true}); err == nil || shortReason(err) != "certificate is not valid for the site" {
		t.Errorf("wrong name: %v (%s)", err, shortReason(err))
	}
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(502) }))
	defer plain.Close()
	if code, _, err := checkSite(ctx, c, monitorTarget{domain: "site.test:" + mustPort(t, plain.URL)}); err == nil || code != 502 {
		t.Errorf("502: code %d err %v", code, err)
	}
	if _, _, err := checkSite(ctx, c, monitorTarget{domain: "site.test:1"}); err == nil || shortReason(err) != "web server does not accept connections" {
		t.Errorf("closed port: %v (%s)", err, shortReason(err))
	}
}

func mustPort(t *testing.T, raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u.Port()
}

func TestRooted(t *testing.T) {
	for in, want := range map[string]string{"example.com": "example.com.", "example.com.": "example.com."} {
		if got := rooted(in); got != want {
			t.Errorf("rooted(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCloudflareAddresses(t *testing.T) {
	for ip, want := range map[string]bool{"104.21.58.155": true, "172.67.161.122": true, "2606:4700:3031::6815:3a9b": true,
		"::ffff:104.21.58.155": true, "172.80.0.1": false, "62.80.0.1": false, "2a01:4f8::1": false} {
		if isCloudflare(net.ParseIP(ip)) != want {
			t.Error(ip)
		}
	}
}

func TestMonitorRedirectPorts(t *testing.T) {
	check := (&Server{}).monitorClient().CheckRedirect
	first := httptest.NewRequest("GET", "http://example.org/", nil)
	for dest, ok := range map[string]bool{
		"https://www.example.org/": true, "http://example.org:80/test": true,
		"http://example.org:8888/": false, "https://other.example.org/": false,
	} {
		req := httptest.NewRequest("GET", dest, nil)
		if (check(req, []*http.Request{first}) == nil) != ok {
			t.Error(dest)
		}
	}
}
