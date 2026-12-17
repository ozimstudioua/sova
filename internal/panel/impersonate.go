package panel

import (
	"crypto/subtle"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"time"

	"sova/internal/auth"
)

// "Sign in as": an administrator opens a session as another (non-admin)
// user. The administrator's own session stays alive; its token waits in a
// separate cookie so "Back to my account" needs no new sign-in. Everything
// done meanwhile is audited as "admin → user".

const (
	adminCookie      = "sova_admin"
	impersonationTTL = 2 * time.Hour
)

func (s *Server) setAdminCookie(w http.ResponseWriter, token string, maxAge time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name: adminCookie, Value: token, Path: "/api/auth/",
		MaxAge: int(maxAge.Seconds()), HttpOnly: true,
		Secure: !s.cfg.InsecureHTTP, SameSite: http.SameSiteStrictMode,
	})
}

func (s *Server) handleImpersonate(w http.ResponseWriter, r *http.Request) {
	admin := userFrom(r)
	if admin.Impersonator != "" {
		apiError(w, 409, "impersonating")
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	t, err := scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE id = ? AND trashed = 0`, id))
	if err != nil {
		apiError(w, 404, "not_found")
		return
	}
	if t.IsAdmin() || t.ID == admin.ID {
		apiError(w, 400, "impersonate_admin")
		return
	}
	if t.Status != "active" {
		apiError(w, 400, "user_disabled")
		return
	}
	c, err := r.Cookie(cookieName)
	if err != nil {
		apiError(w, 401, "unauthorized")
		return
	}
	token, hash := auth.NewToken()
	ua := r.UserAgent()
	if len(ua) > 300 {
		ua = ua[:300]
	}
	if _, err := s.db.Exec(`INSERT INTO sessions (token_hash, user_id, expires_at, ip, user_agent, impersonator_id, parent_hash) VALUES (?,?,?,?,?,?,?)`,
		hash, t.ID, time.Now().Add(impersonationTTL).Unix(), clientIP(r), ua, admin.ID, sessionFrom(r)); err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.setAdminCookie(w, c.Value, sessionTTL)
	s.setSessionCookie(w, token, impersonationTTL)
	s.audit(r, admin, "user.impersonate", t.Login, true, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// handleImpersonateEnd returns to the administrator's own session.
func (s *Server) handleImpersonateEnd(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	if u.Impersonator == "" {
		apiError(w, 400, "not_impersonating")
		return
	}
	var parent string
	err := s.db.QueryRow(`DELETE FROM sessions WHERE token_hash = ? RETURNING parent_hash`, sessionFrom(r)).Scan(&parent)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, u, "user.impersonate_end", u.Login, true, "")
	c, err := r.Cookie(adminCookie)
	var n int
	if err == nil && subtle.ConstantTimeCompare([]byte(auth.HashToken(c.Value)), []byte(parent)) == 1 {
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM sessions WHERE token_hash = ? AND expires_at > ? AND mfa_pending = 0`, parent, time.Now().Unix()).Scan(&n)
	}
	s.setAdminCookie(w, "", -time.Second)
	if n == 0 {
		// The administrator's session is gone: sign in again.
		s.setSessionCookie(w, "", -time.Second)
		writeJSON(w, 200, map[string]bool{"ok": true, "signed_out": true})
		return
	}
	s.setSessionCookie(w, c.Value, sessionTTL)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// noImpersonation guards actions an administrator must not take in someone
// else's name: their password, two-factor setup and sessions.
func noImpersonation(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if userFrom(r).Impersonator != "" {
			apiError(w, 403, "impersonating")
			return
		}
		next(w, r)
	}
}
