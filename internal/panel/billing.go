package panel

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// A simple billing for a small hoster. The administrator turns it on, gives
// plans a monthly price and records the payments that come in (to a card,
// say): each one extends how long a client has paid for. A week before the
// end the client gets the administrator's own message (with the card number
// or whatever it says) by e-mail and Telegram. Clients see it all under
// "Payment" with their usual login. Optionally, sites of a client who has
// not paid are switched off some days later and back on with the payment.

type BillingSettings struct {
	Enabled      bool   `json:"enabled"`
	Currency     string `json:"currency"`
	RemindDays   int    `json:"remind_days"`   // how long before the end to remind
	Message      string `json:"message"`       // what the client is sent and shown
	SuspendAfter int    `json:"suspend_after"` // days past the end; 0: never
	From         string `json:"from"`          // sender of the e-mails
	Orders       bool   `json:"orders"`        // visitors of the billing site may order a plan
	PanelURL     string `json:"panel_url"`     // where clients sign in to the panel, for links
	CSS          string `json:"css"`           // the administrator's own styles for the billing site
	// With Billing Pro: the server owner sells hosting only through
	// resellers. Their own billing site is closed, and the shops take orders
	// whatever Orders says (that switch is for the owner's own site).
	ResellersOnly bool `json:"resellers_only"`
}

// resellersOnly: the server owner sells only through resellers' shops.
func (s *Server) resellersOnly(b BillingSettings) bool { return b.ResellersOnly && s.proEnabled() }

// ordersOpen says whether the billing site of a shop (0: the server
// owner's own) takes orders.
func (s *Server) ordersOpen(b BillingSettings, shop int64) bool {
	if !b.Enabled {
		return false
	}
	if s.resellersOnly(b) {
		return shop != 0
	}
	return b.Orders
}

const billingKey = "billing"

func (s *Server) billing() BillingSettings {
	b := BillingSettings{Currency: "грн", RemindDays: 7, Message: defaultBillingMessage}
	s.getSetting(billingKey, &b)
	// The greeting the message used to begin with: by name now, and still by
	// login for those who have none.
	if rest, ok := strings.CutPrefix(b.Message, "Добрий день, {login}!"); ok {
		b.Message = "Добрий день, {name}!" + rest
	}
	// It used to be typed by hand; one the list does not have stays as it is.
	if c := priceCurrency(b.Currency); c != "" {
		b.Currency = c
	}
	return b
}

const defaultBillingMessage = `Добрий день, {name}!

Хостинг ({plan}) оплачено до {date}. Вартість: {price} на місяць.

Оплатити можна переказом на картку:
0000 0000 0000 0000 (Ім'я Прізвище)
У призначенні вкажіть логін: {login}

Дякуємо!`

type billingClient struct {
	ID         int64  `json:"id"`
	Login      string `json:"login"`
	Email      string `json:"email"`
	Name       string `json:"name"`
	Phone      string `json:"phone"`
	Status     string `json:"status"`
	PlanID     *int64 `json:"plan_id"`
	Plan       string `json:"plan"`
	Price      int    `json:"price"`
	PaidUntil  int64  `json:"paid_until"`
	Suspended  bool   `json:"suspended"`
	Telegram   bool   `json:"telegram"`
	LastPaidAt int64  `json:"last_paid_at"`
	Shop       int64  `json:"shop"`
	ShopTitle  string `json:"shop_title,omitempty"`
	Lang       string `json:"-"`
}

