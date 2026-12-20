package panel

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"sova/internal/auth"
)

// Paying invoices online. The administrator switches the ways to pay on and
// off; the client picks one at an invoice. The panel learns of the money in
// three ways, each of which only makes it ask the provider: the client comes
// back, the provider calls the hook, or the loop gets to it (a panel without
// a public address gets no calls).

const payOnlineKey = "pay_online"

type PayOnline struct {
	Message string  `json:"message,omitempty"`
	Manual  bool    `json:"manual"` // the administrator's message and "I have paid"
	LiqPay  payKeys `json:"liqpay"`
	Mono    payKeys `json:"mono"`
	PayPal  payKeys `json:"paypal"`
}

func (s *Server) payOnline() PayOnline {
	return s.merchant(0)
}

func (p *PayOnline) keys(provider string) *payKeys {
	switch provider {
	case "liqpay":
		return &p.LiqPay
	case "mono":
		return &p.Mono
	case "paypal":
		return &p.PayPal
	}
	return nil
}

func (p PayOnline) anyOnline() bool { return p.LiqPay.On || p.Mono.On || p.PayPal.On }

type onlinePayment struct {
	ID        int64
	Key       string
	InvoiceID int64  // 0: the invoice went with its client
	Number    string // the invoice's
	Login     string
	Provider  string
	Ref       string
	Amount    int
	Currency  string
	URL       string
	Back      string
	Test      bool // made with test keys: pays nothing
	Status    string
	CheckedAt int64
	CreatedAt int64
}

const onlineCols = `id, key, COALESCE(invoice_id, 0), number, login, provider, ref, amount, currency, url, back, test, status, checked_at, created_at FROM online_payments `

func scanOnline(row interface{ Scan(...any) error }) (*onlinePayment, error) {
	var p onlinePayment
	err := row.Scan(&p.ID, &p.Key, &p.InvoiceID, &p.Number, &p.Login, &p.Provider, &p.Ref, &p.Amount, &p.Currency, &p.URL, &p.Back, &p.Test, &p.Status, &p.CheckedAt, &p.CreatedAt)
	return &p, err
}

