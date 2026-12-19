package panel

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestScanSite(t *testing.T) {
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Path)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		page := map[string]string{
			"/": `<title>Home</title><form role="search"><input name="x"></form><a href="/about">a</a><a href="/register?ref=1">r</a><a href="/admin/">x</a>
				<a href="/logout">x</a><a href="/logo.png">x</a><a href="https://other.test/">x</a><a href="/old">x</a><a href="https://www.a.test/talk">t</a>`,
			"/about":    `<title>About</title><form><input name="q"></form>`,
			"/register": `<title>Sign up</title><form><input type="email" name="email"></form>`,
			"/talk":     `<title>Talk</title><form><textarea name="message"></textarea></form>`,
		}
		if r.URL.Path == "/old" {
			http.Redirect(w, r, "http://other.test/in", http.StatusFound)
			return
		}
		io.WriteString(w, page[r.URL.Path])
	}))
	defer srv.Close()
	c := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}}}
	got := walkSite(context.Background(), c, "http", "a.test")
	want := []scannedPage{{"/", "Home", false, true}, {"/register", "Sign up", true, true}, {"/talk", "Talk", true, true}, {"/about", "About", false, false}}
	if len(got) != len(want) {
		t.Fatal(got, asked)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Error(got[i], want[i])
		}
	}
	for _, p := range asked {
		if p == "/admin/" || p == "/logout" || p == "/in" {
			t.Error("asked for", p)
		}
	}
}
