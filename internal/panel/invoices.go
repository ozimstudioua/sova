package panel

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
)

// Invoices. The panel bills a client for the next period some days before
// the paid one ends, for a dearer plan (the difference for the days left)
// and for a first plan. The client says "paid" once per invoice; an
// administrator confirms it, and only then the period or the plan changes.
// A cheaper plan starts with the next period: the next invoice bills it.

type Invoice struct {
	ID         int64  `json:"id"`
	Number     string `json:"number"`
	UserID     int64  `json:"user_id"`
	Login      string `json:"login,omitempty"`
	PlanID     *int64 `json:"plan_id"`
	PlanName   string `json:"plan_name"`
	Kind       string `json:"kind"` // renew | change | new
	Months     int    `json:"months"`
	Amount     int    `json:"amount"`
	Currency   string `json:"currency"`
	Status     string `json:"status"` // unpaid | claimed | paid | cancelled
	PeriodFrom int64  `json:"period_from"`
	PeriodTo   int64  `json:"period_to"`
	ClaimNote  string `json:"claim_note"`
	ClaimedAt  *int64 `json:"claimed_at"`
	PaidAt     *int64 `json:"paid_at"`
	CreatedAt  int64  `json:"created_at"`
	MailStatus string `json:"mail_status,omitempty"`
	MailAt     int64  `json:"mail_at,omitempty"`
}

const invoiceCols = `i.id, i.number, i.user_id, u.login, i.plan_id, i.plan_name, i.kind, i.months, i.amount, i.currency, i.status,
	i.period_from, i.period_to, i.claim_note, i.claimed_at, i.paid_at, i.created_at, i.mail_status, i.mail_at FROM invoices i JOIN users u ON u.id = i.user_id `

func scanInvoice(row interface{ Scan(...any) error }) (*Invoice, error) {
	var x Invoice
	var plan, claimed, paid sql.NullInt64
	if err := row.Scan(&x.ID, &x.Number, &x.UserID, &x.Login, &plan, &x.PlanName, &x.Kind, &x.Months, &x.Amount, &x.Currency, &x.Status,
		&x.PeriodFrom, &x.PeriodTo, &x.ClaimNote, &claimed, &paid, &x.CreatedAt, &x.MailStatus, &x.MailAt); err != nil {
		return nil, err
	}
	if plan.Valid {
		x.PlanID = &plan.Int64
	}
	if claimed.Valid {
		x.ClaimedAt = &claimed.Int64
	}
	if paid.Valid {
		x.PaidAt = &paid.Int64
	}
	return &x, nil
}

func (s *Server) invoices(where string, args ...any) []Invoice {
	rows, err := s.db.Query(`SELECT `+invoiceCols+where, args...)
	if err != nil {
		return []Invoice{}
	}
	defer rows.Close()
	list := []Invoice{}
	for rows.Next() {
		if x, err := scanInvoice(rows); err == nil {
			list = append(list, *x)
		}
	}
	return list
}

func (s *Server) invoice(id int64) (*Invoice, error) {
	return scanInvoice(s.db.QueryRow(`SELECT `+invoiceCols+`WHERE i.id = ?`, id))
}

type invoiceSpec struct {
	currency string
	user     int64
	kind     string
	plan     *HostingPlan
	months   int
	amount   int
	from, to int64
}

// issueInvoice writes an invoice with the next number of the year.
func (s *Server) issueInvoice(x invoiceSpec) (*Invoice, error) {
	var id int64
	if err := s.inTx(func(tx *sql.Tx) (err error) {
		id, err = s.issueInvoiceTx(tx, x)
		return err
	}); err != nil {
		return nil, err
	}
	return s.invoice(id)
}

