package panel

import (
	"encoding/csv"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Billing reports: what came in and what was billed in a period, for the
// server's owner (shop 0), one Billing Pro shop, or a reseller's own shop.
// Sums in different currencies are never added together.

// reportScope says whose money a report counts: own (the server owner's
// clients and resellers), one shop, or every shop.
type reportScope struct {
	shop int64 // 0: own; >0: that shop; -1: all shops
}

func (sc reportScope) where() (string, []any) {
	switch {
	case sc.shop == 0:
		return "u.shop IS NULL", nil
	case sc.shop > 0:
		return "u.shop = ?", []any{sc.shop}
	}
	return "u.shop IS NOT NULL", nil
}

type reportPayment struct {
	ID       int64  `json:"id"`
	At       int64  `json:"at"`
	Login    string `json:"login"`
	Name     string `json:"name"`
	Email    string `json:"email"`
	Invoice  string `json:"invoice"`
	Plan     string `json:"plan"`
	Months   int    `json:"months"`
	Amount   int    `json:"amount"`
	Currency string `json:"currency"`
	Method   string `json:"method"` // liqpay | mono | paypal | transfer (invoice confirmed by hand) | hand (no invoice)
	Note     string `json:"note"`
	By       string `json:"by"`
	Reseller bool   `json:"reseller"` // paid by a reseller for their own plan
	Deleted  bool   `json:"deleted"`  // the client's account is gone
	Shop     string `json:"shop,omitempty"`
}

type reportInvoice struct {
	Number   string `json:"number"`
	At       int64  `json:"at"`
	Login    string `json:"login"`
	Plan     string `json:"plan"`
	Kind     string `json:"kind"`
	Months   int    `json:"months"`
	Amount   int    `json:"amount"`
	Currency string `json:"currency"`
	Status   string `json:"status"`
	PaidAt   int64  `json:"paid_at"`
	From     int64  `json:"period_from"`
	To       int64  `json:"period_to"`
}

// reportRange reads from and to (YYYY-MM-DD, both days included) in the
// server's zone; by default the last 12 months with this one.
func reportRange(r *http.Request) (time.Time, time.Time, bool) {
	now := nowLocal()
	loc := now.Location()
	to := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, 1)
	from := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, loc).AddDate(0, -11, 0)
	q := r.URL.Query()
	if v := q.Get("from"); v != "" {
		t, err := time.ParseInLocation("2006-01-02", v, loc)
		if err != nil {
			return from, to, false
		}
		from = t
	}
	if v := q.Get("to"); v != "" {
		t, err := time.ParseInLocation("2006-01-02", v, loc)
		if err != nil {
			return from, to, false
		}
		to = t.AddDate(0, 0, 1)
	}
	return from, to, to.After(from) && to.Sub(from) <= 6*366*24*time.Hour
}

