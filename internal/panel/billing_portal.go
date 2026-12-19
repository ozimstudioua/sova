package panel

import (
	"database/sql"
	"errors"
	"net/http"
	"net/mail"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"sova/internal/auth"
)

// The billing site: a domain of its own (site mode "billing") where
// visitors see the plans and order one, and clients sign in to see their
// plan, invoices and how to pay, and to change the plan. It shows only when
// the administrator switched billing on. Only the calls it needs answer
// there; the rest of the panel stays on the panel's address.

type BillingOrder struct {
	Currency     string `json:"currency,omitempty"`
	Discount     int    `json:"discount,omitempty"`
	Registration string `json:"registration,omitempty"`
	Amount       int    `json:"amount,omitempty"`
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	Email        string `json:"email"`
	Phone        string `json:"phone"`
	PlanID       *int64 `json:"plan_id"`
	PlanName     string `json:"plan_name"`
	Comment      string `json:"comment"`
	Status       string `json:"status"`
	UserID       *int64 `json:"user_id"`
	CreatedAt    int64  `json:"created_at"`
}

func (s *Server) billingOrders(where string, args ...any) []BillingOrder {
	rows, err := s.db.Query(`SELECT id, name, email, phone, plan_id, plan_name, comment, status, user_id, created_at,discount,registration,quoted,quoted_currency FROM billing_orders `+where, args...)
	if err != nil {
		return []BillingOrder{}
	}
	defer rows.Close()
	list := []BillingOrder{}
	for rows.Next() {
		var o BillingOrder
		var plan, user sql.NullInt64
		if rows.Scan(&o.ID, &o.Name, &o.Email, &o.Phone, &plan, &o.PlanName, &o.Comment, &o.Status, &user, &o.CreatedAt, &o.Discount, &o.Registration, &o.Amount, &o.Currency) == nil {
			if plan.Valid {
				o.PlanID = &plan.Int64
			}
			if user.Valid {
				o.UserID = &user.Int64
			}
			list = append(list, o)
		}
	}
	return list
}

// orderLimit: a visitor may send a few orders an hour.
var orderLimit = struct {
	once sync.Once
	l    *auth.Limiter
}{}

func orderLimiter() *auth.Limiter {
	orderLimit.once.Do(func() { orderLimit.l = auth.NewLimiter(5, time.Hour) })
	return orderLimit.l
}

// handlePortal is what the billing site shows anyone.
func (s *Server) handlePortal(w http.ResponseWriter, r *http.Request) {
	b := s.billing()
	if !b.Enabled || portalOwner(r) == 0 && s.resellersOnly(b) {
		apiError(w, 404, "billing_off")
		return
	}
	if owner := portalOwner(r); owner != 0 {
		var brand BrandPublic
		var intro, logo, headline, contacts string
		if s.db.QueryRow("SELECT title,color,intro,logo,headline,contacts FROM billing_shops WHERE id=? AND enabled=1", owner).Scan(&brand.Name, &brand.Color, &intro, &logo, &headline, &contacts) != nil {
			apiError(w, 404, "billing_off")
			return
		}
		brand.Logo = shopLogoURL(logo)
		writeJSON(w, 200, map[string]any{"brand": brand, "intro": intro, "headline": headline, "contacts": contacts, "posts": s.shopRows(shopPosts+"AND published=1 ORDER BY id DESC", owner), "pro": true, "currency": b.Currency, "plans": s.offers(owner), "orders": s.ordersOpen(b, owner), "panel_url": s.panelURL()})
		return
	}
	writeJSON(w, 200, map[string]any{
		"brand": s.branding().public(), "currency": b.Currency, "plans": s.publicPlans(),
		"orders": b.Orders, "panel_url": s.panelURL(),
	})
}