func (s *Server) billingClients(where string, args ...any) []billingClient {
	rows, err := s.db.Query(`SELECT u.id, u.login, u.email, u.first_name, u.last_name, u.phone, u.status, u.plan_id, CASE WHEN p.shop IS NULL THEN COALESCE(p.name,'') ELSE substr(p.name,instr(p.name,':')+1) END, COALESCE(p.price, 0), u.paid_until, u.billing_suspended,
		EXISTS (SELECT 1 FROM telegram_links t WHERE t.user_id = u.id),
		COALESCE((SELECT MAX(created_at) FROM payments x WHERE x.user_id = u.id), 0),
		coalesce(u.shop,0), coalesce((SELECT title FROM billing_shops WHERE id=u.shop),''), u.lang
		FROM users u LEFT JOIN hosting_plans p ON p.id = COALESCE((SELECT t.id `+pricedShop+` AND b.reseller = u.id), u.plan_id) WHERE u.role = 'user' AND u.guest = 0 AND u.trashed = 0 `+where+` ORDER BY u.paid_until = 0, u.paid_until, u.login`, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	list := []billingClient{}
	for rows.Next() {
		var c billingClient
		var first, last string
		if rows.Scan(&c.ID, &c.Login, &c.Email, &first, &last, &c.Phone, &c.Status, &c.PlanID, &c.Plan, &c.Price, &c.PaidUntil, &c.Suspended, &c.Telegram, &c.LastPaidAt, &c.Shop, &c.ShopTitle, &c.Lang) == nil {
			c.Name = fullName(first, last)
			list = append(list, c)
		}
	}
	return list
}

type payment struct {
	ID        int64  `json:"id"`
	Months    int    `json:"months"`
	Amount    int    `json:"amount"`
	Currency  string `json:"currency"`
	PaidUntil int64  `json:"paid_until"`
	Note      string `json:"note"`
	CreatedBy string `json:"created_by"`
	CreatedAt int64  `json:"created_at"`
}

func (s *Server) payments(userID int64, limit int) []payment {
	rows, err := s.db.Query(`SELECT id, months, amount, currency, paid_until, note, created_by, created_at FROM payments WHERE user_id = ? ORDER BY id DESC LIMIT ?`, userID, limit)
	if err != nil {
		return nil
	}
	defer rows.Close()
	list := []payment{}
	for rows.Next() {
		var p payment
		if rows.Scan(&p.ID, &p.Months, &p.Amount, &p.Currency, &p.PaidUntil, &p.Note, &p.CreatedBy, &p.CreatedAt) == nil {
			list = append(list, p)
		}
	}
	return list
}

// money: 15000 → "150"; 15050 → "150.50".
func money(v int, cur string) string {
	s := strconv.Itoa(v / 100)
	if v%100 != 0 {
		s += fmt.Sprintf(".%02d", v%100)
	}
	return strings.TrimSpace(s + " " + cur)
}

func billingDate(ts int64) string {
	if ts == 0 {
		return "—"
	}
	return unixLocal(ts).Format("02.01.2006")
}

// billingText fills the administrator's message for one client.
func billingText(b BillingSettings, c billingClient) string {
	name := c.Name
	if name == "" {
		name = c.Login
	}
	return strings.NewReplacer(
		"{login}", c.Login,
		"{name}", name,
		"{plan}", c.Plan,
		"{date}", billingDate(c.PaidUntil),
		"{price}", money(c.Price, b.Currency),
	).Replace(b.Message)
}

// ---- administrator ----

func (s *Server) handleBilling(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"settings": s.billing(), "clients": s.billingClients(""), "mail": s.canMail(), "mail_from": s.mailFrom(), "panel_url": s.panelURL(), "pro": s.proEnabled(),
		"invoices": s.invoices(`WHERE i.status IN ('unpaid', 'claimed') OR i.created_at > unixepoch() - 90*86400 ORDER BY CASE i.status WHEN 'claimed' THEN 0 WHEN 'unpaid' THEN 1 ELSE 2 END, i.id DESC LIMIT 200`),
		"orders":   s.billingOrders(`WHERE shop IS NULL AND (status = 'new' OR created_at > unixepoch() - 30*86400) ORDER BY status != 'new', id DESC LIMIT 100`),
		"portal":   s.portalDomains()})
}

