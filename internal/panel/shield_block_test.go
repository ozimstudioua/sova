package panel

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

type fakeNames struct {
	names map[string]string // address: name
	addrs map[string]string // name: address
	err   error
}

func (f fakeNames) LookupAddr(_ context.Context, a string) ([]string, error) {
	if n := f.names[a]; n != "" {
		return []string{n}, nil
	}
	if f.err != nil {
		return nil, f.err
	}
	return nil, &net.DNSError{IsNotFound: true}
}

func (f fakeNames) LookupIPAddr(_ context.Context, n string) ([]net.IPAddr, error) {
	if a := f.addrs[n]; a != "" {
		return []net.IPAddr{{IP: net.ParseIP(a)}}, nil
	}
	return nil, &net.DNSError{IsNotFound: true}
}

func TestShieldBlock(t *testing.T) {
	s, f := twoClients(t)
	old := shieldResolver
	defer func() { shieldResolver = old; clear(shieldTargets.m) }()
	google := "66.249.74.38"
	shieldResolver = fakeNames{
		names: map[string]string{google: "crawl-66-249-74-38.googlebot.com.", "203.0.113.20": "crawl-1.googlebot.com.", "203.0.113.21": "x.googlebot.com.evil.example."},
		addrs: map[string]string{"crawl-66-249-74-38.googlebot.com.": google, "crawl-1.googlebot.com.": google},
	}
	s.must(t, "UPDATE sites SET status='active',enabled=1,mode='php_fpm',shield=0")
	s.must(t, `INSERT INTO sessions (token_hash, user_id, expires_at, ip) VALUES ('live', 1, unixepoch()+100, '203.0.113.30'), ('gone', 1, 1, '203.0.113.31')`)
	admin := &User{ID: 1, Role: "admin"}
	block := func(on bool, want int) {
		t.Helper()
		x := &Site{ID: 1, Domain: "anna.com"}
		_ = s.db.QueryRow("SELECT shield FROM sites WHERE id=1").Scan(&x.Shield)
		w := httptest.NewRecorder()
		s.shieldBlock(w, httptest.NewRequest("PUT", "/", nil), admin, x, on)
		if w.Code != want {
			t.Fatal(w.Code, w.Body)
		}
	}
	on := func() int { return s.num(t, "SELECT shield_block FROM sites WHERE id=1") }
	block(true, 400) // not watched
	s.must(t, "UPDATE sites SET shield=1 WHERE id=1")
	f.set("shield.guard", "f2b_off", nil)
	block(true, 409)
	if on() != 0 {
		t.Fatal("on without Fail2Ban")
	}
	f.set("shield.guard", "", nil)
	block(true, 200)
	if on() != 1 {
		t.Fatal("not on")
	}

	agents := "Mozilla/5.0 (compatible; Googlebot/2.1)"
	for ip, want := range map[string]bool{google: true, "203.0.113.20": false, "203.0.113.21": false, "203.0.113.30": true, "203.0.113.31": false, "172.67.1.1": true, "203.0.113.40": false} {
		if why := s.shieldSpared(context.Background(), netip.MustParseAddr(ip), agents); (why != "") != want {
			t.Errorf("%s: %q", ip, why)
		}
	}
	// DNS that does not answer: only who says it is a search engine is spared.
	shieldResolver = fakeNames{err: &net.DNSError{IsTimeout: true}}
	if a := netip.MustParseAddr("203.0.113.40"); !searchEngine(context.Background(), a, agents) || searchEngine(context.Background(), a, "curl/8") {
		t.Error("a silent DNS")
	}

	told := make(chan string, 4)
	module := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ IP string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		told <- r.URL.Path + " " + in.IP
	}))
	defer module.Close()
	moduleTransports.Store("shield", &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return net.Dial("tcp", module.Listener.Addr().String())
	}})
	defer moduleTransports.Delete("shield")
	s.shieldStop("1-5", "203.0.113.30", "x") // signed in
	f.set("shield.ban", "spared: ignored", nil)
	s.shieldStop("1-5", "203.0.113.41", "x")
	if len(told) != 0 {
		t.Fatal("the journal says of a ban there was not", <-told)
	}
	f.set("shield.ban", "", nil)
	s.shieldStop("1-5", "::ffff:203.0.113.40", "x")
	if len(told) != 1 {
		t.Fatal("the module is not told")
	}
	if got := <-told; got != "/site/1-5/banned ::ffff:203.0.113.40" {
		t.Fatal(got)
	}
	if l := f.all("shield.ban"); len(l) != 2 || !strings.Contains(l[1], `"203.0.113.40"`) {
		t.Fatal(l)
	}

	// The last site to block takes the jail with it.
	block(false, 200)
	if l := f.all("shield.guard"); on() != 0 || !strings.Contains(l[len(l)-1], "false") {
		t.Fatal(on(), l)
	}
}
