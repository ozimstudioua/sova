package panel

import "database/sql"

// A reseller pays the server's owner the price of the reseller plan, by the
// same invoices, reminders and switching off as any client. The plan is not
// the account's own (users.plan_id): its limits are for their clients.

// resellerGraceDays is how long an unpaid reseller keeps working when the
// billing settings switch nobody off.
const resellerGraceDays = 14

// pricedShop: the shops that pay, joined to their plan t.
const pricedShop = `FROM billing_shops b JOIN hosting_plans t ON t.id = b.template
	WHERE b.removed = 0 AND t.reseller = 1 AND t.price > 0`

// resellerBill is the plan a reseller is billed for, nil for anyone else.
func (s *Server) resellerBill(userID int64) *HostingPlan {
	var id sql.NullInt64
	_ = s.db.QueryRow(`SELECT t.id `+pricedShop+` AND b.reseller = ?`, userID).Scan(&id)
	if !id.Valid {
		return nil
	}
	return s.planByID(id.Int64)
}

// startResellerBills bills a reseller from the day the price appears: the
// first invoice is due at once, and resellerGraceDays later comes the switch.
func (s *Server) startResellerBills() {
	if !s.billing().Enabled {
		return
	}
	rows, err := s.db.Query(`UPDATE users SET paid_until = unixepoch() WHERE paid_until = 0 AND status = 'active' AND trashed = 0
		AND id IN (SELECT b.reseller ` + pricedShop + `) RETURNING id, paid_until`)
	if err != nil {
		s.log.Warn("reseller billing", "error", err)
		return
	}
	started := map[int64]int64{}
	for rows.Next() {
		var id, until int64
		if rows.Scan(&id, &until) == nil {
			started[id] = until
		}
	}
	rows.Close()
	for id, until := range started {
		if _, err := s.renewInvoice(id, until); err != nil {
			s.log.Warn("reseller invoice", "user", id, "error", err)
		}
	}
}

// endResellerBill stops the clock of somebody who no longer pays as a
// reseller and has no plan of their own to pay for.
func (s *Server) endResellerBill(userID int64) {
	if s.resellerBill(userID) != nil {
		return
	}
	var suspended bool
	if s.db.QueryRow(`SELECT billing_suspended FROM users WHERE id = ? AND plan_id IS NULL AND shop IS NULL AND paid_until > 0`, userID).Scan(&suspended) != nil {
		return
	}
	_, _ = s.db.Exec(`UPDATE users SET paid_until = 0 WHERE id = ?`, userID)
	_, _ = s.db.Exec(`UPDATE invoices SET status = 'cancelled' WHERE user_id = ? AND kind = 'renew' AND status IN ('unpaid', 'claimed')`, userID)
	if suspended {
		s.billingResume(userID, nil)
	}
}

// syncResellerBills follows a change of who is a reseller or what a reseller
// plan costs, without waiting for the hourly round.
func (s *Server) syncResellerBills() {
	rows, err := s.db.Query(`SELECT reseller FROM billing_shops`)
	if err != nil {
		return
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	for _, id := range ids {
		s.endResellerBill(id)
	}
	s.startResellerBills()
}
