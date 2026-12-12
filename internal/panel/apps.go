package panel

import (
	"context"
	"net"
	"net/http"
	"strconv"
	"strings"
)

// phpMyAdmin and Roundcube are served on their own port: a browser treats
// it as another origin, so a script that gets into either of them (a
// malicious mail exploiting a Roundcube bug, say) cannot call the panel's API
// with the signed-in administrator's session. Cookies are not tied to ports,
// so the panel's session still reaches this port and is checked here, but
// it is never passed on to PHP.

func (s *Server) appsPort() int {
	if s.cfg.AppsListen != "" {
		_, p, _ := net.SplitHostPort(s.cfg.AppsListen)
		if n, _ := strconv.Atoi(p); n > 0 {
			return n
		}
	}
	return s.panelPort() + 1
}

func (s *Server) appsAddr() string {
	if s.cfg.AppsListen != "" {
		return s.cfg.AppsListen
	}
	host, _, _ := net.SplitHostPort(s.cfg.Listen)
	return net.JoinHostPort(host, strconv.Itoa(s.appsPort()))
}

// otherPort sends a request to the same path on the given port of this host.
func (s *Server) otherPort(port int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
		scheme := "https"
		if s.cfg.InsecureHTTP {
			scheme = "http"
		}
		u := scheme + "://" + host + ":" + strconv.Itoa(port) + r.URL.EscapedPath()
		if r.URL.RawQuery != "" {
			u += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, u, http.StatusFound)
	})
}

func (s *Server) appsRoutes() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/phpmyadmin/", s.pmaProxy())
	mux.Handle("/webmail/", s.webmailProxy())
	mux.Handle("/phpmyadmin", http.RedirectHandler("/phpmyadmin/", http.StatusMovedPermanently))
	mux.Handle("/webmail", http.RedirectHandler("/webmail/", http.StatusMovedPermanently))
	// Everything else, the API included, belongs to the panel's own port.
	mux.Handle("/", s.otherPort(s.panelPort()))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		// phpMyAdmin and Roundcube send their own policies.
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "SAMEORIGIN")
		h.Set("Referrer-Policy", "same-origin")
		if !s.cfg.InsecureHTTP {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		mux.ServeHTTP(w, r)
	})
}

// panelPorts is what the firewall's SOVA rule opens.
func (s *Server) panelPorts() string {
	return strconv.Itoa(s.panelPort()) + "," + strconv.Itoa(s.appsPort())
}

// openAppsPort adds the apps port to the firewall's SOVA rule of servers
// set up before it existed.
func (s *Server) openAppsPort(ctx context.Context) {
	res, err := s.db.Exec(`UPDATE firewall_rules SET ports = ? WHERE comment = 'SOVA' AND action = 'allow' AND ports = ?`,
		s.panelPorts(), strconv.Itoa(s.panelPort()))
	if err != nil {
		return
	}
	// Changed now, or changed by an earlier start that could not reach the
	// agent: applied until it is confirmed done.
	var done bool
	s.getSetting("apps_port_applied", &done)
	if n, _ := res.RowsAffected(); n > 0 {
		done = false
		_ = s.setSetting("apps_port_applied", false)
	}
	if done {
		return
	}
	if st := s.fwSettings(); st.Enabled {
		rules, err := s.fwRules()
		if err != nil || !s.fwKeepsPanel(rules) {
			s.log.Warn("firewall: opening the apps port: the rules could not be checked", "err", err)
			return
		}
		if err := s.agent.Call(ctx, "firewall.apply", s.fwSpec(st, rules), nil); err != nil {
			s.log.Warn("firewall: opening the apps port", "err", err)
			return
		}
	}
	_ = s.setSetting("apps_port_applied", true)
}