func (s *Server) handlePortalOrder(w http.ResponseWriter, r *http.Request) {
	b := s.billing()
	if !s.ordersOpen(b, portalOwner(r)) {
		apiError(w, 404, "billing_off")
		return
	}
	ip := clientIP(r)
	if blocked, _ := orderLimiter().Blocked(ip); blocked {
		apiError(w, 429, "too_many_attempts", "3600")
		return
	}
	var in struct {
		Login, Password, Promo string
		Name                   string `json:"name"`
		Email                  string `json:"email"`
		Phone                  string `json:"phone"`
		PlanID                 int64  `json:"plan_id"`
		Comment                string `json:"comment"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.Name, in.Email, in.Phone, in.Comment = strings.TrimSpace(in.Name), strings.TrimSpace(in.Email), strings.TrimSpace(in.Phone), strings.TrimSpace(in.Comment)
	a, err := mail.ParseAddress(in.Email)
	switch {
	case in.Name == "" || len(in.Name) > 100 || strings.ContainsAny(in.Name, "<>\r\n"):
		apiError(w, 400, "order_invalid", "name")
		return
	case err != nil || a.Address != in.Email || len(in.Email) > 200:
		apiError(w, 400, "order_invalid", "email")
		return
	case len(in.Phone) > 40 || strings.ContainsAny(in.Phone, "<>\r\n"), len(in.Comment) > 2000:
		apiError(w, 400, "order_invalid", "phone")
		return
	}
	p := s.planByID(in.PlanID)
	if p == nil || !p.Public || p.Price <= 0 {
		apiError(w, 400, "order_invalid", "plan")
		return
	}
	owner := portalOwner(r)
	var actual int64
	if s.db.QueryRow("SELECT coalesce(shop,0) FROM hosting_plans WHERE id=?", p.ID).Scan(&actual) != nil || owner != actual {
		apiError(w, 400, "order_invalid", "plan")
		return
	}
	if owner != 0 {
		s.registerShopClient(w, r, owner, p, in.Login, in.Password, in.Promo, BillingOrder{Currency: b.Currency, Name: in.Name, Email: in.Email, Phone: in.Phone, Comment: in.Comment})
		return
	}
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM billing_orders WHERE shop IS NULL AND email = ? AND status = 'new'`, in.Email).Scan(&n)
	if n > 0 {
		apiError(w, 409, "order_exists")
		return
	}
	orderLimiter().Fail(ip)
	if _, err := s.db.Exec(`INSERT INTO billing_orders (name, email, phone, plan_id, plan_name, comment, ip) VALUES (?,?,?,?,?,?,?)`,
		in.Name, in.Email, in.Phone, p.ID, p.Name, in.Comment, ip); err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.notify(notice{Cat: "billing", Admins: true, Text: func(l string) string {
		t := tr(l, "billing.order", esc(in.Name), esc(in.Email), esc(p.Name))
		if in.Phone != "" {
			t += "\n" + esc(in.Phone)
		}
		if in.Comment != "" {
			t += "\n" + esc(in.Comment)
		}
		return t
	}})
	mailed := false
	if s.canMail() {
		name := s.branding().public().Name
		l := letter{Lang: "uk", Subject: "[" + name + "] Ми отримали ваше замовлення", Title: "Замовлення отримано", Hello: greeting("uk", fullName(splitName(in.Name))),
			Body: "Дякуємо! Ми переглянемо замовлення й надішлемо на цю адресу доступ і рахунок за перший місяць.",
			Rows: []letterRow{{Key: "Тариф", Value: p.Name}}, Foot: tr("uk", "mail.footer_billing", name)}
		mailed = s.sendLetter(s.mailFrom(), mailTo(in.Name, in.Email), l) == nil
	}
	writeJSON(w, 200, map[string]any{"ok": true, "mailed": mailed})
}

var loginClean = regexp.MustCompile(`[^a-z0-9_-]+`)

