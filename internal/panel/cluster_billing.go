package panel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// Only switches travel between panels. In particular, neither a merchant's
// payment instructions nor their public or private keys are part of a profile.
type billingRules struct {
	Enabled       bool `json:"enabled"`
	Orders        bool `json:"orders"`
	ResellersOnly bool `json:"resellers_only"`
	RemindDays    int  `json:"remind_days"`
	SuspendAfter  int  `json:"suspend_after"`
}

type paymentSwitches struct {
	Manual bool `json:"manual"`
	LiqPay bool `json:"liqpay"`
	Mono   bool `json:"mono"`
	PayPal bool `json:"paypal"`
}

type billingProfile struct {
	Currency string          `json:"currency"`
	Pro      bool            `json:"pro"`
	Rules    billingRules    `json:"rules"`
	Methods  paymentSwitches `json:"methods"`
	Ready    paymentSwitches `json:"ready"`
	Test     paymentSwitches `json:"test"`
}

func paymentInstructions(message string) bool {
	return strings.TrimSpace(message) != "" && !strings.Contains(message, "0000 0000 0000 0000")
}

func profileFor(b BillingSettings, pro bool, shop int64, p PayOnline) billingProfile {
	message := b.Message
	if shop != 0 {
		message = p.Message
	}
	return billingProfile{
		Currency: b.Currency, Pro: pro,
		Rules:   billingRules{b.Enabled, b.Orders, b.ResellersOnly, b.RemindDays, b.SuspendAfter},
		Methods: paymentSwitches{p.Manual, p.LiqPay.On, p.Mono.On, p.PayPal.On},
		Ready:   paymentSwitches{paymentInstructions(message), p.LiqPay.complete("liqpay"), p.Mono.complete("mono"), p.PayPal.complete("paypal")},
		Test:    paymentSwitches{LiqPay: p.LiqPay.test("liqpay"), PayPal: p.PayPal.test("paypal")},
	}
}

func (s *Server) clusterBilling(w http.ResponseWriter, r *http.Request) {
	shopAccess.RLock()
	defer shopAccess.RUnlock()
	b, pro := s.billing(), s.proEnabled()
	out := map[string]any{"enabled": b.Enabled, "currency": b.Currency, "invoice_email": true,
		"profile": profileFor(b, pro, 0, s.payOnline()), "clients": s.billingClients(""),
		"invoices": s.invoices("WHERE i.status IN ('unpaid','claimed') ORDER BY i.id DESC"),
		"payments": s.clusterPayments()}
	if pro {
		shops := s.shopRows(`SELECT b.id,b.reseller AS owner,u.login,b.title,b.enabled,b.capacity,coalesce(b.template,0) AS template,
  b.cluster_plans,b.cluster_payments, u.status='active' AS active, s.domain,
  (SELECT count(*) FROM users WHERE shop=b.id AND NOT (billing_suspended=1 AND paid_until=0)) AS used
  FROM billing_shops b JOIN users u ON u.id=b.reseller LEFT JOIN sites s ON s.id=b.site
  WHERE b.removed=0 AND u.trashed=0 AND u.role='user' AND u.guest=0 AND u.shop IS NULL ORDER BY b.id`)
		for _, row := range shops {
			id := row["id"].(int64)
			if row["cluster_payments"] == int64(1) && s.shopActive(id) {
				row["profile"] = profileFor(b, true, id, s.merchant(id))
			}
		}
		out["shops"] = shops
		out["shop_plans"] = s.shopRows(`SELECT id,shop,substr(name,instr(name,':')+1) AS name,price,sites,databases,ftp,mail_domains,mailboxes,dns_zones,cron,disk_mb,public,description
  FROM hosting_plans WHERE shop IS NOT NULL AND reseller=0 ORDER BY shop,price,name`)
	}
	writeJSON(w, 200, out)
}

