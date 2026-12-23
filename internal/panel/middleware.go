package panel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"sova/internal/buildinfo"
	"strings"
	"time"

	"sova/internal/auth"
)

const (
	cookieName  = "sova_session"
	sessionTTL  = 7 * 24 * time.Hour // absolute lifetime
	sessionIdle = 12 * time.Hour     // logged out after this long without activity
)

type ctxKey int

const (
	ctxUser ctxKey = iota
	ctxSession
	ctxPanelWeb
)

// User is a panel account as the API exposes it.
type User struct {
	Reseller     *resellerSettings `json:"reseller,omitempty"`    // admin user list only
	ShopPlan     string            `json:"shop_plan,omitempty"`   // admin user list only
	ResellerOf   int64             `json:"reseller_of,omitempty"` // admin user list only: the reseller whose client this is
	ID           int64             `json:"id"`
	Login        string            `json:"login"`
	Role         string            `json:"role"`
	Status       string            `json:"status"`
	Email        string            `json:"email"`
	FirstName    string            `json:"first_name"`
	LastName     string            `json:"last_name"`
	Phone        string            `json:"phone"`
	Lang         string            `json:"lang"`
	TOTPEnabled  bool              `json:"totp_enabled"`
	CreatedAt    int64             `json:"created_at"`
	LastLoginAt  *int64            `json:"last_login_at"`
	PlanID       *int64            `json:"plan_id"`
	SSH          string            `json:"ssh"` // "": as in the plan; none, sftp, shell
	WordPress    string            `json:"wordpress"`
	Analytics    string            `json:"analytics"`
	Speed        string            `json:"speed"`
	DiskAnalyzer string            `json:"diskanalyzer"`
	Cloudflare   string            `json:"cloudflare"`
	Replay       string            `json:"replay"`
	DBDoctor     string            `json:"dbdoctor"`
	SiteAudit    string            `json:"siteaudit"`
	Antispam     string            `json:"antispam"`
	// Guest: made by an invitation to somebody's site, see share.go.
	Guest bool   `json:"guest"`
	AI    string `json:"ai"` // "": as in the plan; on, off

	// Impersonator is the administrator's login when they signed in as this user.
	Impersonator string `json:"impersonator,omitempty"`
	ViaToken     bool   `json:"-"`
	// What the token is limited to, see tokenRefusal.
	TokenReadOnly bool   `json:"-"`
	TokenSections string `json:"-"`
	// ClusterID is the node credential id, zero for ordinary API tokens.
	ClusterID int64 `json:"-"`
}

func (u *User) IsAdmin() bool { return u.Role == "admin" }

const userCols = `id, login, role, status, email, lang, totp_enabled, created_at, last_login_at, plan_id, first_name, last_name, phone, ssh, ai, wordpress, analytics, speed, diskanalyzer, cloudflare, guest, replay, dbdoctor, siteaudit, antispam`

// scanUser reads userCols; before are the columns selected ahead of them.
func scanUser(row interface{ Scan(...any) error }, before ...any) (*User, error) {
	var u User
	var last, plan sql.NullInt64
	if err := row.Scan(append(before, &u.ID, &u.Login, &u.Role, &u.Status, &u.Email, &u.Lang, &u.TOTPEnabled, &u.CreatedAt, &last, &plan, &u.FirstName, &u.LastName, &u.Phone, &u.SSH, &u.AI, &u.WordPress, &u.Analytics, &u.Speed, &u.DiskAnalyzer, &u.Cloudflare, &u.Guest, &u.Replay, &u.DBDoctor, &u.SiteAudit, &u.Antispam)...); err != nil {
		return nil, err
	}
	if plan.Valid {
		u.PlanID = &plan.Int64
	}
	if last.Valid {
		u.LastLoginAt = &last.Int64
	}
	return &u, nil
}

