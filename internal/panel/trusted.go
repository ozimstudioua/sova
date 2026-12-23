package panel

import (
	"net/http"
	"strconv"
	"time"

	"sova/internal/auth"
)

// A trusted device signs in with the password alone: its owner entered a
// 2FA code there and asked not to be asked again. The trust has a fixed end
// and is dropped by a trigger when the password or 2FA changes.

const trustTTL = 30 * 24 * time.Hour

// One cookie per account, so that two accounts in one browser do not
// replace each other.
func trustCookie(userID int64) string { return "sova_trust_" + strconv.FormatInt(userID, 10) }

// trustedDevice returns the hash of the trust this request carries for the
// user, or "". It is checked again when the session is made.
func (s *Server) trustedDevice(r *http.Request, userID int64) string {
	c, err := r.Cookie(trustCookie(userID))
	if err != nil || c.Value == "" {
		return ""
	}
	hash := auth.HashToken(c.Value)
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM trusted_devices WHERE token_hash = ? AND user_id = ? AND expires_at > unixepoch()`, hash, userID).Scan(&n); err != nil || n == 0 {
		return ""
	}
	return hash
}

// trustDevice remembers this browser after a correct code. The session just
// made and the secret must still be good: a password or 2FA changed
// meanwhile must not leave a trusted device behind.
func (s *Server) trustDevice(w http.ResponseWriter, r *http.Request, userID int64, session, secret string) error {
	token, hash := auth.NewToken()
	res, err := s.db.Exec(`INSERT INTO trusted_devices (token_hash, user_id, expires_at, ip, user_agent)
		SELECT ?, u.id, ?, ?, ? FROM users u JOIN sessions s ON s.user_id = u.id AND s.token_hash = ? AND s.mfa_pending = 0
		WHERE u.id = ? AND u.status = 'active' AND u.totp_enabled = 1 AND u.totp_secret = ?`,
		hash, time.Now().Add(trustTTL).Unix(), clientIP(r), cutRunes(r.UserAgent(), 300), session, userID, secret)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errChanged
	}
	if c, err := r.Cookie(trustCookie(userID)); err == nil {
		_, _ = s.db.Exec(`DELETE FROM trusted_devices WHERE token_hash = ? AND user_id = ?`, auth.HashToken(c.Value), userID)
	}
	http.SetCookie(w, &http.Cookie{
		Name: trustCookie(userID), Value: token, Path: "/api/auth/", MaxAge: int(trustTTL.Seconds()),
		HttpOnly: true, Secure: !s.cfg.InsecureHTTP, SameSite: http.SameSiteStrictMode,
	})
	return nil
}

type trustedInfo struct {
	ID        string `json:"id"` // first 16 hex chars of the token hash
	CreatedAt int64  `json:"created_at"`
	UsedAt    int64  `json:"used_at"`
	ExpiresAt int64  `json:"expires_at"`
	IP        string `json:"ip"`
	UserAgent string `json:"user_agent"`
}

func (s *Server) handleTrustedDevices(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.Query(`SELECT substr(token_hash, 1, 16), created_at, used_at, expires_at, ip, user_agent FROM trusted_devices
		WHERE user_id = ? AND expires_at > unixepoch() ORDER BY used_at DESC`, userFrom(r).ID)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	defer rows.Close()
	list := []trustedInfo{}
	for rows.Next() {
		var d trustedInfo
		if err := rows.Scan(&d.ID, &d.CreatedAt, &d.UsedAt, &d.ExpiresAt, &d.IP, &d.UserAgent); err != nil {
			apiError(w, 500, "internal")
			return
		}
		list = append(list, d)
	}
	if rows.Err() != nil {
		apiError(w, 500, "internal")
		return
	}
	writeJSON(w, 200, list)
}

func (s *Server) handleTrustedDeviceRevoke(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if len(id) != 16 {
		apiError(w, 400, "bad_request")
		return
	}
	res, err := s.db.Exec(`DELETE FROM trusted_devices WHERE user_id = ? AND substr(token_hash, 1, 16) = ?`, userFrom(r).ID, id)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		apiError(w, 404, "not_found")
		return
	}
	s.audit(r, userFrom(r), "device.untrust", id, true, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}