func (s *Server) handleBillingSettings(w http.ResponseWriter, r *http.Request) {
	var in BillingSettings
	if !readJSON(w, r, &in) {
		return
	}
	if c := priceCurrency(in.Currency); c != "" {
		in.Currency = c
	} else if in.Currency != s.billing().Currency {
		apiError(w, 400, "billing_invalid", "currency")
		return
	}
	in.From = strings.TrimSpace(in.From)
	in.Message = strings.ReplaceAll(strings.TrimSpace(in.Message), "\r\n", "\n")
	switch {
	case in.RemindDays < 0 || in.RemindDays > 60, in.SuspendAfter < 0 || in.SuspendAfter > 365:
		apiError(w, 400, "billing_invalid", "numbers")
		return
	case in.Message == "" || len(in.Message) > 4000:
		apiError(w, 400, "billing_invalid", "message")
		return
	}
	if len(in.CSS) > 64<<10 {
		apiError(w, 400, "billing_invalid", "css")
		return
	}
	in.PanelURL = strings.TrimRight(strings.TrimSpace(in.PanelURL), "/")
	if in.PanelURL != "" {
		if u, err := url.Parse(in.PanelURL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || len(in.PanelURL) > 200 {
			apiError(w, 400, "billing_invalid", "url")
			return
		}
	}
	if in.From != "" {
		if a, err := mail.ParseAddress(in.From); err != nil || strings.ContainsAny(in.From, "\r\n") || a.Address == "" {
			apiError(w, 400, "billing_invalid", "from")
			return
		}
	}
	payOnlineMu.Lock()
	defer payOnlineMu.Unlock()
	if err := s.setSetting(billingKey, in); err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, userFrom(r), "billing.settings", "", true, map[bool]string{true: "on", false: "off"}[in.Enabled])
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) billingClient(w http.ResponseWriter, r *http.Request) (*billingClient, bool) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	u := userFrom(r)
	list := s.billingClients("AND u.id = ? AND (? OR u.shop=(SELECT id FROM billing_shops WHERE reseller=? AND enabled=1))", id, u.IsAdmin(), u.ID)
	if len(list) == 0 {
		apiError(w, 404, "not_found")
		return nil, false
	}
	return &list[0], true
}

// handleBillingExtend records a payment: months on top of what is paid (or
// from today, when that has passed).
func (s *Server) handleBillingExtend(w http.ResponseWriter, r *http.Request) {
	c, ok := s.billingClient(w, r)
	if !ok {
		return
	}
	var in struct {
		Months int    `json:"months"`
		Amount *int   `json:"amount"`
		Note   string `json:"note"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.Note = strings.TrimSpace(in.Note)
	if in.Months < 1 || in.Months > 36 || len(in.Note) > 200 || (in.Amount != nil && (*in.Amount < 0 || *in.Amount > 1e10)) {
		apiError(w, 400, "billing_invalid", "months")
		return
	}
	amount := c.Price * in.Months
	if in.Amount != nil {
		amount = *in.Amount
	}
	u := userFrom(r)
	if s.noSeat(c.ID) {
		apiError(w, 409, "shop_full")
		return
	}
	until, suspended, err := s.extendPaid(c.ID, in.Months, amount, in.Note, u.Login)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	if suspended {
		s.billingResume(c.ID, u)
	}
	s.audit(r, u, "billing.payment", c.Login, true, fmt.Sprintf("%d months, %s, paid until %s", in.Months, money(amount, s.billing().Currency), billingDate(until)))
	// The client hears it went through.
	b := s.billing()
	if b.Enabled {
		s.notify(notice{Cat: "billing", Users: []int64{c.ID}, Silent: true, Text: func(l string) string {
			return tr(l, "billing.thanks", esc(billingDate(until)))
		}})
	}
	writeJSON(w, 200, map[string]any{"paid_until": until})
}

// extendPaid records a payment made by hand. The term and the suspension are
// read under the write lock, as payInvoice does: an invoice confirmed at the
// same moment adds its months, and sites switched off meanwhile come back.
func (s *Server) extendPaid(userID int64, months, amount int, note, by string) (until int64, suspended bool, err error) {
	currency := s.billing().Currency
	err = s.inTx(func(tx *sql.Tx) error {
		var paidUntil int64
		if err := tx.QueryRow(`SELECT paid_until, billing_suspended FROM users WHERE id = ?`, userID).Scan(&paidUntil, &suspended); err != nil {
			return err
		}
		from := nowLocal()
		if paidUntil > from.Unix() {
			from = unixLocal(paidUntil)
		}
		until = from.AddDate(0, months, 0).Unix()
		if _, err := tx.Exec(`UPDATE users SET paid_until = ? WHERE id = ?`, until, userID); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO payments (user_id, months, amount, currency, paid_until, note, created_by) VALUES (?,?,?,?,?,?,?)`,
			userID, months, amount, currency, until, note, by); err != nil {
			return err
		}
		// A payment recorded by hand settles the bills for the period.
		_, err := tx.Exec(`UPDATE invoices SET status = 'cancelled' WHERE user_id = ? AND kind = 'renew' AND status IN ('unpaid', 'claimed')`, userID)
		return err
	})
	return until, suspended, err
}

