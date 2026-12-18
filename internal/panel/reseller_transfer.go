package panel

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"
)

var errTransferRequired = errors.New("transfer reseller business first")
var errTransferSite = errors.New("billing site unavailable for transfer")
var errTransferLimit = errors.New("recipient plan limit")

// Run inside the same write transaction as removing the role or account.
// A suspended shop still has clients. A pending application also needs an owner.
func canRemoveReseller(tx *sql.Tx, user int64) error {
	var required bool
	err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM billing_shops b WHERE b.reseller=? AND
 (EXISTS(SELECT 1 FROM users WHERE shop=b.id) OR EXISTS(SELECT 1 FROM billing_orders WHERE shop=b.id AND status='new')))`, user).Scan(&required)
	if err != nil {
		return err
	}
	if required {
		return errTransferRequired
	}
	return nil
}

func removeReseller(tx *sql.Tx, user int64) error {
	if err := canRemoveReseller(tx, user); err != nil {
		return err
	}
	_, err := tx.Exec("UPDATE billing_shops SET enabled=0,removed=1 WHERE reseller=?", user)
	return err
}

// Keep the shop id, and therefore every subscription, payment and offer.
// Compare the owner as well as the shop id to reject stale admin forms.
func (s *Server) changeReseller(w http.ResponseWriter, r *http.Request, shop int64, action string) {
	var in struct {
		Owner, Target int64
		Login         string
	}
	if !readJSON(w, r, &in) {
		return
	}
	admin := userFrom(r)
	var site int64
	var previous string
	err := s.inTx(func(tx *sql.Tx) error {
		if err := tx.QueryRow(`SELECT u.login,coalesce(b.site,0) FROM billing_shops b JOIN users u ON u.id=b.reseller
 WHERE b.id=? AND b.reseller=? AND b.removed=0 AND u.trashed=0`, shop, in.Owner).Scan(&previous, &site); err != nil {
			return err
		}
		if action == "revoke" {
			return removeReseller(tx, in.Owner)
		}
		var maxSites, maxZones int
		if err := tx.QueryRow(`SELECT coalesce(p.sites,0),coalesce(p.dns_zones,0) FROM users u LEFT JOIN hosting_plans p ON p.id=u.plan_id
 WHERE u.id=? AND u.login=? AND u.role='user' AND u.status='active' AND u.guest=0 AND u.trashed=0 AND u.shop IS NULL
 AND NOT EXISTS(SELECT 1 FROM billing_shops WHERE reseller=u.id)`, in.Target, in.Login).Scan(&maxSites, &maxZones); err != nil {
			return err
		}
		if site != 0 {
			if err := s.moveStorefront(tx, admin, site, in.Owner, in.Target, in.Login, maxSites, maxZones); err != nil {
				return err
			}
		}
		_, err := tx.Exec("UPDATE billing_shops SET reseller=? WHERE id=? AND reseller=?", in.Target, shop, in.Owner)
		return err
	})
	switch {
	case errors.Is(err, errTransferRequired):
		apiError(w, 409, "reseller_transfer_required")
	case errors.Is(err, errTransferSite):
		apiError(w, 409, "reseller_site_busy")
	case errors.Is(err, errTransferLimit):
		apiError(w, 409, "reseller_target_limit")
	case errors.Is(err, sql.ErrNoRows), errors.Is(err, errChanged):
		apiError(w, 409, "changed")
	case err != nil:
		s.log.Warn("change reseller", "shop", shop, "err", err)
		apiError(w, 500, "internal")
	default:
		s.endResellerBill(in.Owner)
		s.syncResellerBills()
		if site != 0 && action == "transfer" {
			s.wakeFor("site.apply")
		}
		s.audit(r, admin, "billingpro."+action, strconv.FormatInt(shop, 10), true, previous+" "+in.Login)
		writeJSON(w, 200, map[string]bool{"ok": true})
	}
}

// A billing vhost serves the panel socket. Rebind just that vhost, never
// the source Linux account (which may hold other sites, keys and files).
func (s *Server) moveStorefront(tx *sql.Tx, admin *User, site, from, to int64, login string, maxSites, maxZones int) error {
	var domain string
	err := tx.QueryRow(`SELECT s.domain FROM sites s JOIN sysusers su ON su.id=s.sysuser_id
 WHERE s.id=? AND s.mode='billing' AND s.trashed=0 AND s.status!='deleting' AND su.panel_user_id=? AND su.trashed=0
 AND NOT EXISTS(SELECT 1 FROM tasks WHERE site_id=s.id AND status IN ('queued','running'))`, site, from).Scan(&domain)
	if errors.Is(err, sql.ErrNoRows) {
		return errTransferSite
	}
	if err != nil {
		return err
	}
	var count int
	if err := tx.QueryRow("SELECT count(*) FROM sites s JOIN sysusers su ON su.id=s.sysuser_id WHERE su.panel_user_id=? AND s.status!='deleting'", to).Scan(&count); err != nil {
		return err
	}
	if maxSites > 0 && count >= maxSites {
		return errTransferLimit
	}
	var sys int64
	err = tx.QueryRow("SELECT id FROM sysusers WHERE panel_user_id=? AND trashed=0 ORDER BY id LIMIT 1", to).Scan(&sys)
	if errors.Is(err, sql.ErrNoRows) {
		if !s.loginFreeForSystem(login) {
			return errTransferSite
		}
		err = tx.QueryRow("INSERT INTO sysusers(name,panel_user_id) VALUES (?,?) ON CONFLICT(name) DO NOTHING RETURNING id", login, to).Scan(&sys)
	}
	if err != nil {
		return err
	}
	if _, err = tx.Exec("UPDATE sites SET sysuser_id=?,updated_at=unixepoch() WHERE id=?", sys, site); err != nil {
		return err
	}
	// Only exact, locally managed zones follow the site. A shared parent
	// zone or an external registrar account does not belong to this shop.
	res, err := tx.Exec(`UPDATE dns_zones SET user_id=? WHERE user_id=? AND (name=? OR name IN (SELECT name FROM site_aliases WHERE site_id=?))`, to, from, domain, site)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 && maxZones > 0 {
		if err := tx.QueryRow("SELECT count(*) FROM dns_zones WHERE user_id=?", to).Scan(&count); err != nil {
			return err
		}
		if count > maxZones {
			return errTransferLimit
		}
	}
	_, err = enqueueTx(tx, "site.apply", &site, admin, domain, nil)
	return err
}
