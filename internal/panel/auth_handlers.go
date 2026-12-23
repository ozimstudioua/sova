package panel

import (
	"database/sql"
	"errors"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"sova/internal/auth"
	"sova/internal/buildinfo"
)

// newSession signs in a user whose password was checked against hashChecked.
// trust is the trusted device that stands in for the 2FA code, or "".
func (s *Server) newSession(w http.ResponseWriter, r *http.Request, userID int64, hashChecked string, mfaPending bool, trust string) error {
	token, hash := auth.NewToken()
	ttl := sessionTTL
	if mfaPending {
		ttl = 10 * time.Minute
	}
	ua := r.UserAgent()
	if len(ua) > 300 {
		ua = ua[:300]
	}
	// A password change or enabling MFA during Argon2 must invalidate this login.
	res, err := s.db.Exec(`INSERT INTO sessions (token_hash, user_id, mfa_pending, expires_at, ip, user_agent) SELECT ?,id,?,?,?,? FROM users WHERE id=? AND status='active' AND password_hash=?
		AND (totp_enabled=? OR (totp_enabled=1 AND EXISTS (SELECT 1 FROM trusted_devices d WHERE d.token_hash=? AND d.user_id=users.id AND d.expires_at>unixepoch())))`,
		hash, mfaPending, time.Now().Add(ttl).Unix(), clientIP(r), ua, userID, hashChecked, mfaPending, trust)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errChanged
	}
	s.setSessionCookie(w, token, ttl)
	return nil
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var in struct{ Login, Password string }
	if !readJSON(w, r, &in) {
		return
	}
	ip := clientIP(r)
	login := strings.TrimSpace(in.Login)
	if len(login) > 32 {
		apiError(w, http.StatusUnauthorized, "invalid_credentials")
		return
	}
	// A substring must not retain the whole request buffer in the limiter.
	login = strings.Clone(strings.ToLower(login))
	// A browser that signed in to this login before is not held back by
	// failures of others behind the same address.
	if blocked, wait := s.ipLimit.Blocked(limitKey(ip)); blocked && !s.knownDevice(r, login) {
		apiError(w, http.StatusTooManyRequests, "too_many_attempts", strconv.Itoa(int(wait.Seconds())))
		return
	}
	if blocked, wait := s.loginLimit.Blocked(login); blocked {
		apiError(w, http.StatusTooManyRequests, "too_many_attempts", strconv.Itoa(int(wait.Seconds())))
		return
	}

	var id int64
	var hash string
	var totp bool
	err := s.db.QueryRow(`SELECT id, password_hash, totp_enabled FROM users WHERE login = ? AND status = 'active'`, login).Scan(&id, &hash, &totp)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		apiError(w, 500, "internal")
		return
	}
	if !s.portalMember(r, id) {
		hash = ""
	}
	if !auth.CheckPasswordOrDummy(hash, in.Password) {
		s.ipLimit.Fail(limitKey(ip))
		s.loginLimit.Fail(login)
		s.audit(r, nil, "login", login, false, "bad credentials")
		apiError(w, http.StatusUnauthorized, "invalid_credentials")
		return
	}
	trust := ""
	if totp {
		trust = s.trustedDevice(r, id)
		totp = trust == ""
	}
	if err := s.newSession(w, r, id, hash, totp, trust); err != nil {
		if errors.Is(err, errChanged) {
			apiError(w, 401, "invalid_credentials")
			return
		}
		apiError(w, 500, "internal")
		return
	}
	if totp {
		writeJSON(w, 200, map[string]any{"totp_required": true})
		return
	}
	if trust != "" {
		_, _ = s.db.Exec(`UPDATE trusted_devices SET used_at = unixepoch(), ip = ?, user_agent = ? WHERE token_hash = ?`, clientIP(r), cutRunes(r.UserAgent(), 300), trust)
	}
	s.finishLogin(w, r, id, login)
}