// handleBillingSet sets the date by hand: the first time, or to correct it.
func (s *Server) handleBillingSet(w http.ResponseWriter, r *http.Request) {
	c, ok := s.billingClient(w, r)
	if !ok {
		return
	}
	var in struct {
		PaidUntil int64 `json:"paid_until"` // 0: not billed
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.PaidUntil < 0 || in.PaidUntil > time.Now().AddDate(20, 0, 0).Unix() {
		apiError(w, 400, "billing_invalid", "date")
		return
	}
	if in.PaidUntil > 0 && s.noSeat(c.ID) {
		apiError(w, 409, "shop_full")
		return
	}
	var suspended bool
	if err := s.db.QueryRow(`UPDATE users SET paid_until = ? WHERE id = ? RETURNING billing_suspended`, in.PaidUntil, c.ID).Scan(&suspended); err != nil {
		apiError(w, 500, "internal")
		return
	}
	u := userFrom(r)
	if suspended && (in.PaidUntil == 0 || in.PaidUntil > time.Now().Unix()) {
		s.billingResume(c.ID, u)
	}
	s.audit(r, u, "billing.date", c.Login, true, billingDate(in.PaidUntil))
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleBillingPayments(w http.ResponseWriter, r *http.Request) {
	c, ok := s.billingClient(w, r)
	if !ok {
		return
	}
	writeJSON(w, 200, s.payments(c.ID, 100))
}

func (s *Server) handleBillingRemind(w http.ResponseWriter, r *http.Request) {
	c, ok := s.billingClient(w, r)
	if !ok {
		return
	}
	sent := s.billingRemind(*c, s.billing())
	s.audit(r, userFrom(r), "billing.remind", c.Login, sent != "", sent)
	if sent == "" {
		apiError(w, 409, "billing_no_channel")
		return
	}
	writeJSON(w, 200, map[string]string{"sent": sent})
}

// ---- the client ----

func (s *Server) handleMyBilling(w http.ResponseWriter, r *http.Request) {
	b := s.billing()
	u := userFrom(r)
	if !b.Enabled || u.IsAdmin() {
		apiError(w, 404, "billing_off")
		return
	}
	list := s.billingClients("AND u.id = ?", u.ID)
	if len(list) == 0 {
		apiError(w, 404, "billing_off")
		return
	}
	c := list[0]
	var planID, next sql.NullInt64
	_ = s.db.QueryRow(`SELECT plan_id, plan_next FROM users WHERE id = ?`, u.ID).Scan(&planID, &next)
	nextName := ""
	if next.Valid {
		if p := s.planByID(next.Int64); p != nil {
			nextName = p.Name
		}
	}
	invoices := s.invoices(`WHERE i.user_id = ? AND (i.status IN ('unpaid','claimed') OR
		i.id IN (SELECT id FROM invoices WHERE user_id=? AND status != 'cancelled' ORDER BY id DESC LIMIT 24)) ORDER BY i.id DESC`, u.ID, u.ID)
	// By the invoice's own currency: one made before the prices changed
	// theirs is paid in its own.
	shop := s.clientMerchant(u.ID)
	if shop < 0 || shop > 0 && (!s.shopActive(shop) || !s.proEnabled()) {
		apiError(w, 404, "billing_off")
		return
	}
	methods := s.merchant(shop)
	b = merchantBilling(b, shop, methods)
	online := map[string][]payOption{}
	for _, x := range invoices {
		if _, ok := online[x.Currency]; !ok && x.Status == "unpaid" {
			online[x.Currency] = methods.payOptions(r.Context(), x.Currency)
		}
	}
	writeJSON(w, 200, map[string]any{
		"plan": c.Plan, "plan_id": planID.Int64, "plan_next": nextName, "price": c.Price, "currency": b.Currency,
		"paid_until": c.PaidUntil, "suspended": c.Suspended,
		"message": billingText(b, c), "payments": s.payments(u.ID, 24),
		"invoices": invoices,
		"plans":    s.clientPlans(u.ID),
		"usage":    s.usage(u.ID),
		"channels": s.noticeChannels(u.ID),
		"online":   online,
		"manual":   methods.Manual,
	})
}

// publicPlans are the priced plans offered to clients.
func (s *Server) publicPlans() []*HostingPlan {
	return s.offers(0)
}

// ---- reminders and suspension ----

func (s *Server) billingLoop(ctx context.Context) {
	tick := time.NewTicker(time.Hour)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Minute):
		case <-tick.C:
		}
		s.billingRound()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (s *Server) billingRound() {
	b := s.billing()
	if !b.Enabled {
		return
	}
	s.startResellerBills()
	now := time.Now().Unix()
	ahead := b.RemindDays
	if ahead == 0 {
		ahead = 7 // no reminders, but the invoice is still made a week ahead
	}
	for _, c := range s.billingClients("AND u.paid_until > 0 AND u.status = 'active'") {
		if c.PaidUntil-now > int64(ahead)*86400 {
			continue
		}
		inv, err := s.renewInvoice(c.ID, c.PaidUntil)
		if err != nil {
			continue // a free plan or none: nothing to bill
		}
		if b.RemindDays > 0 && !c.Suspended {
			var reminded int64
			_ = s.db.QueryRow(`SELECT billing_reminded FROM users WHERE id = ?`, c.ID).Scan(&reminded)
			if reminded != c.PaidUntil && inv.Status == "unpaid" {
				if s.billingRemind(c, b) != "" {
					_, _ = s.db.Exec(`UPDATE users SET billing_reminded = ? WHERE id = ?`, c.PaidUntil, c.ID)
				}
			}
		}
		after := b.SuspendAfter
		if after == 0 && s.resellerBill(c.ID) != nil {
			after = resellerGraceDays
		}
		if after > 0 && !c.Suspended && now > c.PaidUntil+int64(after)*86400 {
			s.billingSuspend(c, after)
		}
	}
}

// billingRemind sends the message by every way the client can be reached
// and says which.
func (s *Server) billingRemind(c billingClient, b BillingSettings) string {
	contact, ok := s.billingContact(c, b)
	if !ok {
		return ""
	}
	b = contact.settings
	text := billingText(b, c)
	open := s.invoices(`WHERE i.user_id = ? AND i.status = 'unpaid' ORDER BY i.id`, c.ID)
	if len(open) > 0 {
		text += "\n"
		for _, x := range open {
			text += "\n" + plainText(tr("uk", "billing.invoice", x.Number, x.PlanName, money(x.Amount, x.Currency), billingDate(max(x.PeriodFrom, x.CreatedAt))))
		}
	}
	var ways []string
	if c.Email != "" && s.canMail() {
		subj := "Оплата хостингу до " + billingDate(c.PaidUntil)
		l := letter{Lang: "uk", Subject: "[" + contact.name + "] " + subj, Title: subj, Body: billingText(b, c), Foot: tr("uk", "mail.footer_billing", contact.name)}
		for _, x := range open {
			l.Rows = append(l.Rows, letterRow{Key: "Рахунок " + x.Number, Value: money(x.Amount, x.Currency) + ", оплатити до " + billingDate(max(x.PeriodFrom, x.CreatedAt))})
			if online := contact.online(context.Background(), l.Lang, x.Currency); online != "" {
				l.Rows = append(l.Rows, letterRow{Key: tr(l.Lang, "mail.invoice_methods"), Value: online})
			}
		}
		l.Button, l.URL = contact.button, contact.url
		if len(open) == 1 {
			contact.invoiceLink(&l, open[0].Number)
		}
		if err := s.sendBrandedLetter(s.mailFrom(), mailTo(c.Name, c.Email), l, contact.brand); err == nil {
			ways = append(ways, "e-mail")
		} else {
			s.log.Warn("billing mail", "user", c.Login, "err", err)
		}
	}
	if c.Telegram && s.tg != nil && s.tg.ready() {
		s.notify(notice{Cat: "billing", Users: []int64{c.ID}, NoMail: true, Text: func(string) string { return esc(text) }})
		ways = append(ways, "Telegram")
	}
	return strings.Join(ways, ", ")
}

func (s *Server) billingSuspend(c billingClient, after int) {
	// Decided again under the write lock, from the client as it is now: a
	// payment made since the round read the list keeps the sites on (and a
	// payment after this sees the flag and switches them back).
	var n int64
	err := s.inTx(func(tx *sql.Tx) error {
		var paidUntil int64
		var suspended bool
		var status string
		if err := tx.QueryRow(`SELECT paid_until, billing_suspended, status FROM users WHERE id = ?`, c.ID).Scan(&paidUntil, &suspended, &status); err != nil {
			return err
		}
		if suspended || status != "active" || paidUntil <= 0 || time.Now().Unix() <= paidUntil+int64(after)*86400 {
			return errChanged
		}
		res, err := tx.Exec(`UPDATE sites SET enabled = 0, billing_off = 1, updated_at = unixepoch()
			WHERE enabled = 1 AND sysuser_id IN (SELECT id FROM sysusers WHERE panel_user_id = ?)`, c.ID)
		if err != nil {
			return err
		}
		n, _ = res.RowsAffected()
		_, err = tx.Exec(`UPDATE users SET billing_suspended = 1 WHERE id = ?`, c.ID)
		return err
	})
	if err != nil {
		return
	}
	s.reapplyBilled(c.ID, true)
	s.holdDockerApps(c.ID, "hold")
	_, _ = s.db.Exec(`INSERT INTO audit (user_id, login, action, target, details) VALUES (?, 'billing', 'billing.suspend', ?, ?)`,
		c.ID, c.Login, fmt.Sprintf("%d sites off, paid until %s", n, billingDate(c.PaidUntil)))
	s.notify(notice{Cat: "billing", Admins: true, Text: func(l string) string {
		return tr(l, "billing.suspended", esc(c.Login), n)
	}})
}

func (s *Server) billingResume(userID int64, _ *User) {
	_, _ = s.db.Exec(`UPDATE users SET billing_suspended = 0 WHERE id = ?`, userID)
	s.reapplyBilled(userID, false)
	s.holdDockerApps(userID, "release")
}

// reapplyBilled queues an apply for each site billing switched (or will switch back).
func (s *Server) reapplyBilled(userID int64, off bool) {
	rows, err := s.db.Query(`SELECT s.id, s.domain FROM sites s JOIN sysusers o ON o.id = s.sysuser_id WHERE o.panel_user_id = ? AND s.billing_off = 1`, userID)
	if err != nil {
		return
	}
	type site struct {
		id     int64
		domain string
	}
	var list []site
	for rows.Next() {
		var x site
		if rows.Scan(&x.id, &x.domain) == nil {
			list = append(list, x)
		}
	}
	rows.Close()
	for _, x := range list {
		id := x.id
		if !off {
			// The apply reads the row: switch it on first.
			_, _ = s.db.Exec(`UPDATE sites SET enabled = 1, billing_off = 0, updated_at = unixepoch() WHERE id = ?`, id)
		}
		_, _ = s.enqueue("site.apply", &id, nil, x.domain, nil)
	}
}

// ---- e-mail ----

// sendmailPaths are where the mail program is looked for; tests set their own.
var sendmailPaths = []string{"/usr/sbin/sendmail", "/usr/lib/sendmail"}

func sendmailPath() string {
	for _, p := range sendmailPaths {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

// portalDomains are the sites in billing mode, for the settings page.
func (s *Server) portalDomains() []string {
	out := []string{}
	rows, err := s.db.Query(`SELECT domain FROM sites WHERE mode = 'billing' AND trashed = 0 AND id NOT IN (SELECT site FROM billing_shops WHERE site IS NOT NULL) ORDER BY domain`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var d string
		if rows.Scan(&d) == nil {
			out = append(out, d)
		}
	}
	return out
}