func (s *Server) reportPayments(sc reportScope, from, to time.Time) ([]reportPayment, error) {
	scope, args := sc.where()
	cur := s.billing().Currency
	q := `SELECT p.id, p.created_at, u.login, trim(u.first_name||' '||u.last_name), u.email,
		coalesce((SELECT i.number FROM invoices i WHERE i.payment_id=p.id LIMIT 1),''),
		coalesce((SELECT i.plan_name FROM invoices i WHERE i.payment_id=p.id LIMIT 1),
			CASE WHEN pl.shop IS NULL THEN coalesce(pl.name,'') ELSE substr(pl.name,instr(pl.name,':')+1) END),
		p.months, p.amount, CASE WHEN p.currency='' THEN ? ELSE p.currency END,
		CASE WHEN EXISTS(SELECT 1 FROM invoices i WHERE i.payment_id=p.id)
			THEN coalesce((SELECT o.provider FROM online_payments o JOIN invoices i ON i.id=o.invoice_id WHERE i.payment_id=p.id AND o.status='paid' LIMIT 1),'transfer')
			ELSE 'hand' END,
		p.note, p.created_by, u.role='reseller' OR EXISTS(SELECT 1 FROM billing_shops b WHERE b.reseller=u.id), 0,
		coalesce((SELECT b.title FROM billing_shops b WHERE b.id=u.shop),'')
		FROM payments p JOIN users u ON u.id=p.user_id LEFT JOIN hosting_plans pl ON pl.id=u.plan_id
		WHERE ` + scope + ` AND p.created_at>=? AND p.created_at<?`
	all := append([]any{cur}, args...)
	all = append(all, from.Unix(), to.Unix())
	if sc.shop == 0 {
		// Deleted accounts leave their payments in the archive; their shop
		// is not known, so they count for the server's owner.
		q += ` UNION ALL SELECT a.id, a.created_at, a.login, '', '',
			coalesce((SELECT i.number FROM invoices_archive i WHERE i.payment_id=a.id AND i.user_id=a.user_id LIMIT 1),''),
			coalesce((SELECT i.plan_name FROM invoices_archive i WHERE i.payment_id=a.id AND i.user_id=a.user_id LIMIT 1),''),
			a.months, a.amount, CASE WHEN a.currency='' THEN ? ELSE a.currency END,
			CASE WHEN EXISTS(SELECT 1 FROM invoices_archive i WHERE i.payment_id=a.id AND i.user_id=a.user_id) THEN 'transfer' ELSE 'hand' END,
			a.note, a.created_by, 0, 1, ''
			FROM payments_archive a WHERE a.created_at>=? AND a.created_at<?`
		all = append(all, cur, from.Unix(), to.Unix())
	}
	rows, err := s.db.Query(`SELECT * FROM (`+q+`) ORDER BY 2, 1`, all...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []reportPayment{}
	for rows.Next() {
		var p reportPayment
		if err := rows.Scan(&p.ID, &p.At, &p.Login, &p.Name, &p.Email, &p.Invoice, &p.Plan, &p.Months, &p.Amount, &p.Currency, &p.Method, &p.Note, &p.By, &p.Reseller, &p.Deleted, &p.Shop); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Server) reportInvoices(sc reportScope, from, to time.Time) ([]reportInvoice, error) {
	scope, args := sc.where()
	cur := s.billing().Currency
	all := append([]any{cur}, args...)
	all = append(all, from.Unix(), to.Unix())
	rows, err := s.db.Query(`SELECT i.number, i.created_at, u.login, i.plan_name, i.kind, i.months, i.amount,
		CASE WHEN i.currency='' THEN ? ELSE i.currency END, i.status, coalesce(i.paid_at,0), i.period_from, i.period_to
		FROM invoices i JOIN users u ON u.id=i.user_id WHERE `+scope+` AND i.created_at>=? AND i.created_at<? ORDER BY i.created_at, i.id`, all...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []reportInvoice{}
	for rows.Next() {
		var x reportInvoice
		if err := rows.Scan(&x.Number, &x.At, &x.Login, &x.Plan, &x.Kind, &x.Months, &x.Amount, &x.Currency, &x.Status, &x.PaidAt, &x.From, &x.To); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

type moneyRow struct {
	Key      string `json:"key"`
	Currency string `json:"currency"`
	Amount   int    `json:"amount"`
	Count    int    `json:"count"`
}

// group adds amounts by key and currency, the biggest first.
func group(items int, key func(int) (string, string, int)) []moneyRow {
	m := map[[2]string]*moneyRow{}
	for i := range items {
		k, c, v := key(i)
		r := m[[2]string{k, c}]
		if r == nil {
			r = &moneyRow{Key: k, Currency: c}
			m[[2]string{k, c}] = r
		}
		r.Amount += v
		r.Count++
	}
	out := []moneyRow{}
	for _, r := range m {
		out = append(out, *r)
	}
	sort.Slice(out, func(a, b int) bool {
		if out[a].Currency != out[b].Currency {
			return out[a].Currency < out[b].Currency
		}
		if out[a].Amount != out[b].Amount {
			return out[a].Amount > out[b].Amount
		}
		return out[a].Key < out[b].Key
	})
	return out
}

func month(at int64) string { return time.Unix(at, 0).In(nowLocal().Location()).Format("2006-01") }

// report builds the whole answer for a shop and a period.
func (s *Server) report(sc reportScope, from, to time.Time) (map[string]any, error) {
	pays, err := s.reportPayments(sc, from, to)
	if err != nil {
		return nil, err
	}
	invs, err := s.reportInvoices(sc, from, to)
	if err != nil {
		return nil, err
	}
	// The same months a year before, to compare.
	prev, err := s.reportPayments(sc, from.AddDate(-1, 0, 0), to.AddDate(-1, 0, 0))
	if err != nil {
		return nil, err
	}
	months := []string{}
	for m := time.Date(from.Year(), from.Month(), 1, 0, 0, 0, 0, from.Location()); m.Before(to); m = m.AddDate(0, 1, 0) {
		months = append(months, m.Format("2006-01"))
	}
	type mrow struct {
		Month    string `json:"month"`
		Currency string `json:"currency"`
		Received int    `json:"received"`
		Invoiced int    `json:"invoiced"`
		Previous int    `json:"previous"`
	}
	byMonth := map[[2]string]*mrow{}
	currencies := map[string]bool{}
	at := func(m, c string) *mrow {
		currencies[c] = true
		r := byMonth[[2]string{m, c}]
		if r == nil {
			r = &mrow{Month: m, Currency: c}
			byMonth[[2]string{m, c}] = r
		}
		return r
	}
	for _, p := range pays {
		at(month(p.At), p.Currency).Received += p.Amount
	}
	for _, i := range invs {
		if i.Status != "cancelled" {
			at(month(i.At), i.Currency).Invoiced += i.Amount
		}
	}
	for _, p := range prev {
		if t := time.Unix(p.At, 0).AddDate(1, 0, 0); !t.Before(from) && t.Before(to) {
			at(t.In(from.Location()).Format("2006-01"), p.Currency).Previous += p.Amount
		}
	}
	series := []mrow{}
	for c := range currencies {
		for _, m := range months {
			r := byMonth[[2]string{m, c}]
			if r == nil {
				r = &mrow{Month: m, Currency: c}
			}
			series = append(series, *r)
		}
	}
	sort.SliceStable(series, func(a, b int) bool { return series[a].Currency < series[b].Currency })
	open := 0
	type total struct {
		Currency  string `json:"currency"`
		Received  int    `json:"received"`
		Payments  int    `json:"payments"`
		Invoiced  int    `json:"invoiced"`
		Invoices  int    `json:"invoices"`
		Unpaid    int    `json:"unpaid"`
		Previous  int    `json:"previous"`
		Resellers int    `json:"resellers"` // of received: paid by resellers for their plans
	}
	totals := map[string]*total{}
	tot := func(c string) *total {
		if totals[c] == nil {
			totals[c] = &total{Currency: c}
		}
		return totals[c]
	}
	for _, p := range pays {
		t := tot(p.Currency)
		t.Received += p.Amount
		t.Payments++
		if p.Reseller {
			t.Resellers += p.Amount
		}
	}
	for _, i := range invs {
		if i.Status == "cancelled" {
			continue
		}
		t := tot(i.Currency)
		t.Invoiced += i.Amount
		t.Invoices++
		if i.Status == "unpaid" || i.Status == "claimed" {
			t.Unpaid += i.Amount
			open++
		}
	}
	for _, p := range prev {
		tot(p.Currency).Previous += p.Amount
	}
	tl := []total{}
	for _, t := range totals {
		tl = append(tl, *t)
	}
	sort.Slice(tl, func(a, b int) bool { return tl[a].Currency < tl[b].Currency })
	// New clients: the first payment of an account falls in the period.
	scope, args := sc.where()
	var fresh int
	_ = s.db.QueryRow(`SELECT count(*) FROM users u WHERE `+scope+` AND u.role IN ('user','reseller') AND
		(SELECT min(created_at) FROM payments x WHERE x.user_id=u.id) BETWEEN ? AND ?`, append(args, from.Unix(), to.Unix()-1)...).Scan(&fresh)
	top := group(len(pays), func(i int) (string, string, int) { return pays[i].Login, pays[i].Currency, pays[i].Amount })
	if len(top) > 10 {
		top = top[:10]
	}
	return map[string]any{
		"from": from.Format("2006-01-02"), "to": to.AddDate(0, 0, -1).Format("2006-01-02"),
		"totals": tl, "months": series, "open_invoices": open, "new_clients": fresh,
		"methods": group(len(pays), func(i int) (string, string, int) { return pays[i].Method, pays[i].Currency, pays[i].Amount }),
		"plans":   group(len(pays), func(i int) (string, string, int) { return pays[i].Plan, pays[i].Currency, pays[i].Amount }),
		"top":     top,
		"shops": func() []moneyRow {
			if sc.shop >= 0 {
				return nil
			}
			return group(len(pays), func(i int) (string, string, int) { return pays[i].Shop, pays[i].Currency, pays[i].Amount })
		}(),
		"payments": func() []reportPayment {
			if len(pays) > 500 {
				return pays[len(pays)-500:]
			}
			return pays
		}(),
	}, nil
}

// handleReport is the server owner's own money: clients without a shop,
// resellers paying for their plans, and deleted accounts.
func (s *Server) handleReport(w http.ResponseWriter, r *http.Request) {
	s.serveReport(w, r, reportScope{})
}

// handleShopReport is the money of Billing Pro shops, which belongs to
// their resellers: an administrator picks a shop (?shop=ID or all), a
// reseller always gets their own.
func (s *Server) handleShopReport(w http.ResponseWriter, r *http.Request) {
	shopAccess.RLock()
	defer shopAccess.RUnlock()
	u := userFrom(r)
	if u.Guest || !s.moduleAllowed(u, "billingpro") {
		apiError(w, 403, "forbidden")
		return
	}
	sc := reportScope{shop: s.shopID(u.ID)}
	if !u.IsAdmin() {
		if sc.shop == 0 {
			apiError(w, 403, "forbidden")
			return
		}
	} else if v := r.URL.Query().Get("shop"); v == "" || v == "all" {
		sc.shop = -1
	} else {
		id, err := strconv.ParseInt(v, 10, 64)
		var one int
		if err != nil || id <= 0 || s.db.QueryRow("SELECT 1 FROM billing_shops WHERE id=?", id).Scan(&one) != nil {
			apiError(w, 404, "not_found")
			return
		}
		sc.shop = id
	}
	s.serveReport(w, r, sc)
}

func (s *Server) serveReport(w http.ResponseWriter, r *http.Request, sc reportScope) {
	from, to, ok := reportRange(r)
	if !ok {
		apiError(w, 400, "report_range")
		return
	}
	switch r.URL.Query().Get("format") {
	case "":
		out, err := s.report(sc, from, to)
		if err != nil {
			s.log.Error("billing report", "err", err)
			apiError(w, 500, "internal")
			return
		}
		writeJSON(w, 200, out)
	case "csv":
		s.reportCSV(w, r, sc, from, to)
	default:
		apiError(w, 400, "bad_request")
	}
}

func money2(v int) string { return fmt.Sprintf("%d.%02d", v/100, v%100) }

func (s *Server) reportCSV(w http.ResponseWriter, r *http.Request, sc reportScope, from, to time.Time) {
	kind := r.URL.Query().Get("kind")
	var head []string
	var rows [][]string
	day := func(at int64) string {
		if at == 0 {
			return ""
		}
		return time.Unix(at, 0).In(from.Location()).Format("2006-01-02 15:04")
	}
	switch kind {
	case "payments":
		list, err := s.reportPayments(sc, from, to)
		if err != nil {
			apiError(w, 500, "internal")
			return
		}
		head = []string{"date", "login", "name", "email", "invoice", "plan", "months", "amount", "currency", "method", "note", "recorded_by", "reseller", "deleted", "shop"}
		for _, p := range list {
			rows = append(rows, []string{day(p.At), p.Login, p.Name, p.Email, p.Invoice, p.Plan, strconv.Itoa(p.Months), money2(p.Amount), p.Currency, p.Method, p.Note, p.By, strconv.FormatBool(p.Reseller), strconv.FormatBool(p.Deleted), p.Shop})
		}
	case "invoices":
		list, err := s.reportInvoices(sc, from, to)
		if err != nil {
			apiError(w, 500, "internal")
			return
		}
		head = []string{"number", "date", "login", "plan", "kind", "months", "amount", "currency", "status", "paid_at", "period_from", "period_to"}
		for _, i := range list {
			rows = append(rows, []string{i.Number, day(i.At), i.Login, i.Plan, i.Kind, strconv.Itoa(i.Months), money2(i.Amount), i.Currency, i.Status, day(i.PaidAt), day(i.From), day(i.To)})
		}
	default:
		apiError(w, 400, "bad_request")
		return
	}
	name := fmt.Sprintf("%s-%s-%s.csv", kind, from.Format("2006-01-02"), to.AddDate(0, 0, -1).Format("2006-01-02"))
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	// A BOM, so that spreadsheet programs read the letters right.
	_, _ = w.Write([]byte("\ufeff"))
	cw := csv.NewWriter(w)
	_ = cw.Write(head)
	for _, row := range rows {
		for i, v := range row {
			// A cell starting with these is taken for a formula.
			if v != "" && strings.ContainsRune("=+-@\t\r", rune(v[0])) && i != 7 {
				row[i] = "'" + v
			}
		}
		_ = cw.Write(row)
	}
	cw.Flush()
}