func (s *Server) issueInvoiceTx(tx *sql.Tx, x invoiceSpec) (int64, error) {
	year := nowLocal().Format("2006")
	var n int
	if err := tx.QueryRow(`INSERT INTO invoice_counters (year, last) VALUES (?, 1)
		ON CONFLICT (year) DO UPDATE SET last = last + 1 RETURNING last`, year).Scan(&n); err != nil {
		return 0, err
	}
	number := fmt.Sprintf("%s-%04d", year, n)
	var planID any
	name := ""
	if x.plan != nil {
		planID, name = x.plan.ID, x.plan.Name
	}
	if x.currency == "" {
		x.currency = s.billing().Currency
	}
	res, err := tx.Exec(`INSERT INTO invoices (number, user_id, plan_id, plan_name, kind, months, amount, currency, period_from, period_to)
		VALUES (?,?,?,?,?,?,?,?,?,?)`, number, x.user, planID, name, x.kind, x.months, x.amount, x.currency, x.from, x.to)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// openInvoices are the ones still to pay.
func (s *Server) openInvoices(userID int64, kind string) []Invoice {
	return s.invoices(`WHERE i.user_id = ? AND i.kind = ? AND i.status IN ('unpaid', 'claimed') ORDER BY i.id`, userID, kind)
}

func cancelOpenTx(tx *sql.Tx, userID int64, kind string) error {
	_, err := tx.Exec(`UPDATE invoices SET status = 'cancelled' WHERE user_id = ? AND kind = ? AND status = 'unpaid'`, userID, kind)
	return err
}

func planTx(tx *sql.Tx, id int64) (*HostingPlan, error) {
	p, err := scanHostingPlan(tx.QueryRow(`SELECT `+planLimitCols+`WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return p, err
}

func (s *Server) planByID(id int64) *HostingPlan {
	p, err := scanHostingPlan(s.db.QueryRow(`SELECT `+planLimitCols+`WHERE id = ?`, id))
	if err != nil {
		return nil
	}
	return p
}

// nextPlan is the plan the next period is billed for.
func (s *Server) nextPlan(userID int64) *HostingPlan {
	if p := s.resellerBill(userID); p != nil {
		return p
	}
	var next sql.NullInt64
	_ = s.db.QueryRow(`SELECT plan_next FROM users WHERE id = ?`, userID).Scan(&next)
	if next.Valid {
		if p := s.planByID(next.Int64); p != nil {
			return p
		}
	}
	return s.userPlan(userID)
}

// renewInvoice gives the invoice for the period after paidUntil, making it
// when there is none.
func (s *Server) renewInvoice(userID, paidUntil int64) (*Invoice, error) {
	for _, x := range s.openInvoices(userID, "renew") {
		if x.PeriodFrom == paidUntil {
			return &x, nil
		}
	}
	spec, err := s.renewSpec(userID, paidUntil)
	if err != nil {
		return nil, err
	}
	return s.issueInvoice(*spec)
}

// renewSpec: the invoice for the period after paidUntil.
func (s *Server) renewSpec(userID, paidUntil int64) (*invoiceSpec, error) {
	p := s.nextPlan(userID)
	if p == nil || p.Price <= 0 {
		return nil, errors.New("no priced plan")
	}
	x := renewSpecFor(userID, paidUntil, p, 1)
	return &x, nil
}

func renewSpecFor(userID, paidUntil int64, p *HostingPlan, months int) invoiceSpec {
	from := nowLocal()
	if paidUntil > from.Unix() {
		from = unixLocal(paidUntil)
	}
	return invoiceSpec{user: userID, kind: "renew", plan: p, months: months, amount: p.Price * months,
		from: paidUntil, to: from.AddDate(0, months, 0).Unix()}
}

// payInvoice records an invoice as paid and does what it was for.
func (s *Server) payInvoice(x *Invoice, by string) error { return s.payInvoiceWith(x, by, nil) }

var errInvoiceClosed = errors.New("closed")

// payInvoiceWith does more in the transaction of the payment: both happen or
// neither.
func (s *Server) payInvoiceWith(x *Invoice, by string, more func(*sql.Tx) error) error {
	if x.Status == "paid" || x.Status == "cancelled" {
		return errInvoiceClosed
	}
	// The term is read under the write lock the payment is written under:
	// two invoices paid at once extend it twice, not once.
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var paidUntil int64
	var suspended bool
	if err := tx.QueryRow(`SELECT paid_until, billing_suspended FROM users WHERE id = ?`, x.UserID).Scan(&paidUntil, &suspended); err != nil {
		return err
	}
	now := nowLocal()
	until := paidUntil
	if x.Kind == "renew" || x.Kind == "new" {
		from := now
		if paidUntil > now.Unix() {
			from = unixLocal(paidUntil)
		}
		until = from.AddDate(0, max(x.Months, 1), 0).Unix()
	}
	res, err := tx.Exec(`INSERT INTO payments (user_id, months, amount, currency, paid_until, note, created_by) VALUES (?,?,?,?,?,?,?)`,
		x.UserID, x.Months, x.Amount, x.Currency, until, "#"+x.Number, by)
	if err != nil {
		return err
	}
	pid, _ := res.LastInsertId()
	// Only an open invoice turns paid: two confirmations cannot pay twice.
	r2, err := tx.Exec(`UPDATE invoices SET status = 'paid', paid_at = unixepoch(), payment_id = ? WHERE id = ? AND status IN ('unpaid', 'claimed')`, pid, x.ID)
	if err != nil {
		return err
	}
	if n, _ := r2.RowsAffected(); n == 0 {
		return errInvoiceClosed
	}
	if more != nil {
		if err := more(tx); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE users SET paid_until = ? WHERE id = ?`, until, x.UserID); err != nil {
		return err
	}
	// A reseller's plan is paid for, never taken as the account's own limits.
	resellers := false
	if x.PlanID != nil {
		_ = tx.QueryRow(`SELECT reseller FROM hosting_plans WHERE id = ?`, *x.PlanID).Scan(&resellers)
	}
	if x.PlanID != nil && !resellers {
		if x.Kind == "renew" {
			// A renewal starts the plan scheduled for it. Any other plan on it
			// is an older choice: a dearer one paid for since stays.
			_, err = tx.Exec(`UPDATE users SET plan_id = CASE WHEN plan_id IS NULL OR plan_next = ?1 THEN ?1 ELSE plan_id END,
				plan_next = CASE WHEN plan_next = ?1 THEN NULL ELSE plan_next END WHERE id = ?2`, *x.PlanID, x.UserID)
		} else {
			// The plan billed is the plan from now on; a scheduled one is done.
			_, err = tx.Exec(`UPDATE users SET plan_id = ?1, plan_next = CASE WHEN plan_next = ?1 OR ?2 != 'change' THEN NULL ELSE plan_next END WHERE id = ?3`,
				*x.PlanID, x.Kind, x.UserID)
		}
		if err != nil {
			return err
		}
	}
	switch x.Kind {
	case "change":
		// The next period was billed for the plan before: bill it again for
		// the one it will run on.
		var planID sql.NullInt64
		if err := tx.QueryRow(`SELECT COALESCE(plan_next, plan_id) FROM users WHERE id = ?`, x.UserID).Scan(&planID); err != nil {
			return err
		}
		p, err := planTx(tx, planID.Int64)
		if err != nil {
			return err
		}
		if err := s.reissueRenewTx(tx, x.UserID, until, p); err != nil {
			return err
		}
	case "new":
		// Bills of the time before this start are void.
		if err := cancelOpenTx(tx, x.UserID, "renew"); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if x.PlanID != nil {
		// A plan's limits apply to disk quotas and PHP at once.
		go s.planChanged(context.Background())
	}
	if suspended && until > now.Unix() {
		s.billingResume(x.UserID, nil)
	}
	if s.billing().Enabled {
		s.notify(notice{Cat: "billing", Users: []int64{x.UserID}, Silent: true, Text: func(l string) string {
			return tr(l, "billing.thanks", esc(billingDate(until)))
		}})
	}
	return nil
}

// prorate: the difference between two monthly prices for the days left.
func prorate(diff int, until int64) int {
	now := nowLocal()
	end := unixLocal(until)
	if !end.After(now) || diff <= 0 {
		return 0
	}
	// Whole calendar months left, then the days past them; a day either
	// way of a month's end counts as the month.
	n := 0
	for now.AddDate(0, n+1, -1).Before(end) {
		n++
	}
	months := float64(n)
	if rest := end.Sub(now.AddDate(0, n, 0)).Hours() / 24; rest > 1 {
		months += rest / (365.25 / 12)
	}
	return int(math.Round(float64(diff)*months/100)) * 100
}

// fits says what of the user's things a plan has no room for.
func (s *Server) fits(userID int64, p *HostingPlan) []string {
	u := s.usage(userID)
	var over []string
	for _, k := range []string{"sites", "databases", "ftp", "mail_domains", "mailboxes", "dns_zones", "cron"} {
		if l := p.limit(k); l > 0 && u.count(k) > l {
			over = append(over, k)
		}
	}
	if p.DiskMB > 0 && u.DiskBytes > int64(p.DiskMB)<<20 {
		over = append(over, "disk")
	}
	return over
}

var errPlan = errors.New("plan")

// changePlan is the client's choice of another plan. It returns the
// invoice to pay, or nil when the change waits for the next period. The
// plan scheduled and the invoices that follow from it change together or
// not at all.
func (s *Server) changePlan(userID, planID int64) (*Invoice, string, error) {
	p := s.planByID(planID)
	if p == nil || !p.Public || p.Price <= 0 || !s.clientPlanAllowed(userID, planID) {
		return nil, "", errPlan
	}
	cur, err := s.userPlanErr(userID)
	if err != nil {
		return nil, "", err
	}
	same := cur != nil && cur.ID == p.ID
	if !same {
		if over := s.fits(userID, p); len(over) > 0 {
			return nil, strings.Join(over, ","), errors.New("too_small")
		}
	}
	var id int64
	what := ""
	err = s.inTx(func(tx *sql.Tx) error {
		var paidUntil int64
		var planNow sql.NullInt64
		if err := tx.QueryRow(`SELECT paid_until, plan_id FROM users WHERE id = ?`, userID).Scan(&paidUntil, &planNow); err != nil {
			return err
		}
		if planNow.Valid != (cur != nil) || (cur != nil && planNow.Int64 != cur.ID) {
			return errChanged
		}
		schedule := func(next any) error {
			_, err := tx.Exec(`UPDATE users SET plan_next = ? WHERE id = ?`, next, userID)
			return err
		}
		if err := cancelOpenTx(tx, userID, "change"); err != nil {
			return err
		}
		if same {
			// Back to the current plan: a scheduled change is called off.
			what = "kept"
			if err := schedule(nil); err != nil {
				return err
			}
			return s.reissueRenewTx(tx, userID, paidUntil, cur)
		}
		if err := cancelOpenTx(tx, userID, "new"); err != nil {
			return err
		}
		now := nowLocal()
		if cur == nil || paidUntil <= now.Unix() {
			// Nothing running: the new plan for a month, from the payment.
			what = "new"
			if err := schedule(nil); err != nil {
				return err
			}
			var err error
			id, err = s.issueInvoiceTx(tx, invoiceSpec{user: userID, kind: "new", plan: p, months: 1, amount: p.Price, from: now.Unix(), to: now.AddDate(0, 1, 0).Unix()})
			return err
		}
		if amount := prorate(p.Price-cur.Price, paidUntil); amount > 0 {
			// Until the difference is paid the next period is still the
			// current plan's; paying it bills that period again.
			what = "change"
			if err := schedule(nil); err != nil {
				return err
			}
			var err error
			if id, err = s.issueInvoiceTx(tx, invoiceSpec{user: userID, kind: "change", plan: p, amount: amount, from: now.Unix(), to: paidUntil}); err != nil {
				return err
			}
			return s.reissueRenewTx(tx, userID, paidUntil, cur)
		}
		// Cheaper, or hardly a day left: the next period on the new plan.
		what = "next"
		if err := schedule(p.ID); err != nil {
			return err
		}
		return s.reissueRenewTx(tx, userID, paidUntil, p)
	})
	if err != nil || id == 0 {
		return nil, what, err
	}
	x, err := s.invoice(id)
	return x, what, err
}

// reissueRenewTx bills an open next-period invoice again, for plan p. Only
// an unpaid one is replaced: one the client says is paid waits for its
// answer.
func (s *Server) reissueRenewTx(tx *sql.Tx, userID, paidUntil int64, p *HostingPlan) error {
	if p == nil || p.Price <= 0 {
		return nil
	}
	var months sql.NullInt64
	if err := tx.QueryRow(`SELECT MAX(months) FROM invoices WHERE user_id = ? AND kind = 'renew' AND status = 'unpaid'`, userID).Scan(&months); err != nil {
		return err
	}
	if !months.Valid {
		return nil
	}
	if err := cancelOpenTx(tx, userID, "renew"); err != nil {
		return err
	}
	_, err := s.issueInvoiceTx(tx, renewSpecFor(userID, paidUntil, p, max(int(months.Int64), 1)))
	return err
}

// ---- the client ----

func (s *Server) myInvoice(w http.ResponseWriter, r *http.Request) (*Invoice, bool) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	x, err := s.invoice(id)
	if err != nil || x.UserID != userFrom(r).ID {
		apiError(w, 404, "not_found")
		return nil, false
	}
	return x, true
}

// handleInvoiceClaim: the client says this invoice is paid. Once.
func (s *Server) handleInvoiceClaim(w http.ResponseWriter, r *http.Request) {
	shop := s.clientMerchant(userFrom(r).ID)
	if shop < 0 || shop > 0 && (!s.shopActive(shop) || !s.proEnabled()) || !s.merchant(shop).Manual {
		apiError(w, 403, "forbidden")
		return
	}
	if !s.billing().Enabled {
		apiError(w, 404, "billing_off")
		return
	}
	x, ok := s.myInvoice(w, r)
	if !ok {
		return
	}
	var in struct {
		Note string `json:"note"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.Note = strings.TrimSpace(in.Note)
	if len(in.Note) > 300 {
		apiError(w, 400, "billing_invalid", "note")
		return
	}
	res, err := s.db.Exec(`UPDATE invoices SET status = 'claimed', claimed_at = unixepoch(), claim_note = ? WHERE id = ? AND status = 'unpaid'`, in.Note, x.ID)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		apiError(w, 409, "invoice_closed")
		return
	}
	u := userFrom(r)
	s.audit(r, u, "billing.paid", x.Number, true, in.Note)
	amount := money(x.Amount, x.Currency)
	var recipients []int64
	if shop > 0 {
		var reseller int64
		if s.db.QueryRow("SELECT reseller FROM billing_shops WHERE id=?", shop).Scan(&reseller) == nil {
			recipients = []int64{reseller}
		}
	}
	s.notify(notice{Cat: "billing", Admins: shop == 0, Users: recipients, Text: func(l string) string {
		t := tr(l, "billing.client_paid_invoice", esc(u.Login), esc(x.Number), esc(amount))
		if in.Note != "" {
			t += "\n" + esc(in.Note)
		}
		return t
	}})
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// handleMyPlan: the client picks a plan.
func (s *Server) handleMyPlan(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	if !s.billing().Enabled || u.IsAdmin() {
		apiError(w, 404, "billing_off")
		return
	}
	s.requestPlan(w, r, u.ID)
}
func (s *Server) requestPlan(w http.ResponseWriter, r *http.Request, client int64) {
	u := userFrom(r)
	var in struct {
		PlanID int64 `json:"plan_id"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	x, what, err := s.changePlan(client, in.PlanID)
	switch {
	case err == nil:
	case err.Error() == "too_small":
		apiError(w, 409, "plan_too_small", what)
		return
	case errors.Is(err, errPlan):
		apiError(w, 400, "bad_request")
		return
	case errors.Is(err, errChanged):
		apiError(w, 409, "changed")
		return
	default:
		s.log.Warn("plan change", "user", u.Login, "err", err)
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, u, "billing.plan", strconv.FormatInt(in.PlanID, 10), true, what)
	if x != nil {
		s.notify(notice{Cat: "billing", Admins: true, Silent: true, Text: func(l string) string {
			return tr(l, "billing.plan_change", esc(x.Login), esc(x.PlanName), esc(x.Number))
		}})
	}
	writeJSON(w, 200, map[string]any{"invoice": x, "result": what})
}

// ---- the administrator ----

func (s *Server) adminInvoice(w http.ResponseWriter, r *http.Request) (*Invoice, bool) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	x, err := s.invoice(id)
	if err != nil {
		apiError(w, 404, "not_found")
		return nil, false
	}
	return x, true
}

func (s *Server) handleInvoicePaid(w http.ResponseWriter, r *http.Request) {
	x, ok := s.adminInvoice(w, r)
	if !ok {
		return
	}
	u := userFrom(r)
	if s.noSeat(x.UserID) {
		apiError(w, 409, "shop_full")
		return
	}
	if err := s.payInvoice(x, u.Login); err != nil {
		apiError(w, 409, "invoice_closed")
		return
	}
	s.audit(r, u, "billing.invoice_paid", x.Number, true, x.Login+" "+money(x.Amount, x.Currency))
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// handleInvoiceReject: the money did not come; the client can say "paid" again.
func (s *Server) handleInvoiceReject(w http.ResponseWriter, r *http.Request) {
	x, ok := s.adminInvoice(w, r)
	if !ok {
		return
	}
	var in struct {
		Note string `json:"note"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	res, err := s.db.Exec(`UPDATE invoices SET status = 'unpaid', claimed_at = NULL WHERE id = ? AND status = 'claimed'`, x.ID)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		apiError(w, 409, "invoice_closed")
		return
	}
	note := strings.TrimSpace(in.Note)
	s.audit(r, userFrom(r), "billing.invoice_reject", x.Number, true, note)
	s.notify(notice{Cat: "billing", Users: []int64{x.UserID}, Text: func(l string) string {
		t := tr(l, "billing.not_received", esc(x.Number))
		if note != "" {
			t += "\n" + esc(note)
		}
		return t
	}})
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleInvoiceCancel(w http.ResponseWriter, r *http.Request) {
	x, ok := s.adminInvoice(w, r)
	if !ok {
		return
	}
	res, err := s.db.Exec(`UPDATE invoices SET status = 'cancelled' WHERE id = ? AND status IN ('unpaid', 'claimed')`, x.ID)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		apiError(w, 409, "invoice_closed")
		return
	}
	s.audit(r, userFrom(r), "billing.invoice_cancel", x.Number, true, x.Login)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// handleBillingInvoice: an administrator bills a client for months ahead.
func (s *Server) handleBillingInvoice(w http.ResponseWriter, r *http.Request) {
	// Billing Pro already holds this lock for reseller requests.
	if userFrom(r).IsAdmin() {
		shopAccess.RLock()
		defer shopAccess.RUnlock()
	}
	c, ok := s.billingClient(w, r)
	if !ok {
		return
	}
	var in struct {
		Months    int    `json:"months"`
		SendEmail bool   `json:"send_email"`
		Shop      *int64 `json:"shop"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Months < 1 || in.Months > 36 {
		apiError(w, 400, "billing_invalid", "months")
		return
	}
	if in.Shop != nil && *in.Shop != c.Shop {
		apiError(w, 409, "changed")
		return
	}
	if c.Shop > 0 && (!s.proEnabled() || !s.shopActive(c.Shop)) {
		apiError(w, 409, "billing_shop_off")
		return
	}
	p := s.nextPlan(c.ID)
	if p == nil {
		apiError(w, 409, "billing_no_plan")
		return
	}
	if p.Price <= 0 {
		apiError(w, 409, "billing_free_plan", p.Name)
		return
	}
	var id int64
	err := s.inTx(func(tx *sql.Tx) error {
		var paidUntil int64
		if err := tx.QueryRow(`SELECT u.paid_until FROM users u JOIN hosting_plans p ON p.id=? AND p.shop IS u.shop
			WHERE u.id=? AND u.login=? AND coalesce(u.shop,0)=? AND u.trashed=0 AND u.guest=0 AND u.role='user'`, p.ID, c.ID, c.Login, c.Shop).Scan(&paidUntil); err != nil {
			return err
		}
		if err := cancelOpenTx(tx, c.ID, "renew"); err != nil {
			return err
		}
		var err error
		id, err = s.issueInvoiceTx(tx, renewSpecFor(c.ID, paidUntil, p, in.Months))
		return err
	})
	var x *Invoice
	if err == nil {
		x, err = s.invoice(id)
	}
	if errors.Is(err, sql.ErrNoRows) {
		apiError(w, 409, "changed")
		return
	}
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, userFrom(r), "billing.invoice", x.Number, true, c.Login)
	if in.SendEmail {
		s.mailInvoice(r, *c, x)
	}
	writeJSON(w, 200, x)
}
