package panel

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
)

var errNoSeat = errors.New("no free place in the shop")

// moveShopClient puts an existing client of the server under a reseller,
// on one of that reseller's plans, or (shop 0) back under the server owner
// without a plan. Sites, files and billing dates stay as they are: no
// invoice is issued, and a client the server did not bill is not billed now.
func (s *Server) moveShopClient(w http.ResponseWriter, r *http.Request, client int64) {
	var in struct {
		Shop int64 `json:"shop"`
		Plan int64 `json:"plan"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	var login string
	err := s.inTx(func(tx *sql.Tx) error {
		// A client, and never somebody who runs a shop himself.
		if err := tx.QueryRow(`SELECT login FROM users u WHERE id=? AND role='user' AND guest=0 AND trashed=0
 AND NOT EXISTS(SELECT 1 FROM billing_shops WHERE reseller=u.id AND removed=0)`, client).Scan(&login); err != nil {
			return errChanged
		}
		if in.Shop == 0 {
			res, err := tx.Exec(`UPDATE users SET shop=NULL,plan_id=NULL,shop_blocked=0 WHERE id=? AND shop IS NOT NULL`, client)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n != 1 {
				return errChanged
			}
			return nil
		}
		var ok bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM hosting_plans p JOIN billing_shops b ON b.id=p.shop
 WHERE p.id=? AND p.shop=? AND p.reseller=0 AND b.removed=0 AND b.reseller<>?)`, in.Plan, in.Shop, client).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return errPlan
		}
		// Somebody whose hosting works takes a place in the shop. A client of
		// another shop goes back to the server first.
		var inShop, full bool
		if err := tx.QueryRow(`SELECT u.shop IS NOT NULL, NOT (u.billing_suspended=1 AND u.paid_until=0)
 AND b.capacity<=(`+takenSeats+`) FROM users u, billing_shops b WHERE u.id=? AND b.id=?`, in.Shop, client, in.Shop).Scan(&inShop, &full); err != nil {
			return err
		}
		if inShop {
			return errChanged
		}
		if full {
			return errNoSeat
		}
		res, err := tx.Exec(`UPDATE users SET shop=?,plan_id=? WHERE id=? AND shop IS NULL`, in.Shop, in.Plan, client)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return errChanged
		}
		return nil
	})
	switch {
	case errors.Is(err, errChanged):
		apiError(w, 409, "changed")
	case errors.Is(err, errPlan):
		apiError(w, 400, "invalid_plan")
	case errors.Is(err, errNoSeat):
		apiError(w, 409, "reseller_target_limit")
	case err != nil:
		s.log.Warn("move client", "user", client, "err", err)
		apiError(w, 500, "internal")
	default:
		go s.planChanged(context.WithoutCancel(r.Context()))
		s.audit(r, userFrom(r), "billingpro.move", login, true, "shop="+strconv.FormatInt(in.Shop, 10)+" plan="+strconv.FormatInt(in.Plan, 10))
		writeJSON(w, 200, map[string]bool{"ok": true})
	}
}