// loginFor makes a free login from an e-mail address.
func (s *Server) loginFor(email string) string {
	local, _, _ := strings.Cut(strings.ToLower(email), "@")
	base := strings.Trim(loginClean.ReplaceAllString(local, ""), "-_")
	if base == "" || base[0] < 'a' || base[0] > 'z' {
		base = "c" + base
	}
	if len(base) > 24 {
		base = base[:24]
	}
	if len(base) < 2 {
		base += "1"
	}
	for i := 0; i < 1000; i++ {
		login := base
		if i > 0 {
			login = base + strconv.Itoa(i+1)
		}
		var n int
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM users WHERE login = ?`, login).Scan(&n)
		if n == 0 && loginRe.MatchString(login) && s.loginFreeForSystem(login) {
			return login
		}
	}
	return ""
}

type acceptedOrder struct {
	Login    string   `json:"login"`
	Password string   `json:"password"`
	Invoice  *Invoice `json:"invoice"`
	Mailed   bool     `json:"mailed"`
}

// handleOrderAccept accepts an order by hand.
func (s *Server) handleOrderAccept(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	owner := s.orderOwner(r)
	list := s.billingOrders(`WHERE id = ? AND status = 'new' AND coalesce(shop,0)=?`, id, owner)
	if len(list) == 0 {
		apiError(w, 404, "not_found")
		return
	}
	done, code := s.acceptOrder(r, list[0], owner, false)
	switch code {
	case "":
		writeJSON(w, 200, done)
	case "order_invalid":
		apiError(w, 409, code, "plan")
	case "login_taken":
		apiError(w, 409, code)
	case "not_found":
		apiError(w, 404, code)
	default:
		apiError(w, 500, "internal")
	}
}

// acceptOrder makes the client's account with the plan and bills the first
// month; the client gets a letter. signup is a registration nobody looked at:
// the account waits for its first payment before hosting opens.
func (s *Server) acceptOrder(r *http.Request, o BillingOrder, owner int64, signup bool) (acceptedOrder, string) {
	var none acceptedOrder
	id := o.ID
	var p *HostingPlan
	if o.PlanID != nil {
		p = s.planByID(*o.PlanID)
	}
	if p == nil {
		return none, "order_invalid"
	}
	login := o.Registration
	if owner == 0 {
		login = s.loginFor(o.Email)
	} else if !s.loginFreeForSystem(login) {
		return none, "login_taken"
	}
	if login == "" {
		return none, "login_taken"
	}
	var password, hash string
	var err error
	amount := p.Price
	if owner == 0 {
		password = auth.RandomPassword(16)
		hash, err = auth.HashPassword(password)
	} else {
		amount = o.Amount
		err = s.db.QueryRow("SELECT pw_hash FROM billing_orders WHERE id=? AND shop=? AND pw_hash!=''", id, owner).Scan(&hash)
	}
	if err != nil {
		return none, "internal"
	}
	// The account, its plan, the order closed and the first invoice: all or
	// nothing, so a failure leaves the order open to accept again.
	now := nowLocal()
	var invID int64
	err = s.inTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE billing_orders SET status = 'done',pw_hash='' WHERE id = ? AND status = 'new' AND coalesce(shop,0)=? AND EXISTS(SELECT 1 FROM hosting_plans p WHERE p.id=billing_orders.plan_id AND p.shop IS billing_orders.shop)`, o.ID, owner)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return errChanged
		}
		if owner != 0 {
			var room bool
			if err := tx.QueryRow("SELECT capacity>("+takenSeats+") FROM billing_shops WHERE id=? AND enabled=1", owner, owner).Scan(&room); err != nil || !room {
				return errChanged
			}
		}
		first, last := splitName(o.Name)
		phone, ok := cleanPhone(o.Phone)
		if !ok {
			phone = "" // it stays in the order
		}
		res, err = tx.Exec(`INSERT INTO users (login, password_hash, role, email, plan_id, first_name, last_name, phone,shop) VALUES (?,?,?,?,?,?,?,?,nullif(?,0))`,
			login, hash, "user", o.Email, p.ID, first, last, phone, owner)
		if err != nil {
			return err
		}
		uid, _ := res.LastInsertId()
		if signup {
			if _, err := tx.Exec(`UPDATE users SET billing_suspended = 1 WHERE id = ?`, uid); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`UPDATE billing_orders SET user_id = ? WHERE id = ?`, uid, o.ID); err != nil {
			return err
		}
		invID, err = s.issueInvoiceTx(tx, invoiceSpec{user: uid, kind: "new", plan: p, months: 1, currency: o.Currency, amount: amount, from: now.Unix(), to: now.AddDate(0, 1, 0).Unix()})
		return err
	})
	if errors.Is(err, errChanged) {
		return none, "not_found"
	}
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return none, "login_taken"
		}
		return none, "internal"
	}
	inv, err := s.invoice(invID)
	if err != nil {
		return none, "internal"
	}
	b := s.billing()
	mailed := false
	if s.canMail() {
		name, site := s.branding().public().Name, ""
		if owner != 0 {
			var domain string
			_ = s.db.QueryRow(`SELECT b.title, coalesce(x.domain,'') FROM billing_shops b LEFT JOIN sites x ON x.id = b.site WHERE b.id = ?`, owner).Scan(&name, &domain)
			if domain != "" {
				site = "https://" + domain + "/#account"
			}
		}
		who := fullName(splitName(o.Name))
		l := letter{Lang: "uk", Subject: "[" + name + "] Ваш хостинг: логін і рахунок " + inv.Number, Title: "Ваш хостинг готовий до оплати", Hello: greeting("uk", who),
			Body: "Дякуємо за замовлення! Ось ваш доступ до панелі й рахунок за перший місяць.",
			Rows: []letterRow{{Key: "Тариф", Value: p.Name}, {Key: "Логін", Value: login, Code: true}, {Key: "Пароль", Value: password, Code: true},
				{Key: "Рахунок", Value: inv.Number}, {Key: "До сплати", Value: money(inv.Amount, inv.Currency)}},
			Foot: tr("uk", "mail.footer_billing", name)}
		if owner != 0 {
			l.Rows = append(l.Rows[:2], l.Rows[3:]...)
		}
		if c := s.billingClients("AND u.id = ?", inv.UserID); len(c) == 1 {
			l.Note = howToPay(s.shopBilling(b, owner), c[0]) + "\n\n"
		}
		if signup {
			l.Title, l.Subject = "Ви зареєстровані", "["+name+"] Реєстрація і рахунок "+inv.Number
			l.Body = "Дякуємо за реєстрацію! Обліковий запис уже створено: увійдіть із паролем, який ви задали. Хостинг увімкнеться після оплати першого рахунку."
			l.Note += "Після оплати натисніть «Я оплатив» біля рахунку — ми ввімкнемо все, щойно побачимо платіж."
		} else {
			l.Note += "Після оплати натисніть «Я оплатив» біля рахунку, і ми ввімкнемо все одразу після підтвердження. Пароль радимо змінити після першого входу."
		}
		l.Button, l.URL = s.openPanel("uk", "/payment")
		if site != "" {
			l.Button, l.URL = "Відкрити кабінет", site
		}
		if err := s.sendLetter(s.mailFrom(), mailTo(who, o.Email), l); err == nil {
			mailed = true
		} else {
			s.log.Warn("order mail", "order", o.ID, "err", err)
		}
	}
	if signup {
		// Nobody is signed in: the journal names the new client.
		s.audit(r, &User{ID: inv.UserID, Login: login}, "billing.order_accept", login, true, o.Email+" "+p.Name)
	} else {
		s.audit(r, userFrom(r), "billing.order_accept", login, true, o.Email+" "+p.Name)
	}
	return acceptedOrder{login, password, inv, mailed}, ""
}

