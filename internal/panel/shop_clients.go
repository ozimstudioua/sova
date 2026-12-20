package panel

import (
	"database/sql"
	"net/http"
	"sova/internal/auth"
	"strings"
)

// Only expose customer fields. System access and quotas come from the shop plan.
func (s *Server) editShopClient(w http.ResponseWriter, r *http.Request, shop, id int64) {
	var in struct {
		Login, Password, Name, Email, Phone string
		Plan                                int64
		SendEmail                           bool `json:"send_email"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.Login = strings.ToLower(strings.TrimSpace(in.Login))
	if id == 0 && (!ValidLogin(in.Login) || !s.loginFreeForSystem(in.Login)) {
		apiError(w, 400, "invalid_login")
		return
	}
	if code := (&userInfo{Email: &in.Email, Phone: &in.Phone}).clean(); code != "" {
		apiError(w, 400, code)
		return
	}
	first, last := splitName(in.Name)
	var hash string
	if id == 0 || in.Password != "" {
		if e := auth.ValidatePassword(in.Password); e != nil {
			apiError(w, 400, e.Error())
			return
		}
		var err error
		hash, err = auth.HashPassword(in.Password)
		if err != nil {
			apiError(w, 500, "internal")
			return
		}
	}
	currency := s.billing().Currency
	now := nowLocal()
	u := userFrom(r)
	var issued int64
	err := s.inTx(func(tx *sql.Tx) error {
		if id > 0 {
			var login string
			if tx.QueryRow(`UPDATE users SET first_name=?,last_name=?,email=?,phone=? WHERE id=? AND shop=? AND role='user' AND guest=0 AND trashed=0 RETURNING login`, first, last, in.Email, in.Phone, id, shop).Scan(&login) != nil {
				return errChanged
			}
			in.Login = login
			if hash != "" {
				if _, e := tx.Exec("UPDATE users SET password_hash=?,password_changed_at=unixepoch() WHERE id=?", hash, id); e != nil {
					return e
				}
				_, e := tx.Exec("DELETE FROM sessions WHERE user_id=?", id)
				return e
			}
			return nil
		}
		p, err := scanHostingPlan(tx.QueryRow("SELECT "+planLimitCols+"WHERE id=? AND shop=? AND price>0", in.Plan, shop))
		if err != nil {
			return errPlan
		}
		res, err := tx.Exec(`INSERT INTO users(login,password_hash,role,email,plan_id,first_name,last_name,phone,shop)
   SELECT ?,?,'user',?,?,?,?,?,id FROM billing_shops WHERE id=? AND enabled=1 AND reseller=? AND capacity>(`+takenSeats+`)`, in.Login, hash, in.Email, p.ID, first, last, in.Phone, shop, u.ID, shop)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return errChanged
		}
		uid, _ := res.LastInsertId()
		issued, err = s.issueInvoiceTx(tx, invoiceSpec{user: uid, kind: "new", plan: p, months: 1, currency: currency, amount: p.Price, from: now.Unix(), to: now.AddDate(0, 1, 0).Unix()})
		return err
	})
	switch {
	case err == errChanged:
		apiError(w, 409, "changed")
	case err == errPlan:
		apiError(w, 400, "invalid_plan")
	case err != nil && strings.Contains(err.Error(), "UNIQUE"):
		apiError(w, 409, "login_taken")
	case err != nil:
		apiError(w, 500, "internal")
	default:
		s.audit(r, u, "billing.client", in.Login, true, "")
		if issued != 0 && in.SendEmail {
			if x, err := s.invoice(issued); err == nil {
				if rows := s.billingClients("AND u.id=? AND u.shop=?", x.UserID, shop); len(rows) == 1 {
					s.mailInvoice(r, rows[0], x)
					writeJSON(w, 200, x)
					return
				}
			}
			writeJSON(w, 200, map[string]any{"ok": true, "mail_status": "changed"})
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
	}
}

// A shop's client limit counts those whose hosting works. Somebody who
// registered and has not paid yet holds no place.
const takenSeats = `SELECT count(*) FROM users WHERE shop=? AND NOT (billing_suspended=1 AND paid_until=0)`

// noSeat reports that a first payment would take a client over the limit.
func (s *Server) noSeat(userID int64) bool {
	var shop int64
	if s.db.QueryRow(`SELECT shop FROM users WHERE id=? AND shop IS NOT NULL AND billing_suspended=1 AND paid_until=0`, userID).Scan(&shop) != nil {
		return false
	}
	var full bool
	_ = s.db.QueryRow(`SELECT capacity<=(`+takenSeats+`) FROM billing_shops WHERE id=?`, shop, shop).Scan(&full)
	return full
}