func (s *Server) finishLogin(w http.ResponseWriter, r *http.Request, id int64, login string) {
	// Only the login's count: one good account must not let an address keep
	// guessing the passwords of others.
	s.loginLimit.Reset(login)
	s.setDeviceCookie(w, login)
	_, _ = s.db.Exec(`UPDATE users SET last_login_at = unixepoch() WHERE id = ?`, id)
	u, err := scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE id = ?`, id))
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.notifyLogin(u, clientIP(r), r.UserAgent())
	s.audit(r, u, "login", "", true, "")
	writeJSON(w, 200, map[string]any{"user": s.publicUser(u)})
}

// handleLoginTOTP completes a login started with a correct password.
func (s *Server) handleLoginTOTP(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Code  string
		Trust bool // do not ask this browser for a code for trustTTL
	}
	if !readJSON(w, r, &in) {
		return
	}
	u, hash, pending, err := s.lookupSession(r)
	if err != nil || !pending {
		apiError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	ip := clientIP(r)
	if blocked, wait := s.loginLimit.Blocked(u.Login); blocked {
		apiError(w, http.StatusTooManyRequests, "too_many_attempts", strconv.Itoa(int(wait.Seconds())))
		return
	}
	var secret string
	var lastStep int64
	if err := s.db.QueryRow(`SELECT totp_secret, totp_last_step FROM users WHERE id = ?`, u.ID).Scan(&secret, &lastStep); err != nil {
		apiError(w, 500, "internal")
		return
	}
	step, ok := auth.VerifyTOTP(secret, in.Code, time.Now(), lastStep)
	if !ok {
		s.ipLimit.Fail(limitKey(ip))
		s.loginLimit.Fail(u.Login)
		s.audit(r, u, "login.totp", "", false, "bad code")
		apiError(w, http.StatusUnauthorized, "invalid_code")
		return
	}
	token, fresh := auth.NewToken()
	err = s.completeTOTP(r, u.ID, hash, fresh, secret, step)
	if errors.Is(err, errChanged) {
		s.audit(r, u, "login.totp", "", false, "code or session no longer valid")
		apiError(w, http.StatusUnauthorized, "invalid_code")
		return
	}
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.setSessionCookie(w, token, sessionTTL)
	if in.Trust {
		// The sign-in itself is good; without the trust the code is asked again.
		if err := s.trustDevice(w, r, u.ID, fresh, secret); err != nil {
			s.log.Error("trust device", "err", err)
		} else {
			s.audit(r, u, "device.trust", "", true, "")
		}
	}
	s.finishLogin(w, r, u.ID, u.Login)
}

// Consume the code and rotate the pending session together. A concurrent
// revocation or change of secret must not issue a session.
func (s *Server) completeTOTP(r *http.Request, userID int64, hash, fresh, secret string, step int64) error {
	return s.inTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE users SET totp_last_step = ? WHERE id = ? AND totp_last_step < ?
			AND status = 'active' AND totp_enabled = 1 AND totp_secret = ?`, step, userID, step, secret)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return errChanged
		}
		res, err = tx.Exec(`UPDATE sessions SET token_hash=?, mfa_pending=0, created_at=unixepoch(),
			last_seen_at=unixepoch(), expires_at=?, ip=?, user_agent=?
			WHERE token_hash=? AND user_id=? AND mfa_pending=1 AND expires_at>unixepoch()`,
			fresh, time.Now().Add(sessionTTL).Unix(), clientIP(r), cutRunes(r.UserAgent(), 300), hash, userID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return errChanged
		}
		return nil
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil {
		h := auth.HashToken(c.Value)
		// Signing out while acting as someone ends the administrator's session
		// too. A session that could not be ended is still good: say so, and
		// leave the cookie to try again.
		if _, err := s.db.Exec(`DELETE FROM sessions WHERE token_hash = ?1 OR token_hash = (SELECT parent_hash FROM sessions WHERE token_hash = ?1)`, h); err != nil {
			s.log.Error("sign out", "err", err)
			apiError(w, 500, "internal")
			return
		}
	}
	s.setAdminCookie(w, "", -time.Second)
	s.setSessionCookie(w, "", -time.Second)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleSession(w http.ResponseWriter, r *http.Request) {
	info := map[string]any{"product": buildinfo.Name, "version": buildinfo.Version, "brand": s.branding().public(), "repo": buildinfo.Repo}
	u, _, pending, err := s.lookupSession(r)
	if err == nil && !pending {
		info["user"] = s.publicUser(u)
		if u.Guest {
			var can siteRights
			for _, g := range s.sharedWith(u) {
				can.Files, can.Databases = can.Files || g.Files, can.Databases || g.Databases
			}
			info["guest_can"] = can
		} else {
			info["menu"] = s.menuOf(u.ID)
			info["billing"] = s.billing().Enabled
			info["pays"] = s.resellerBill(u.ID) != nil
			info["modules"] = s.activeModules(u)
			// Behind a subdomain nobody remembers the address DNS records need.
			info["ip"], info["ip6"] = detectIPs()
		}
		if v := availableUpdate(); v != "" && u.Role == "admin" {
			info["update"] = v
		}
	}
	if err == nil && pending {
		info["totp_required"] = true
	}
	writeJSON(w, 200, info)
}

