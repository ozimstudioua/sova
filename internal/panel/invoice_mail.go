package panel

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type billingContact struct {
	settings          BillingSettings
	methods           PayOnline
	brand             Branding
	name, button, url string
}

// The owner of the client determines the merchant. The operator who clicks
// Send and the panel that relays the request have no say in this choice.
func (s *Server) billingContact(c billingClient, b BillingSettings) (billingContact, bool) {
	var out billingContact
	if !b.Enabled || s.clientMerchant(c.ID) != c.Shop {
		return out, false
	}
	out.button, out.url = s.openPanel(c.Lang, "/payment")
	out.brand = s.branding()
	if c.Shop == 0 && out.url == "" && !s.resellersOnly(b) {
		var domain string
		if s.db.QueryRow(`SELECT domain FROM sites WHERE mode='billing' AND enabled=1 AND trashed=0
			AND id NOT IN (SELECT site FROM billing_shops WHERE site IS NOT NULL) ORDER BY id DESC LIMIT 1`).Scan(&domain) == nil {
			out.button, out.url = tr(c.Lang, "mail.invoice_account"), "https://"+domain+"/#account"
		}
	}
	if c.Shop != 0 {
		if !s.proEnabled() || !s.shopActive(c.Shop) {
			return out, false
		}
		var domain string
		err := s.db.QueryRow(`SELECT b.title,b.color,b.logo,coalesce(x.domain,'') FROM billing_shops b
			LEFT JOIN sites x ON x.id=b.site AND x.enabled=1 AND x.trashed=0 AND x.mode='billing'
			WHERE b.id=? AND b.removed=0`, c.Shop).Scan(&out.brand.Name, &out.brand.Color, &out.brand.Logo, &domain)
		if err != nil {
			return out, false
		}
		if domain != "" {
			out.button, out.url = tr(c.Lang, "mail.invoice_account"), "https://"+domain+"/#account"
		}
	}
	out.name = out.brand.public().Name
	methods := s.merchant(c.Shop)
	out.methods = methods
	out.settings = merchantBilling(b, c.Shop, methods)
	// Never include disabled manual details, including the example card
	// in the panel's initial settings.
	if !methods.Manual || (c.Shop != 0 && strings.TrimSpace(methods.Message) == "") ||
		!paymentInstructions(out.settings.Message) {
		out.settings.Message = tr(c.Lang, "mail.invoice_support")
		if methods.anyOnline() {
			out.settings.Message = tr(c.Lang, "mail.invoice_online")
		}
	}
	return out, true
}

// Ask the same currency-aware selector as the authenticated checkout.
// The link only selects an invoice. Opening an email never starts a charge.
func (bc billingContact) online(ctx context.Context, lang, currency string) string {
	var labels []string
	for _, o := range bc.methods.payOptions(ctx, currency) {
		label := o.Label
		if o.Test {
			label += " (" + tr(lang, "mail.invoice_test") + ")"
		}
		labels = append(labels, label)
	}
	return strings.Join(labels, ", ")
}

func (bc billingContact) invoiceLink(l *letter, number string) {
	l.Button, l.URL = bc.button, bc.url
	if bc.url == "" {
		return
	}
	u, err := url.Parse(bc.url)
	if err != nil {
		return
	}
	q := u.Query()
	q.Set("invoice", number)
	u.RawQuery = q.Encode()
	l.URL = u.String()
	l.Button = tr(l.Lang, "mail.open_invoice")
}

func (bc billingContact) invoiceOptions(ctx context.Context, l *letter, x *Invoice) {
	bc.invoiceLink(l, x.Number)
	if online := bc.online(ctx, l.Lang, x.Currency); online != "" {
		l.Rows = append(l.Rows, letterRow{Key: tr(l.Lang, "mail.invoice_methods"), Value: online})
	}
}

