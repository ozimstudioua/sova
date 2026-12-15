package panel

import (
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"

	"sova/internal/agent"
)

// pmaProxy serves phpMyAdmin at /phpmyadmin/ to signed-in panel users only.
// phpMyAdmin itself listens on loopback; its own login (database user and
// password) still applies, so a panel user reaches only their databases.
func (s *Server) pmaProxy() http.Handler {
	target := &url.URL{Scheme: "http", Host: agent.PMAListen}
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Host = pr.In.Host
			pr.SetXForwarded()
			port := "443"
			if _, p, err := net.SplitHostPort(pr.In.Host); err == nil {
				port = p
			} else if s.cfg.InsecureHTTP {
				port = "80"
			}
			pr.Out.Header.Set("X-Forwarded-Port", port)
			// The panel's session cookie never reaches PHP.
			var keep []string
			for _, c := range pr.In.Cookies() {
				if c.Name != cookieName {
					keep = append(keep, c.Name+"="+c.Value)
				}
			}
			pr.Out.Header.Del("Cookie")
			if len(keep) > 0 {
				pr.Out.Header.Set("Cookie", strings.Join(keep, "; "))
			}
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			http.Error(w, "phpMyAdmin is not available: install it on the Databases page.", http.StatusBadGateway)
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, _, pending, err := s.lookupSession(r); err != nil || pending || u.Guest && !s.guestHasDatabases(u) {
			http.Redirect(w, r, "/?next=/databases", http.StatusFound)
			return
		}
		longTransfer(w) // imports and exports can be large
		rp.ServeHTTP(w, r)
	})
}

// webmailProxy serves Roundcube at /webmail/. It is open to anyone:
// Roundcube asks for a mailbox and its password. The panel's cookies never
// reach it.
func (s *Server) webmailProxy() http.Handler {
	target := &url.URL{Scheme: "http", Host: agent.RCListen}
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Host = pr.In.Host
			pr.SetXForwarded()
			var keep []string
			for _, c := range pr.In.Cookies() {
				if c.Name != cookieName && c.Name != adminCookie {
					keep = append(keep, c.Name+"="+c.Value)
				}
			}
			pr.Out.Header.Del("Cookie")
			if len(keep) > 0 {
				pr.Out.Header.Set("Cookie", strings.Join(keep, "; "))
			}
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			http.Error(w, "Webmail is not available.", http.StatusBadGateway)
		},
	}
	return rp
}
