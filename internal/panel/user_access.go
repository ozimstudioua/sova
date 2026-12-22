package panel

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"

	"sova/internal/auth"
)

// handleUserSendAccess gives a user a new panel password and mails it to
// them with the panel's address and their login. Their sessions end: the
// old password no longer opens the panel.
func (s *Server) handleUserSendAccess(w http.ResponseWriter, r *http.Request) {
	admin := userFrom(r)
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	u, err := scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE id = ? AND trashed = 0`, id))
	if err != nil {
		apiError(w, 404, "not_found")
		return
	}
	if admin.ViaToken && u.IsAdmin() {
		apiError(w, 403, "token_forbidden")
		return
	}
	if u.ID == admin.ID || u.Guest {
		apiError(w, 400, "bad_request")
		return
	}
	if u.Email == "" {
		apiError(w, 409, "access_no_email")
		return
	}
	if !s.canMail() {
		apiError(w, 409, "mail_send_failed", "mail is not set up on this server")
		return
	}
	if s.mailFrom() == "" {
		apiError(w, 409, "mail_no_sender")
		return
	}
	pw := genPassword()
	hash, err := auth.HashPassword(pw)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	err = s.inTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE users SET password_hash = ?, password_changed_at = unixepoch() WHERE id = ? AND trashed = 0`, hash, u.ID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return errChanged
		}
		_, err = tx.Exec(`DELETE FROM sessions WHERE user_id = ?`, u.ID)
		return err
	})
	if errors.Is(err, errChanged) {
		apiError(w, 404, "not_found")
		return
	}
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	if err := s.mailAccessLetter("", u.Login, u.Email, pw, false); err != nil {
		// Stored and not delivered: shown once, to pass on by hand.
		s.audit(r, admin, "user.send_access", u.Login, false, err.Error())
		writeJSON(w, 200, map[string]any{"mailed": false, "password": pw, "error": err.Error()})
		return
	}
	s.audit(r, admin, "user.send_access", u.Login, true, u.Email)
	writeJSON(w, 200, map[string]any{"mailed": true, "email": u.Email})
}