// The amount, currency and dates belong to the invoice, including on a
// resend after plan prices or billing settings change.
func (s *Server) sendInvoiceLetter(ctx context.Context, c billingClient, x *Invoice) string {
	if c.Email == "" {
		return "no_email"
	}
	if !s.canMail() {
		return "no_mail"
	}
	contact, ok := s.billingContact(c, s.billing())
	if !ok {
		return "unavailable"
	}
	var current bool
	if s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM invoices i JOIN users u ON u.id=i.user_id
		LEFT JOIN hosting_plans p ON p.id=i.plan_id
		WHERE i.id=? AND i.number=? AND i.status='unpaid' AND u.id=? AND u.login=? AND u.email=?
		AND coalesce(u.shop,0)=? AND u.trashed=0 AND u.guest=0 AND u.role='user'
		AND (i.plan_id IS NULL OR p.shop IS u.shop))`, x.ID, x.Number, c.ID, c.Login, c.Email, c.Shop).Scan(&current) != nil || !current {
		return "changed"
	}
	c.Plan = x.PlanName
	c.PaidUntil = max(x.PeriodFrom, x.CreatedAt)
	contact.settings.Currency = x.Currency
	if x.Kind == "renew" && x.Months > 0 {
		c.Price = x.Amount / x.Months
	}
	title := tr(c.Lang, "mail.invoice_title", x.Number)
	l := letter{Lang: c.Lang, Subject: "[" + contact.name + "] " + title, Title: title,
		Rows: []letterRow{
			{Key: tr(c.Lang, "mail.login"), Value: c.Login, Code: true},
			{Key: tr(c.Lang, "mail.plan"), Value: x.PlanName},
			{Key: tr(c.Lang, "mail.invoice_due"), Value: money(x.Amount, x.Currency)},
		},
		Foot: tr(c.Lang, "mail.footer_billing", contact.name),
		Note: billingText(contact.settings, c)}
	if x.Kind == "renew" && x.PeriodTo > c.PaidUntil {
		l.Rows = append(l.Rows, letterRow{Key: tr(c.Lang, "mail.invoice_period"), Value: billingDate(c.PaidUntil) + " – " + billingDate(x.PeriodTo)})
	}
	contact.invoiceOptions(ctx, &l, x)
	if err := s.sendBrandedLetter(s.mailFrom(), mailTo(c.Name, c.Email), l, contact.brand); err != nil {
		s.log.Warn("invoice mail", "number", x.Number, "err", err)
		return "failed"
	}
	return "queued"
}

// SMTP cannot be part of the database transaction. Once an invoice exists,
// report mail failure separately so the operator can retry the same number.
func (s *Server) mailInvoice(r *http.Request, c billingClient, x *Invoice) {
	x.MailStatus = s.sendInvoiceLetter(r.Context(), c, x)
	x.MailAt = time.Now().Unix()
	if _, err := s.db.Exec("UPDATE invoices SET mail_status=?,mail_at=? WHERE id=? AND number=?", x.MailStatus, x.MailAt, x.ID, x.Number); err != nil {
		s.log.Warn("invoice mail status", "number", x.Number, "err", err)
	}
	s.audit(r, userFrom(r), "billing.invoice_mail", x.Number, x.MailStatus == "queued", x.MailStatus)
}

func (s *Server) handleInvoiceSend(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	if u.IsAdmin() {
		shopAccess.RLock()
		defer shopAccess.RUnlock()
	}
	var in struct {
		Number string `json:"number"`
		Shop   int64  `json:"shop"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	x, ok := s.adminInvoice(w, r)
	if !ok {
		return
	}
	list := s.billingClients("AND u.id=?", x.UserID)
	if len(list) != 1 || (!u.IsAdmin() && (list[0].Shop == 0 || list[0].Shop != s.shopID(u.ID))) {
		apiError(w, 404, "not_found")
		return
	}
	c := list[0]
	if x.Number != in.Number || c.Shop != in.Shop {
		apiError(w, 409, "changed")
		return
	}
	if x.Status != "unpaid" {
		apiError(w, 409, "invoice_not_unpaid")
		return
	}
	s.mailInvoice(r, c, x)
	writeJSON(w, 200, x)
}