func (s *Server) clusterShop(w http.ResponseWriter, r *http.Request) {
	// handlePro checks the existing (owner, shop) pair, license, template,
	// capacity and resynchronizes the reseller's bill after changing terms.
	r.SetPathValue("action", "grant")
	s.handlePro(w, r)
}

func (s *Server) delegated(shop, owner int64, payments bool) bool {
	var plans, pay bool
	if !s.proEnabled() || shop <= 0 || owner <= 0 || s.db.QueryRow("SELECT b.cluster_plans,b.cluster_payments"+activeShop+"AND b.id=? AND b.reseller=? AND b.removed=0", shop, owner).Scan(&plans, &pay) != nil {
		return false
	}
	if payments {
		return pay
	}
	return plans
}

func (s *Server) clusterShopPlan(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Shop, Owner int64
		Plan        HostingPlan
	}
	if !readJSON(w, r, &in) {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 0 || in.Plan.Reseller {
		apiError(w, 400, "invalid_plan")
		return
	}
	shopAccess.RLock()
	defer shopAccess.RUnlock()
	if !s.delegated(in.Shop, in.Owner, false) {
		apiError(w, 403, "forbidden")
		return
	}
	res, err := s.saveShopPlan(in.Shop, id, in.Plan)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			apiError(w, 409, "plan_name_taken")
			return
		}
		apiError(w, 400, "invalid_plan")
		return
	}
	if n, _ := res.RowsAffected(); n != 1 {
		apiError(w, 409, "changed")
		return
	}
	if id != 0 {
		go s.planChanged(context.WithoutCancel(r.Context()))
	}
	s.audit(r, userFrom(r), "billingpro.plan", strconv.FormatInt(in.Shop, 10), true, in.Plan.Name)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) clusterBillingProfile(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Shop, Owner int64
		Before      billingProfile   `json:"before"`
		Rules       *billingRules    `json:"rules"`
		Methods     *paymentSwitches `json:"methods"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Rules == nil && in.Methods == nil || in.Shop == 0 && in.Owner != 0 {
		apiError(w, 400, "bad_request")
		return
	}
	shopAccess.RLock()
	defer shopAccess.RUnlock()
	if in.Shop != 0 && (in.Rules != nil || !s.delegated(in.Shop, in.Owner, true)) {
		apiError(w, 403, "forbidden")
		return
	}
	payOnlineMu.Lock()
	defer payOnlineMu.Unlock()
	b, p := s.billing(), s.merchant(in.Shop)
	current := profileFor(b, s.proEnabled(), in.Shop, p)
	if current != in.Before {
		apiError(w, 409, "cluster_billing_changed")
		return
	}
	if x := in.Rules; x != nil {
		if x.RemindDays < 0 || x.RemindDays > 60 || x.SuspendAfter < 0 || x.SuspendAfter > 365 || (!current.Pro && x.ResellersOnly != b.ResellersOnly) {
			apiError(w, 400, "billing_invalid")
			return
		}
		b.Enabled, b.Orders, b.ResellersOnly, b.RemindDays, b.SuspendAfter = x.Enabled, x.Orders, x.ResellersOnly, x.RemindDays, x.SuspendAfter
	}
	if x := in.Methods; x != nil {
		if x.Manual && !current.Ready.Manual {
			apiError(w, 409, "cluster_instructions")
			return
		}
		was := p
		p.Manual, p.LiqPay.On, p.Mono.On, p.PayPal.On = x.Manual, x.LiqPay, x.Mono, x.PayPal
		if !p.Manual && !p.anyOnline() {
			apiError(w, 400, "cluster_no_payment")
			return
		}
		for _, name := range payProviders {
			k := p.keys(name)
			if !k.On {
				continue
			}
			if !k.complete(name) || isoCurrency(b.Currency) == "" {
				apiError(w, 409, "cluster_payment_incomplete")
				return
			}
			if !was.keys(name).On {
				if err := checkPayKeys(r.Context(), name, *k); err != nil {
					code := "cluster_payment_unreachable"
					if errors.Is(err, errPayKeys) {
						code = "cluster_payment_keys"
					}
					apiError(w, 409, code)
					return
				}
			}
		}
	}
	// Validate the whole selection before committing either half.
	err := s.inTx(func(tx *sql.Tx) error {
		save := func(key string, v any) error {
			raw, err := json.Marshal(v)
			if err != nil {
				return err
			}
			_, err = tx.Exec("INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", key, string(raw))
			return err
		}
		if in.Rules != nil {
			if err := save(billingKey, b); err != nil {
				return err
			}
		}
		if in.Methods != nil {
			return save(merchantKey(in.Shop), p)
		}
		return nil
	})
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	changes, _ := json.Marshal(map[string]any{"rules": in.Rules, "methods": in.Methods})
	s.audit(r, userFrom(r), "billing.cluster", strconv.FormatInt(in.Shop, 10), true, string(changes))
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// clusterPayMethods sets how clients of this server pay, from the cluster:
// the bank details and the providers named; the rest stays as it is. The
// controller passes the keys through and never keeps or reads them back.
func (s *Server) clusterPayMethods(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Methods map[string]payKeys `json:"methods"`
		Manual  *bool              `json:"manual"`
		Message *string            `json:"message"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if len(in.Methods) == 0 && in.Manual == nil && in.Message == nil {
		apiError(w, 400, "bad_request")
		return
	}
	for name := range in.Methods {
		if !slices.Contains(payProviders, name) {
			apiError(w, 400, "bad_request")
			return
		}
	}
	payOnlineMu.Lock()
	defer payOnlineMu.Unlock()
	b, p := s.billing(), s.payOnline()
	if in.Message != nil {
		msg := strings.TrimSpace(strings.ReplaceAll(*in.Message, "\r\n", "\n"))
		if len(msg) > 4000 {
			apiError(w, 400, "billing_invalid", "message")
			return
		}
		b.Message = msg
	}
	if in.Manual != nil {
		p.Manual = *in.Manual
	}
	if p.Manual && !paymentInstructions(b.Message) {
		apiError(w, 409, "cluster_instructions")
		return
	}
	names := []string{}
	for _, name := range payProviders {
		k, ok := in.Methods[name]
		if !ok {
			continue
		}
		if !k.On {
			p.keys(name).On = false // the keys stay for turning it on again here
		} else if what := s.setPayKeys(r.Context(), &p, name, k); what != "" {
			apiError(w, 409, "cluster_pay_"+what, name)
			return
		}
		names = append(names, name)
	}
	if !p.Manual && !p.anyOnline() {
		apiError(w, 400, "cluster_no_payment")
		return
	}
	err := s.inTx(func(tx *sql.Tx) error {
		for key, v := range map[string]any{billingKey: b, merchantKey(0): p} {
			raw, err := json.Marshal(v)
			if err != nil {
				return err
			}
			if _, err := tx.Exec("INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", key, string(raw)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, userFrom(r), "billing.cluster_pay", strings.Join(names, ","), true, map[bool]string{true: "message", false: ""}[in.Message != nil])
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// clusterPayments: what clients of this server paid in the last 13 months.
func (s *Server) clusterPayments() []map[string]any {
	rows, err := s.db.Query(`SELECT p.id,u.login,p.months,p.amount,p.currency,p.note,p.created_by,p.created_at
		FROM payments p JOIN users u ON u.id=p.user_id WHERE u.shop IS NULL AND p.created_at > unixepoch()-400*86400 ORDER BY p.id DESC LIMIT 2000`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, at int64
		var months, amount int
		var login, currency, note, by string
		if rows.Scan(&id, &login, &months, &amount, &currency, &note, &by, &at) == nil {
			out = append(out, map[string]any{"id": id, "login": login, "months": months, "amount": amount, "currency": currency, "note": note, "by": by, "at": at})
		}
	}
	return out
}
