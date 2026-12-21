package panel

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"sova/internal/agent"
	"sova/internal/web"
)

// The panel on a domain of its own: a site in "panel" mode has nginx pass
// its requests to this socket. nginx has the certificate and the visitor's
// address; only nginx can reach the socket (see the agent's
// preparePanelWebDir), so its X-Real-IP is trusted here and nowhere else.

func (s *Server) servePanelWeb(ctx context.Context, h http.Handler) {
	portal := s.portalHandler(h)
	path := agent.PanelWebSocket
	if st, err := os.Stat(filepath.Dir(path)); err != nil || !st.IsDir() {
		return // an agent too old to make the folder
	}
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		s.log.Warn("panel web socket", "err", err)
		return
	}
	_ = os.Chmod(path, 0o660)
	srv := &http.Server{
		Handler:           viaNginx(h, portal, http.HandlerFunc(s.handleReplayPublic), http.HandlerFunc(s.handleShieldCopy)),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      120 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          slog.NewLogLogger(s.log.Handler(), slog.LevelWarn),
	}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		s.log.Warn("panel web socket", "err", err)
	}
}

const httpsOnlyPage = `<!DOCTYPE html><meta charset="utf-8"><title>SOVA</title>
<p style="font:16px system-ui;max-width:36rem;margin:3rem auto">Панель відкривається на цій адресі лише через HTTPS. Видайте сертифікат для цього сайту в панелі (Сайти → SSL).<br><br>The panel opens on this address over HTTPS only. Get a certificate for this site in the panel (Sites → SSL).</p>`

func viaNginx(h, portal, replay, shield http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip := net.ParseIP(r.Header.Get("X-Real-IP"))
		if ip == nil {
			http.Error(w, "bad gateway", http.StatusBadGateway)
			return
		}
		// The recorder of SOVA Replay, also of a site without HTTPS. nginx sets
		// the header for its two addresses only; no session is looked at.
		if r.Header.Get("X-Sova-Site") == "replay" {
			r.RemoteAddr = net.JoinHostPort(ip.String(), "0")
			replay.ServeHTTP(w, r)
			return
		}
		// Copies of requests for SOVA Shield, with the header set the same way.
		if r.Header.Get("X-Sova-Site") == "shield" {
			r.RemoteAddr = net.JoinHostPort(ip.String(), "0")
			shield.ServeHTTP(w, r)
			return
		}
		// Session cookies are Secure: over plain HTTP nobody could sign in.
		if r.Header.Get("X-Forwarded-Proto") != "https" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(httpsOnlyPage))
			return
		}
		r.RemoteAddr = net.JoinHostPort(ip.String(), "0")
		// nginx sets it per site, whatever the visitor sent.
		if r.Header.Get("X-Sova-Site") == "billing" {
			portal.ServeHTTP(w, r)
			return
		}
		// Only the private nginx socket terminates TLS at a managed panel site.
		// A request to the direct port cannot opt in by sending proxy headers.
		h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxPanelWeb, true)))
	})
}

// portalHandler serves the billing site: its page, the assets and the few
// calls it makes. Nothing of the panel's administration answers here.
func (s *Server) portalHandler(h http.Handler) http.Handler {
	page := s.secure(web.PortalHandler())
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		shop, err := s.portalShop(r.Host)
		if err != nil {
			apiError(w, 404, "billing_off")
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), shopContext{}, shop))
		if shop != 0 && bearerToken(r) != "" {
			apiError(w, 403, "forbidden")
			return
		}
		p := path.Clean(r.URL.Path)
		if p == "/custom.css" {
			s.secure(http.HandlerFunc(s.handlePortalCSS)).ServeHTTP(w, r)
			return
		}
		if shop != 0 && (p == "/api/brand/logo" || p == "/favicon.svg") {
			s.serveShopIcon(w, shop)
			return
		}
		if strings.HasPrefix(p, "/api/") || p == "/api" {
			if !portalAPI(p, r.Method) {
				apiError(w, 404, "not_found")
				return
			}
			h.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(p, "/hooks/pay/") {
			h.ServeHTTP(w, r)
			return
		}
		page.ServeHTTP(w, r)
	})
}