// howToPay is the payment message for someone who has not paid yet: without
// its greeting, and without what speaks of the date paid until.
func howToPay(b BillingSettings, c billingClient) string {
	var keep []string
	for i, p := range strings.Split(b.Message, "\n\n") {
		if strings.Contains(p, "{date}") || (i == 0 && strings.HasSuffix(strings.TrimSpace(p), "!")) {
			continue
		}
		keep = append(keep, p)
	}
	b.Message = strings.Join(keep, "\n\n")
	return billingText(b, c)
}

func (s *Server) handleOrderReject(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	res, err := s.db.Exec(`UPDATE billing_orders SET status = 'rejected',pw_hash='' WHERE id = ? AND status = 'new' AND coalesce(shop,0)=?`, id, s.orderOwner(r))
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		apiError(w, 404, "not_found")
		return
	}
	s.audit(r, userFrom(r), "billing.order_reject", strconv.FormatInt(id, 10), true, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// portalAPI is what answers on the billing site's address.
func portalAPI(path, method string) bool {
	switch {
	case path == "/api/auth/login", path == "/api/auth/totp", path == "/api/auth/logout", path == "/api/session",
		path == "/api/brand/logo", path == "/api/health", path == "/api/billing/portal", path == "/api/billing/portal/order",
		path == "/api/billing/me", path == "/api/billing/me/plan", path == "/api/profile/password", path == "/api/billing/portal/confirm":
		return true
	case path == "/api/profile":
		return method == http.MethodPatch
	case strings.HasPrefix(path, "/api/billing/invoices/") && (strings.HasSuffix(path, "/claim") || strings.HasSuffix(path, "/pay")) && method == http.MethodPost,
		strings.HasPrefix(path, "/api/billing/attempts/") && strings.HasSuffix(path, "/check") && method == http.MethodPost:
		return true
	}
	return false
}

// panelURL is where clients manage their hosting: the address set in the
// billing settings, else the site in "Panel address" mode.
func (s *Server) panelURL() string {
	if u := s.billing().PanelURL; u != "" {
		return u
	}
	// After a move to a new domain the old panel site often stays: the one
	// with a working certificate and made last is the current one.
	var d string
	if s.db.QueryRow(`SELECT s.domain FROM sites s LEFT JOIN certificates c ON c.site_id = s.id
		WHERE s.mode = 'panel' AND s.trashed = 0 AND s.enabled = 1
		ORDER BY coalesce(c.not_after, 0) > unixepoch() DESC, s.id DESC LIMIT 1`).Scan(&d) == nil && d != "" {
		return "https://" + d
	}
	return ""
}

// handlePortalCSS serves the administrator's own styles for the billing site.
func (s *Server) handlePortalCSS(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write([]byte(s.billing().CSS))
}