func userFrom(r *http.Request) *User     { return r.Context().Value(ctxUser).(*User) }
func sessionFrom(r *http.Request) string { v, _ := r.Context().Value(ctxSession).(string); return v }
func clientIP(r *http.Request) string {
	// The panel is reached directly; X-Forwarded-For is not trusted.
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// secure adds security headers and rejects cross-site state changes.
func (s *Server) secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		if strings.HasPrefix(r.URL.Path, "/phpmyadmin/") || strings.HasPrefix(r.URL.Path, "/webmail/") {
			// phpMyAdmin and Roundcube send their own policies; keep it same-origin and out of other sites' frames.
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("X-Frame-Options", "SAMEORIGIN")
			h.Set("Referrer-Policy", "same-origin")
			if !s.cfg.InsecureHTTP {
				h.Set("Strict-Transport-Security", "max-age=31536000")
			}
			next.ServeHTTP(w, r)
			return
		}
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		if !s.cfg.InsecureHTTP {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-store")
			// The page compares it with the version it started with and
			// offers a reload after an update.
			h.Set("X-Sova-Version", buildinfo.Version)
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				// A custom header cannot be sent cross-origin without a CORS
				// preflight, which we never allow: this blocks CSRF.
				// A bearer token is never sent by a browser on its own.
				if r.Header.Get("X-Sova") != "1" && bearerToken(r) == "" {
					apiError(w, http.StatusForbidden, "csrf")
					return
				}
				if o := r.Header.Get("Origin"); o != "" {
					if u, err := url.Parse(o); err != nil || u.Host != r.Host {
						apiError(w, http.StatusForbidden, "csrf")
						return
					}
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// lookupSession returns the user of a valid session cookie.
// mfaOK=false means the password was right but the TOTP step is still due.
func (s *Server) lookupSession(r *http.Request) (u *User, tokenHash string, mfaPending bool, err error) {
	c, err := r.Cookie(cookieName)
	if err != nil || c.Value == "" {
		return nil, "", false, errors.New("no session")
	}
	tokenHash = auth.HashToken(c.Value)
	now := time.Now().Unix()
	var lastSeen int64
	row := s.db.QueryRowContext(r.Context(), `
		SELECT s.mfa_pending, s.last_seen_at, COALESCE(a.login, ''), `+prefixed("u.", userCols)+`
		FROM sessions s JOIN users u ON u.id = s.user_id
		LEFT JOIN users a ON a.id = s.impersonator_id
		WHERE s.token_hash = ? AND s.expires_at > ? AND u.status = 'active'
		  AND (s.impersonator_id IS NULL OR (a.status = 'active' AND a.role = 'admin'
		       AND EXISTS (SELECT 1 FROM sessions p WHERE p.token_hash = s.parent_hash AND p.expires_at > ?)))`, tokenHash, now, now)
	var pending bool
	var impersonator string
	uu, err := scanUser(row, &pending, &lastSeen, &impersonator)
	if err != nil {
		return nil, "", false, err
	}
	if !s.portalMember(r, uu.ID) {
		return nil, "", false, errors.New("wrong portal")
	}
	uu.Impersonator = impersonator
	if now-lastSeen > int64(sessionIdle.Seconds()) {
		_, _ = s.db.Exec(`DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
		return nil, "", false, errors.New("idle")
	}
	if now-lastSeen > 60 {
		_, _ = s.db.Exec(`UPDATE sessions SET last_seen_at = ?, ip = ? WHERE token_hash = ?`, now, clientIP(r), tokenHash)
	}
	return uu, tokenHash, pending, nil
}

func prefixed(p, cols string) string {
	parts := strings.Split(cols, ",")
	for i, c := range parts {
		parts[i] = p + strings.TrimSpace(c)
	}
	return strings.Join(parts, ", ")
}

func (s *Server) authed(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tok := bearerToken(r); tok != "" {
			ip := limitKey(clientIP(r))
			if blocked, _ := s.tokenLimit.Blocked(ip); blocked {
				apiError(w, http.StatusTooManyRequests, "too_many_attempts")
				return
			}
			u, err := s.lookupToken(r, tok)
			if err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					s.tokenLimit.Fail(ip)
				}
				apiError(w, http.StatusUnauthorized, "unauthorized")
				return
			}
			if !tokenAllowedPath(r) || (u.ClusterID != 0) != strings.HasPrefix(r.URL.Path, "/api/cluster/") {
				apiError(w, http.StatusForbidden, "token_forbidden")
				return
			}
			if lacks := tokenRefusal(u, r); lacks != "" {
				apiError(w, http.StatusForbidden, "token_forbidden", lacks)
				return
			}
			next(w, r.WithContext(context.WithValue(r.Context(), ctxUser, u)))
			return
		}
		u, hash, pending, err := s.lookupSession(r)
		if err != nil || pending {
			apiError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		ctx := context.WithValue(r.Context(), ctxUser, u)
		ctx = context.WithValue(ctx, ctxSession, hash)
		next(w, r.WithContext(ctx))
	})
}

func (s *Server) adminOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !userFrom(r).IsAdmin() {
			apiError(w, http.StatusForbidden, "forbidden")
			return
		}
		next(w, r)
	}
}

func (s *Server) setSessionCookie(w http.ResponseWriter, token string, maxAge time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: token, Path: "/",
		MaxAge: int(maxAge.Seconds()), HttpOnly: true,
		Secure: !s.cfg.InsecureHTTP, SameSite: http.SameSiteStrictMode,
	})
}

// audit records who did what. ok=false entries record refused or failed attempts.
func (s *Server) audit(r *http.Request, u *User, action, target string, ok bool, details string) {
	var uid any
	login := ""
	if u != nil {
		uid, login = u.ID, u.Login
		if u.Impersonator != "" {
			login = u.Impersonator + " → " + u.Login
		}
		if u.ClusterID != 0 {
			login += " (Cluster)"
		} else if u.ViaToken {
			login += " (API)"
		}
	}
	if _, err := s.db.Exec(`INSERT INTO audit (user_id, login, ip, action, target, ok, details) VALUES (?,?,?,?,?,?,?)`,
		uid, login, clientIP(r), action, target, ok, details); err != nil {
		s.log.Error("audit", "err", err)
	}
}

// auditSystem records something that happened outside a web request (in the
// Telegram bot) on behalf of a user.
func (s *Server) auditSystem(uid int64, action, target string) {
	_, _ = s.db.Exec(`INSERT INTO audit (user_id, login, action, target) VALUES (?, (SELECT login FROM users WHERE id = ?), ?, ?)`, uid, uid, action, target)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// apiError answers with a stable machine code the UI translates.
func apiError(w http.ResponseWriter, status int, code string, msg ...string) {
	body := map[string]string{"error": code}
	if len(msg) > 0 {
		body["message"] = msg[0]
	}
	writeJSON(w, status, body)
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := decodeJSON(r.Body, v); err != nil {
		apiError(w, http.StatusBadRequest, "bad_request", err.Error())
		return false
	}
	return true
}

func decodeJSON(body io.Reader, v any) error {
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		if err != nil {
			return err
		}
		return errors.New("unexpected additional JSON value")
	}
	return nil
}