// ---- profile ----

func (s *Server) handleProfileUpdate(w http.ResponseWriter, r *http.Request) {
	var in userInfo
	if !readJSON(w, r, &in) {
		return
	}
	u := userFrom(r)
	if code := in.clean(); code != "" {
		apiError(w, 400, code)
		return
	}
	if cols, args := in.sets(); len(cols) > 0 {
		if _, err := s.db.Exec(`UPDATE users SET `+strings.Join(cols, " = ?, ")+` = ? WHERE id = ?`, append(args, u.ID)...); err != nil {
			apiError(w, 500, "internal")
			return
		}
	}
	nu, _ := scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE id = ?`, u.ID))
	writeJSON(w, 200, map[string]any{"user": s.publicUser(nu)})
}

func (s *Server) handleProfilePassword(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	u := userFrom(r)
	var hash string
	if err := s.db.QueryRow(`SELECT password_hash FROM users WHERE id = ?`, u.ID).Scan(&hash); err != nil {
		apiError(w, 500, "internal")
		return
	}
	if !auth.CheckPassword(hash, in.Current) {
		s.audit(r, u, "password.change", "", false, "wrong current password")
		apiError(w, 400, "wrong_password")
		return
	}
	if err := auth.ValidatePassword(in.New); err != nil {
		apiError(w, 400, err.Error())
		return
	}
	nh, err := auth.HashPassword(in.New)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	// The new password and signing out every other session go together;
	// the hash read above must still be the one in place.
	err = s.inTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE users SET password_hash = ?, password_changed_at = unixepoch() WHERE id = ? AND password_hash = ?`, nh, u.ID, hash)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return errChanged
		}
		_, err = tx.Exec(`DELETE FROM sessions WHERE user_id = ? AND token_hash <> ?`, u.ID, sessionFrom(r))
		return err
	})
	if err != nil {
		s.audit(r, u, "password.change", "", false, err.Error())
		if err == errChanged {
			apiError(w, 409, "changed")
			return
		}
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, u, "password.change", "", true, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleTOTPSetup(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	if u.TOTPEnabled {
		apiError(w, 400, "totp_already_enabled")
		return
	}
	secret := auth.NewTOTPSecret()
	if _, err := s.db.Exec(`UPDATE users SET totp_pending = ? WHERE id = ? AND totp_enabled = 0`, secret, u.ID); err != nil {
		apiError(w, 500, "internal")
		return
	}
	writeJSON(w, 200, map[string]string{"secret": secret, "uri": auth.TOTPURI(buildinfo.Name, u.Login, secret)})
}

func (s *Server) handleTOTPEnable(w http.ResponseWriter, r *http.Request) {
	var in struct{ Code string }
	if !readJSON(w, r, &in) {
		return
	}
	u := userFrom(r)
	var pending string
	if err := s.db.QueryRow(`SELECT totp_pending FROM users WHERE id = ?`, u.ID).Scan(&pending); err != nil {
		apiError(w, 500, "internal")
		return
	}
	if pending == "" {
		apiError(w, 400, "totp_not_started")
		return
	}
	step, ok := auth.VerifyTOTP(pending, in.Code, time.Now(), 0)
	if !ok {
		apiError(w, 400, "invalid_code")
		return
	}
	// Only the secret just checked, and only once: another setup started
	// meanwhile must not become the active one.
	res, err := s.db.Exec(`UPDATE users SET totp_secret = ?, totp_pending = '', totp_enabled = 1, totp_last_step = ?
		WHERE id = ? AND totp_pending = ? AND totp_enabled = 0`, pending, step, u.ID, pending)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	if n, _ := res.RowsAffected(); n != 1 {
		apiError(w, 409, "totp_not_started")
		return
	}
	s.audit(r, u, "totp.enable", "", true, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleTOTPDisable(w http.ResponseWriter, r *http.Request) {
	var in struct{ Password string }
	if !readJSON(w, r, &in) {
		return
	}
	u := userFrom(r)
	var hash string
	if err := s.db.QueryRow(`SELECT password_hash FROM users WHERE id = ?`, u.ID).Scan(&hash); err != nil {
		apiError(w, 500, "internal")
		return
	}
	if !auth.CheckPassword(hash, in.Password) {
		s.audit(r, u, "totp.disable", "", false, "wrong password")
		apiError(w, 400, "wrong_password")
		return
	}
	if _, err := s.db.Exec(`UPDATE users SET totp_enabled = 0, totp_secret = '', totp_pending = '' WHERE id = ?`, u.ID); err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, u, "totp.disable", "", true, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

type sessionInfo struct {
	ID        string `json:"id"` // first 16 hex chars of the token hash
	Current   bool   `json:"current"`
	CreatedAt int64  `json:"created_at"`
	LastSeen  int64  `json:"last_seen_at"`
	IP        string `json:"ip"`
	UserAgent string `json:"user_agent"`
}

func (s *Server) handleSessions(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.Query(`SELECT token_hash, created_at, last_seen_at, ip, user_agent FROM sessions
		WHERE user_id = ? AND mfa_pending = 0 AND impersonator_id IS NULL AND expires_at > unixepoch() ORDER BY last_seen_at DESC`, userFrom(r).ID)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	defer rows.Close()
	cur := sessionFrom(r)
	list := []sessionInfo{}
	for rows.Next() {
		var si sessionInfo
		var hash string
		if rows.Scan(&hash, &si.CreatedAt, &si.LastSeen, &si.IP, &si.UserAgent) == nil {
			si.ID, si.Current = hash[:16], hash == cur
			list = append(list, si)
		}
	}
	writeJSON(w, 200, list)
}

func (s *Server) handleSessionRevoke(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if len(id) != 16 {
		apiError(w, 400, "bad_request")
		return
	}
	res, err := s.db.Exec(`DELETE FROM sessions WHERE user_id = ? AND substr(token_hash, 1, 16) = ?`, userFrom(r).ID, id)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		apiError(w, 404, "not_found")
		return
	}
	s.audit(r, userFrom(r), "session.revoke", id, true, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// limitKey is what the address limit counts by: an IPv6 /64, since anyone
// holding one can use every address in it.
func limitKey(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	if a.Unmap().Is4() {
		return a.Unmap().String()
	}
	p, err := a.Prefix(64)
	if err != nil {
		return ip
	}
	return p.String()
}