func (s *Server) onlinePayments(where string, args ...any) []onlinePayment {
	rows, err := s.db.Query(`SELECT `+onlineCols+where, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var list []onlinePayment
	for rows.Next() {
		if p, err := scanOnline(rows); err == nil {
			list = append(list, *p)
		}
	}
	return list
}

// ---- the administrator ----

func (s *Server) handlePayOnline(w http.ResponseWriter, r *http.Request) {
	shop := s.orderOwner(r)
	p := s.merchant(shop)
	for _, name := range payProviders {
		if k := p.keys(name); k.Secret != "" {
			k.Secret = secretMask
		}
	}
	type reviewRow struct {
		ID       int64  `json:"id"`
		Provider string `json:"provider"`
		Invoice  string `json:"invoice"`
		Login    string `json:"login"`
		Amount   int    `json:"amount"`
		Currency string `json:"currency"`
		At       int64  `json:"at"`
		Unknown  bool   `json:"unknown"` // the provider never said how it ended
		Gone     bool   `json:"gone"`    // the client was deleted
	}
	review := []reviewRow{}
	if rows, err := s.db.Query(`SELECT id, provider, number, login, amount, currency, created_at, status = 'unknown', invoice_id IS NULL
		FROM online_payments WHERE merchant=? AND status IN ('review', 'unknown') ORDER BY id`, shop); err == nil {
		for rows.Next() {
			var x reviewRow
			if rows.Scan(&x.ID, &x.Provider, &x.Invoice, &x.Login, &x.Amount, &x.Currency, &x.At, &x.Unknown, &x.Gone) == nil {
				x.Provider = payLabels[x.Provider]
				review = append(review, x)
			}
		}
		rows.Close()
	}
	writeJSON(w, 200, map[string]any{"methods": p, "iso": isoCurrency(s.billing().Currency), "review": review})
}

var payKeyRe = regexp.MustCompile(`^[\x21-\x7e]{6,300}$`)

// payOnlineMu: two switches flipped at once both stay flipped.
var payOnlineMu sync.Mutex

// handlePayOnlineSet switches one way to pay and keeps its keys.
func (s *Server) handlePayOnlineSet(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var input struct {
		payKeys
		Message string `json:"message"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	in := input.payKeys
	payOnlineMu.Lock()
	defer payOnlineMu.Unlock()
	shop := s.orderOwner(r)
	p := s.merchant(shop)
	if name == "instructions" && shop > 0 {
		if len(input.Message) > 4000 {
			apiError(w, 400, "bad_request")
			return
		}
		p.Message = strings.TrimSpace(input.Message)
	} else if name == "manual" {
		p.Manual = in.On
	} else {
		if p.keys(name) == nil {
			apiError(w, 404, "not_found")
			return
		}
		if in.Secret == secretMask {
			in.Secret = p.keys(name).Secret
		}
		if what := s.setPayKeys(r.Context(), &p, name, in); what != "" {
			apiError(w, 400, "pay_online", what)
			return
		}
	}
	if !p.Manual && !p.anyOnline() {
		apiError(w, 400, "pay_online", "none")
		return
	}
	if err := s.setSetting(merchantKey(shop), p); err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, userFrom(r), "billing.pay_method", name, true, map[bool]string{true: "on", false: "off"}[in.On])
	s.handlePayOnline(w, r)
}

// handlePayReviewed: the administrator has dealt with money that came for a
// closed invoice.
func (s *Server) handlePayReviewed(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	res, err := s.db.Exec(`UPDATE online_payments SET status = 'seen' WHERE id = ? AND merchant=? AND status IN ('review', 'unknown')`, id, s.orderOwner(r))
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		apiError(w, 404, "not_found")
		return
	}
	s.audit(r, userFrom(r), "billing.pay_reviewed", strconv.FormatInt(id, 10), true, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// ---- the client ----

type payOption struct {
	Name     string  `json:"name"`
	Label    string  `json:"label"`
	Test     bool    `json:"test"`
	Currency string  `json:"currency"` // what is charged
	Rate     float64 `json:"rate"`     // of it for one unit of the price
}

// payOptions are the online ways a client can pay a price in this currency.
func (p PayOnline) payOptions(ctx context.Context, currency string) []payOption {
	out := []payOption{}
	iso := isoCurrency(currency)
	if iso == "" {
		return out
	}
	for _, name := range payProviders {
		k := p.keys(name)
		if !k.On || !k.complete(name) {
			continue
		}
		to := chargeCurrency(name, iso)
		if r, ok := chargeRate(ctx, iso, to); ok {
			out = append(out, payOption{Name: name, Label: payLabels[name], Test: k.test(name), Currency: to, Rate: r})
		}
	}
	return out
}

// payOpening has a lock for every invoice being paid: two presses at once
// wait for each other, and the second gets the first one's link.
var payOpening sync.Map

// handleInvoicePay opens a payment for an invoice at a provider.
func (s *Server) handleInvoicePay(w http.ResponseWriter, r *http.Request) {
	if !s.billing().Enabled {
		apiError(w, 404, "billing_off")
		return
	}
	x, ok := s.myInvoice(w, r)
	if !ok {
		return
	}
	var in struct {
		Provider string `json:"provider"`
		Portal   bool   `json:"portal"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	shop := s.clientMerchant(x.UserID)
	if shop < 0 || shop > 0 && (!s.proEnabled() || !s.shopActive(shop)) {
		apiError(w, 403, "forbidden")
		return
	}
	if s.noSeat(x.UserID) {
		apiError(w, 409, "shop_full")
		return
	}
	p := s.merchant(shop)
	var opt *payOption
	for _, o := range p.payOptions(r.Context(), x.Currency) {
		if o.Name == in.Provider {
			opt = &o
		}
	}
	if opt == nil {
		apiError(w, 409, "pay_online", "off")
		return
	}
	mu, _ := payOpening.LoadOrStore(x.Number, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	defer mu.(*sync.Mutex).Unlock()
	// Money may be there already from an attempt that was not followed up.
	for _, p := range s.onlinePayments(`WHERE invoice_id = ? AND status = 'created' ORDER BY id DESC LIMIT 5`, x.ID) {
		s.settleOnline(r.Context(), p.ID)
	}
	x, err := s.invoice(x.ID)
	if err != nil || (x.Status != "unpaid" && x.Status != "claimed") {
		apiError(w, 409, "invoice_closed")
		return
	}
	amount := int(math.Ceil(float64(x.Amount)*opt.Rate - 1e-6))
	if amount < 1 {
		apiError(w, 409, "pay_online", "off")
		return
	}
	// Pressed again: the same payment, not a second one to pay by mistake.
	if list := s.onlinePayments(`WHERE invoice_id = ? AND merchant = ? AND provider = ? AND amount = ? AND currency = ? AND test = ? AND status = 'created' AND url != '' AND created_at > unixepoch() - 1200 ORDER BY id DESC LIMIT 1`,
		x.ID, shop, in.Provider, amount, opt.Currency, opt.Test); len(list) == 1 {
		writeJSON(w, 200, map[string]any{"url": list[0].URL})
		return
	}
	u := userFrom(r)
	scheme := "https://"
	if s.cfg.InsecureHTTP {
		scheme = "http://"
	}
	key := auth.RandomPassword(32)
	hook := scheme + r.Host + "/hooks/pay/" + key
	back := "/payment"
	if in.Portal {
		back = "/"
	}
	res, err := s.db.Exec(`INSERT INTO online_payments (key, invoice_id, number, login, provider, amount, currency, back, test,merchant) VALUES (?,?,?,?,?,?,?,?,?,?)`,
		key, x.ID, x.Number, x.Login, in.Provider, amount, opt.Currency, back, opt.Test, shop)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	id, _ := res.LastInsertId()
	lang := "uk"
	if u.Lang == "en" {
		lang = "en"
	}
	p = s.merchant(shop)
	if p.keys(in.Provider).test(in.Provider) != opt.Test { // switched this very moment
		_, _ = s.db.Exec(`UPDATE online_payments SET status = 'failed' WHERE id = ?`, id)
		apiError(w, 502, "pay_online", "open")
		return
	}
	ref, link, err := openPayment(r.Context(), in.Provider, *p.keys(in.Provider), payOrder{
		Key: key, Amount: amount, Currency: opt.Currency, Lang: lang, Back: hook + "/back", Hook: hook,
		Text: tr(lang, "billing.pay_text", x.Number, u.Login),
	})
	if err != nil {
		_, _ = s.db.Exec(`UPDATE online_payments SET status = 'failed' WHERE id = ?`, id)
		s.log.Warn("online payment", "provider", in.Provider, "invoice", x.Number, "err", err)
		apiError(w, 502, "pay_online", "open")
		return
	}
	if _, err := s.db.Exec(`UPDATE online_payments SET ref = ?, url = ? WHERE id = ?`, ref, link, id); err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, u, "billing.pay_online", x.Number, true, opt.Label)
	writeJSON(w, 200, map[string]any{"url": link})
}

// handlePayCheck: the client is back from the provider.
func (s *Server) handlePayCheck(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var owner int64
	if s.db.QueryRow(`SELECT i.user_id FROM online_payments o JOIN invoices i ON i.id = o.invoice_id WHERE o.id = ?`, id).Scan(&owner) != nil || owner != userFrom(r).ID {
		apiError(w, 404, "not_found")
		return
	}
	writeJSON(w, 200, map[string]string{"status": s.settleOnline(r.Context(), id)})
}

// handlePayHook: the provider says something happened. What it says is not
// read; the payment is looked up there.
func (s *Server) handlePayHook(w http.ResponseWriter, r *http.Request) {
	list := s.onlinePayments(`WHERE key = ?`, r.PathValue("key"))
	if len(list) == 0 {
		http.NotFound(w, r)
		return
	}
	// An attempt given up on is asked about again: its link may still work.
	if p := list[0]; (p.Status == "created" || p.Status == "failed" || p.Status == "unknown") && p.Ref != "" && time.Now().Unix()-p.CheckedAt >= 2 {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			s.settleOnline(ctx, p.ID)
		}()
	}
	w.WriteHeader(200)
}

// handlePayBack: the provider sends the client here, by GET or POST, and the
// page they left takes over.
func (s *Server) handlePayBack(w http.ResponseWriter, r *http.Request) {
	list := s.onlinePayments(`WHERE key = ?`, r.PathValue("key"))
	if len(list) == 0 {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, list[0].Back+"?pay="+strconv.FormatInt(list[0].ID, 10), http.StatusSeeOther)
}

// ---- the money ----

var settling sync.Map // ids being asked about now

// waitingStatus: what may still become paid. An attempt is given up on after
// a while, but the provider may call about it later.
const waitingStatus = `status IN ('created', 'failed', 'unknown')`

// settleOnline asks the provider about a payment and, when the money is
// there, pays the invoice. It returns the payment's status: created (not
// yet), declined (not yet, and the last try failed), paid, failed, test (it
// went through, with test keys: nothing is paid), review or unknown.
func (s *Server) settleOnline(ctx context.Context, id int64) string {
	list := s.onlinePayments(`WHERE id = ?`, id)
	if len(list) == 0 {
		return "failed"
	}
	if _, busy := settling.LoadOrStore(id, true); busy {
		return list[0].Status
	}
	defer settling.Delete(id)
	list = s.onlinePayments(`WHERE id = ? AND ref != '' AND `+waitingStatus, id)
	if len(list) == 0 {
		if list = s.onlinePayments(`WHERE id = ?`, id); len(list) == 0 {
			return "failed"
		}
		return list[0].Status
	}
	p := list[0]
	_, _ = s.db.Exec(`UPDATE online_payments SET checked_at = unixepoch() WHERE id = ?`, id)
	// The invoice may have gone with its client; the money is asked about
	// all the same.
	x, err := s.invoice(p.InvoiceID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && x.Number != p.Number) {
		x = &Invoice{Number: p.Number, Login: p.Login, Status: "gone"}
	} else if err != nil {
		return p.Status
	}
	var merchant int64
	if s.db.QueryRow("SELECT merchant FROM online_payments WHERE id=?", id).Scan(&merchant) != nil {
		return p.Status
	}
	cfg := s.merchant(merchant)
	keys := *cfg.keys(p.Provider)
	if keys.test(p.Provider) != p.Test {
		return p.Status // the keys now in place know nothing of it
	}
	open := x.Status == "unpaid" || x.Status == "claimed"
	st, err := askPayment(ctx, p.Provider, keys, payOrder{Key: p.Key, Ref: p.Ref}, open)
	if err != nil {
		s.log.Warn("online payment check", "provider", p.Provider, "invoice", x.Number, "err", err)
		return p.Status
	}
	_, _ = s.db.Exec(`UPDATE online_payments SET answered_at = unixepoch() WHERE id = ?`, id)
	switch st.Status {
	case "failed":
		if _, err := s.db.Exec("UPDATE online_payments SET status='failed' WHERE id=? AND status='created' AND created_at < unixepoch()-?", id, onlineWait); err != nil {
			s.log.Warn("record decline", "err", err)
		}
		return "declined" // they may still try another card on the same page
	case "pending":
		return p.Status
	}
	label := payLabels[p.Provider]
	sum := money(st.Amount, st.Currency)
	if p.Test {
		// No money moved: the invoice waits on.
		res, err := s.db.Exec(`UPDATE online_payments SET status = 'test' WHERE id = ? AND `+waitingStatus, id)
		if err != nil {
			return p.Status
		}
		if n, _ := res.RowsAffected(); n == 1 {
			s.notify(notice{Cat: "billing", Admins: true, Text: func(l string) string {
				return tr(l, "billing.online_test", esc(sum), label, esc(x.Login), esc(x.Number))
			}})
		}
		return "test"
	}
	if st.Amount != p.Amount || st.Currency != p.Currency || x.ID == 0 {
		return s.reviewOnline(&p, x, label, sum)
	}
	err = s.payInvoiceWith(x, label, func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE online_payments SET status = 'paid' WHERE id = ? AND test = 0 AND invoice_id = ? AND `+waitingStatus, id, x.ID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return errChanged
		}
		return nil
	})
	switch {
	case err == nil:
	case errors.Is(err, errInvoiceClosed):
		return s.reviewOnline(&p, x, label, sum)
	default:
		s.log.Warn("online payment record", "invoice", x.Number, "err", err)
		return p.Status // asked again by the loop
	}
	_, _ = s.db.Exec(`INSERT INTO audit (user_id, login, action, target, details) VALUES (?, ?, 'billing.invoice_paid', ?, ?)`,
		x.UserID, x.Login, x.Number, label+" "+sum)
	s.notify(notice{Cat: "billing", Admins: true, Text: func(l string) string {
		return tr(l, "billing.online_paid", esc(x.Login), esc(x.Number), esc(sum), label)
	}})
	return "paid"
}

// reviewOnline: money came that no open invoice waits for. A person decides.
func (s *Server) reviewOnline(p *onlinePayment, x *Invoice, label, sum string) string {
	res, err := s.db.Exec(`UPDATE online_payments SET status = 'review' WHERE id = ? AND `+waitingStatus, p.ID)
	if err != nil {
		return p.Status
	}
	if n, _ := res.RowsAffected(); n == 1 {
		s.notify(notice{Cat: "billing", Admins: true, Text: func(l string) string {
			return tr(l, "billing.online_review", esc(sum), label, esc(x.Login), esc(x.Number))
		}})
	}
	return "review"
}

const (
	onlineWait  = 3 * 24 * 3600  // how long an attempt is followed
	onlineLimit = 14 * 24 * 3600 // and how long when the provider does not answer
)

func (s *Server) onlineLoop(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.onlineRound(ctx)
		}
	}
}

// onlineRound asks about the attempts still open, the older the more seldom.
func (s *Server) onlineRound(ctx context.Context) {
	for _, p := range s.onlinePayments(`WHERE status = 'created' AND ref != '' AND unixepoch() - checked_at >= MAX(60, (unixepoch() - created_at) / 10) ORDER BY checked_at LIMIT 20`) {
		s.settleOnline(ctx, p.ID)
	}
	// Pending or unrecorded funds still need reconciliation.
	_, _ = s.db.Exec("UPDATE online_payments SET status='failed' WHERE status='created' AND created_at < unixepoch()-? AND (ref='' OR test=1)", onlineWait)
	_, _ = s.db.Exec(`UPDATE online_payments SET status = 'unknown' WHERE status = 'created' AND created_at < unixepoch() - ?`, onlineLimit)
}

// setPayKeys checks and puts in keys of one provider; what went wrong, or "".
// Keys turned on are tried with the provider when they are new.
func (s *Server) setPayKeys(ctx context.Context, p *PayOnline, name string, in payKeys) string {
	k := p.keys(name)
	was := *k
	in.ID, in.Secret = strings.TrimSpace(in.ID), strings.TrimSpace(in.Secret)
	if name == "mono" {
		in.ID = ""
	}
	if name != "paypal" {
		in.Sandbox = false
	}
	if (in.ID != "" && !payKeyRe.MatchString(in.ID)) || (in.Secret != "" && !payKeyRe.MatchString(in.Secret)) || (in.On && !in.complete(name)) {
		return "incomplete"
	}
	if in.On && isoCurrency(s.billing().Currency) == "" {
		return "currency"
	}
	changed := was.ID != in.ID || was.Secret != in.Secret || was.Sandbox != in.Sandbox
	if in.On && (changed || !was.On) {
		if err := checkPayKeys(ctx, name, in); err != nil {
			if errors.Is(err, errPayKeys) {
				return "keys"
			}
			return "unreachable"
		}
	}
	*k = in
	return ""
}
