package panel

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"sova/internal/auth"
)

type shopContext struct{}

func portalOwner(r *http.Request) int64 { id, _ := r.Context().Value(shopContext{}).(int64); return id }

func (s *Server) proEnabled() bool { return s.moduleAllowed(&User{Role: "admin"}, "billingpro") }

// The underlying user keeps normal hosting permissions. Only API responses
// expose the additional role. Removing the license preserves the shop.
func (s *Server) publicUser(u *User) *User {
	if u == nil || u.Role != "user" || u.Guest || s.shopID(u.ID) == 0 || !s.proEnabled() {
		return u
	}
	view := *u
	view.Role = "reseller"
	return &view
}

type resellerSettings struct {
	Template int64 `json:"template"`
	Capacity int   `json:"capacity"`
}

// noCapacity stands for "no client limit".
const noCapacity = 100000

// A template of 0 is a reseller without a plan: no limits.
const grantResellerSQL = `INSERT INTO billing_shops(reseller,title,template,capacity,enabled)
 SELECT id,login,nullif(?,0),?,? FROM users WHERE id=? AND role='user' AND guest=0 AND trashed=0 AND shop IS NULL AND (?=0 OR EXISTS(SELECT 1 FROM hosting_plans WHERE id=? AND shop IS NULL))
 ON CONFLICT(reseller) DO UPDATE SET template=excluded.template,capacity=excluded.capacity,enabled=excluded.enabled,removed=0`

func (s *Server) validateReseller(w http.ResponseWriter, r *http.Request, settings *resellerSettings) bool {
	admin := userFrom(r)
	if !admin.IsAdmin() || admin.ViaToken || !s.proEnabled() {
		apiError(w, 403, "forbidden")
		return false
	}
	if settings == nil || settings.Template < 0 || settings.Capacity < 0 || settings.Capacity > noCapacity {
		apiError(w, 400, "invalid_plan")
		return false
	}
	if settings.Capacity == 0 {
		settings.Capacity = noCapacity
	}
	return true
}

func grantReseller(tx *sql.Tx, id int64, settings *resellerSettings) error {
	result, err := tx.Exec(grantResellerSQL, settings.Template, settings.Capacity, true, id, settings.Template, settings.Template)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return errPlan
	}
	return nil
}

const activeShop = ` FROM billing_shops b JOIN users u ON u.id=b.reseller
 WHERE b.enabled=1 AND u.status='active' AND u.trashed=0 AND u.guest=0 AND u.role='user' `

func (s *Server) shopID(userID int64) int64 {
	var id int64
	_ = s.db.QueryRow("SELECT b.id"+activeShop+"AND b.reseller=?", userID).Scan(&id)
	return id
}

func (s *Server) shopActive(shop int64) bool {
	var id int64
	return s.db.QueryRow("SELECT b.id"+activeShop+"AND b.id=?", shop).Scan(&id) == nil
}

// Only the nginx billing listener sets shopContext. Unknown hosts never
// fall back to another shop or to the main portal.
func (s *Server) portalShop(host string) (int64, error) {
	name, _, _ := strings.Cut(strings.ToLower(host), ":")
	var id int64
	err := s.db.QueryRow(`SELECT coalesce(b.id,0) FROM sites s LEFT JOIN billing_shops b ON b.site=s.id
 WHERE s.mode='billing' AND s.trashed=0 AND s.enabled=1 AND (s.domain=?1 OR (s.www!='none' AND 'www.'||s.domain=?1) OR EXISTS(SELECT 1 FROM site_aliases a WHERE a.site_id=s.id AND a.name=?1))`, strings.TrimSuffix(name, ".")).Scan(&id)
	if err != nil {
		return 0, err
	}
	if id != 0 && (!s.shopActive(id) || !s.proEnabled() || !s.billing().Enabled) {
		return 0, errChanged
	}
	return id, nil
}

func (s *Server) portalMember(r *http.Request, id int64) bool {
	owner, portal := r.Context().Value(shopContext{}).(int64)
	if !portal {
		return true
	}
	var member bool
	return s.db.QueryRow(`SELECT coalesce(shop,0)=? FROM users WHERE id=?`, owner, id).Scan(&member) == nil && member
}

func (s *Server) shopPlans(owner int64) []*HostingPlan {
	return s.hostingPlanList("WHERE coalesce(shop,0)=? AND reseller=0", owner)
}

func (s *Server) resellerPlans() []*HostingPlan { return s.hostingPlanList("WHERE reseller=1") }

func (s *Server) hostingPlanList(where string, args ...any) []*HostingPlan {
	rows, err := s.db.Query("SELECT "+planLimitCols+where+" ORDER BY name", args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	list := []*HostingPlan{}
	for rows.Next() {
		if p, e := scanHostingPlan(rows); e == nil {
			list = append(list, p)
		}
	}
	return list
}

func (s *Server) offers(owner int64) []*HostingPlan {
	out := []*HostingPlan{}
	for _, p := range s.shopPlans(owner) {
		if p.Public && p.Price > 0 {
			p.Users = 0
			out = append(out, p)
		}
	}
	return out
}

func (s *Server) clientPlans(id int64) []*HostingPlan {
	if s.resellerBill(id) != nil {
		return []*HostingPlan{} // their plan is changed by the server's owner
	}
	var owner int64
	if s.db.QueryRow("SELECT coalesce(shop,0) FROM users WHERE id=?", id).Scan(&owner) != nil || owner != 0 && (!s.shopActive(owner) || !s.proEnabled()) {
		return []*HostingPlan{}
	}
	return s.offers(owner)
}

func (s *Server) clientPlanAllowed(id, plan int64) bool {
	var owner int64
	if s.resellerBill(id) != nil {
		return false
	}
	return s.db.QueryRow("SELECT coalesce(u.shop,0) FROM users u JOIN hosting_plans p ON p.shop IS u.shop WHERE u.id=? AND p.id=?", id, plan).Scan(&owner) == nil && (owner == 0 || s.shopActive(owner) && s.proEnabled())
}

// Explicit projections only. Password hashes and internal order details
// are never part of a module response.
func (s *Server) shopRows(query string, args ...any) []map[string]any {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	names, err := rows.Columns()
	if err != nil {
		return nil
	}
	values := make([]any, len(names))
	dest := make([]any, len(names))
	for i := range values {
		dest[i] = &values[i]
	}
	out := []map[string]any{}
	for rows.Next() {
		if rows.Scan(dest...) != nil {
			return nil
		}
		item := map[string]any{}
		for i, k := range names {
			item[k] = values[i]
		}
		out = append(out, item)
	}
	if rows.Err() != nil {
		return nil
	}
	return out
}

const shopInfo = `SELECT b.id AS shop_id,b.reseller AS owner,b.cluster_plans,b.cluster_payments,b.title,b.intro,b.color,b.capacity,b.enabled,b.template,s.domain,s.status,s.id AS site,s.enabled AS live,s.trashed,c.status AS ssl,c.error AS ssl_error,b.logo,b.headline,b.contacts,
 (SELECT count(*) FROM billing_orders WHERE shop=b.id AND status='new') AS pending,(SELECT paid_until FROM users WHERE id=b.reseller) AS paid_until,(SELECT billing_suspended FROM users WHERE id=b.reseller) AS suspended,(SELECT count(*) FROM users WHERE shop=b.id AND NOT (billing_suspended=1 AND paid_until=0)) AS used FROM billing_shops b LEFT JOIN sites s ON s.id=b.site LEFT JOIN certificates c ON c.site_id=s.id `
const shopPosts = `SELECT id,kind,title,body,rich,created,published FROM billing_posts WHERE shop=? `

// A transfer waits for requests authorized by the previous owner.
var shopAccess sync.RWMutex

func (s *Server) handlePro(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("action") == "transfer" || r.PathValue("action") == "revoke" || r.PathValue("action") == "move" || r.PathValue("action") == "delegation" {
		shopAccess.Lock()
		defer shopAccess.Unlock()
	} else {
		shopAccess.RLock()
		defer shopAccess.RUnlock()
	}
	u := userFrom(r)
	if u.Guest || !s.moduleAllowed(u, "billingpro") {
		apiError(w, 403, "forbidden")
		return
	}

	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	owner := s.shopID(u.ID)
	if !u.IsAdmin() && owner == 0 {
		apiError(w, 403, "forbidden")
		return
	}
	b := s.billing()
	if r.Method == "GET" {
		out := map[string]any{"admin": u.IsAdmin(), "currency": b.Currency, "enabled": b.Enabled, "orders_enabled": s.ordersOpen(b, 1), "resellers_only": s.resellersOnly(b)}
		if u.IsAdmin() {
			out["domains"] = s.shopRows("SELECT id,name,shop FROM billing_domains ORDER BY name")
			// A former reseller can be appointed again and gets the old shop back,
			// but cannot take over another one: that shop still belongs to them.
			out["users"] = s.shopRows("SELECT id,login,status,NOT EXISTS(SELECT 1 FROM billing_shops WHERE reseller=users.id AND removed=0) AS available,NOT EXISTS(SELECT 1 FROM billing_shops WHERE reseller=users.id) AS successor FROM users WHERE role='user' AND guest=0 AND trashed=0 AND shop IS NULL ORDER BY login")
			out["shops"] = s.shopRows(shopInfo + "JOIN users r ON r.id=b.reseller WHERE b.removed=0 AND r.trashed=0 AND r.role='user' AND r.guest=0 AND r.shop IS NULL ORDER BY b.id")
			// Shops made before reseller plans are limited by a client plan.
			out["limits"] = s.hostingPlanList("WHERE shop IS NULL AND (reseller=1 OR id IN (SELECT template FROM billing_shops WHERE removed=0))")
			// For moving a client of the server under a reseller.
			out["clients"] = s.shopRows("SELECT id,login,coalesce(shop,0) AS shop FROM users WHERE role='user' AND guest=0 AND trashed=0 AND NOT EXISTS(SELECT 1 FROM billing_shops WHERE reseller=users.id AND removed=0) ORDER BY login")
			out["shop_plans"] = s.shopRows("SELECT id,shop,substr(name,instr(name,':')+1) AS name,price FROM hosting_plans WHERE shop IS NOT NULL AND reseller=0 ORDER BY shop,price,name")
		} else {
			shops := s.shopRows(shopInfo+"WHERE b.id=?", owner)
			if len(shops) != 1 {
				apiError(w, 403, "forbidden")
				return
			}
			out["domains"] = s.shopRows("SELECT id,name,shop FROM billing_domains WHERE shop IS NULL OR shop=? ORDER BY name", owner)
			out["shop"] = shops[0]
			if shops[0]["template"] == nil {
				out["limits"] = map[string]int{"sites": 0, "databases": 0, "ftp": 0, "mail_domains": 0, "mailboxes": 0, "dns_zones": 0, "cron": 0, "disk_mb": 0, "ai": 0, "wordpress": 0, "analytics": 0, "speed": 0, "diskanalyzer": 0, "cloudflare": 0, "replay": 0, "dbdoctor": 0, "siteaudit": 0, "antispam": 0}
			} else if tid, ok := shops[0]["template"].(int64); ok {
				limits := s.shopRows("SELECT sites,databases,ftp,mail_domains,mailboxes,dns_zones,cron,disk_mb,ai,wordpress,analytics,speed,diskanalyzer,cloudflare,replay,dbdoctor,siteaudit,antispam FROM hosting_plans WHERE id=? AND shop IS NULL", tid)
				if len(limits) == 1 {
					out["limits"] = limits[0]
				}
			}
			out["posts"] = s.shopRows(shopPosts+"ORDER BY id DESC", owner)
			out["plans"] = s.shopPlans(owner)
			out["promos"] = s.shopRows("SELECT code,discount,remaining FROM billing_promos WHERE shop=? ORDER BY code", owner)
			out["clients"] = s.billingClients("AND u.shop=?", owner)
			out["invoice_email"] = true
			out["orders"] = s.billingOrders("WHERE shop=? AND status='new' ORDER BY id DESC", owner)
			out["invoices"] = s.invoices("WHERE i.user_id IN (SELECT id FROM users WHERE shop=? AND role='user' AND guest=0 AND trashed=0) ORDER BY i.id DESC LIMIT 200", owner)
		}
		writeJSON(w, 200, out)
		return
	}
	if err != nil || id < 0 {
		apiError(w, 400, "bad_request")
		return
	}
	action := r.PathValue("action")
	if u.IsAdmin() && action == "domain" {
		s.shopDomain(w, r, id)
		return
	}
	if u.IsAdmin() && action == "move" {
		s.moveShopClient(w, r, id)
		return
	}
	if u.IsAdmin() && (action == "transfer" || action == "revoke") {
		s.changeReseller(w, r, id, action)
		return
	}
	if !u.IsAdmin() {
		switch action {
		case "delegation":
			var input struct {
				Shop     int64 `json:"shop"`
				Plans    bool  `json:"plans"`
				Payments bool  `json:"payments"`
			}
			if !readJSON(w, r, &input) {
				return
			}
			if input.Shop != owner {
				apiError(w, 409, "changed")
				return
			}
			res, err := s.db.Exec("UPDATE billing_shops SET cluster_plans=?,cluster_payments=? WHERE id=? AND reseller=? AND removed=0", input.Plans, input.Payments, owner, u.ID)
			if err != nil {
				apiError(w, 500, "internal")
				return
			}
			if n, _ := res.RowsAffected(); n != 1 {
				apiError(w, 409, "changed")
				return
			}
			s.audit(r, u, "billingpro.delegation", strconv.FormatInt(owner, 10), true, fmt.Sprintf("plans=%t payments=%t", input.Plans, input.Payments))
			writeJSON(w, 200, map[string]bool{"ok": true})
			return
		case "accept", "reject":
			if action == "accept" {
				s.handleOrderAccept(w, r)
			} else {
				s.handleOrderReject(w, r)
			}
			return
		case "change-plan":
			if _, ok := s.billingClient(w, r); ok {
				s.requestPlan(w, r, id)
			}
			return
		case "customer":
			var owes bool
			_ = s.db.QueryRow(`SELECT billing_suspended FROM users WHERE id = ?`, userFrom(r).ID).Scan(&owes)
			if id == 0 && owes {
				apiError(w, 409, "billing_suspended")
				return
			}
			s.editShopClient(w, r, owner, id)
			return
		case "delete-client":
			if _, ok := s.billingClient(w, r); !ok {
				return
			}
			r.URL.RawQuery = ""
			s.handleUserDelete(w, r)
			return
		case "paid", "decline", "cancel-invoice":
			var ok bool
			if s.db.QueryRow("SELECT u.shop=? AND u.role='user' AND u.guest=0 AND u.trashed=0 FROM invoices i JOIN users u ON i.user_id=u.id WHERE i.id=?", owner, id).Scan(&ok) != nil || !ok {
				apiError(w, 404, "not_found")
				return
			}
			switch action {
			case "paid":
				s.handleInvoicePaid(w, r)
			case "decline":
				s.handleInvoiceReject(w, r)
			case "cancel-invoice":
				s.handleInvoiceCancel(w, r)
			}
			return
		case "invoice":
			s.handleBillingInvoice(w, r)
			return
		case "send-invoice":
			s.handleInvoiceSend(w, r)
			return
		case "site":
			var in struct {
				Domain string
				DNS    bool
			}
			if !readJSON(w, r, &in) {
				return
			}
			mode, www := "billing", "none"
			s.createSite(w, r, siteInput{Domain: &in.Domain, Mode: &mode, WWW: &www, DNS: &in.DNS}, true)
			return
		}
	}
	var in struct {
		Title, Intro, Color, Kind, Body, Code   string
		Enabled, Published, Rich                bool
		Logo, Headline, Contacts                *string
		Template, Capacity, Discount, Remaining int
		Shop                                    int64
		Plan                                    HostingPlan
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.Title = strings.TrimSpace(in.Title)
	in.Code = strings.ToUpper(strings.TrimSpace(in.Code))
	var res sql.Result
	if u.IsAdmin() {
		if action != "grant" || u.ClusterID != 0 && in.Shop <= 0 {
			apiError(w, 403, "forbidden")
			return
		}
		if in.Template < 0 || in.Capacity < 0 || in.Capacity > noCapacity {
			apiError(w, 400, "invalid_plan")
			return
		}
		if in.Capacity == 0 {
			in.Capacity = noCapacity
		}
		if in.Shop != 0 {
			res, err = s.db.Exec(`UPDATE billing_shops SET template=nullif(?,0),capacity=?,enabled=?
 WHERE id=? AND reseller=? AND removed=0 AND EXISTS(SELECT 1 FROM users WHERE id=reseller AND trashed=0 AND role='user' AND guest=0 AND shop IS NULL)
 AND (?=0 OR EXISTS(SELECT 1 FROM hosting_plans WHERE id=? AND shop IS NULL))`, in.Template, in.Capacity, in.Enabled, in.Shop, id, in.Template, in.Template)
		} else {
			res, err = s.db.Exec(grantResellerSQL, in.Template, in.Capacity, in.Enabled, id, in.Template, in.Template)
		}
	} else {
		switch action {
		case "brand":
			var logo *string
			if in.Logo != nil {
				v, bad := shopLogo(*in.Logo)
				if bad != "" {
					apiError(w, 400, "brand_invalid", bad)
					return
				}
				logo = &v
			}
			if in.Headline != nil && len(*in.Headline) > 200 || in.Contacts != nil && len(*in.Contacts) > 600 {
				apiError(w, 400, "bad_request")
				return
			}
			if len(in.Title) > 0 && len(in.Title) <= 100 && len(in.Intro) <= 2000 && brandColorRe.MatchString(in.Color) {
				res, err = s.db.Exec("UPDATE billing_shops SET title=?,intro=?,color=?,logo=coalesce(?,logo),headline=coalesce(?,headline),contacts=coalesce(?,contacts) WHERE id=?", in.Title, in.Intro, in.Color, logo, in.Headline, in.Contacts, owner)
			}
		case "post":
			if in.Rich {
				in.Body = shopHTML(in.Body)
			}
			if len(in.Title) > 0 && len(in.Title) <= 180 && len(in.Body) > 0 && len(in.Body) <= 30000 {
				if id == 0 {
					res, err = s.db.Exec("INSERT INTO billing_posts(shop,kind,title,body,published,rich) VALUES(?,?,?,?,?,?)", owner, in.Kind, in.Title, in.Body, in.Published, in.Rich)
				} else {
					res, err = s.db.Exec("UPDATE billing_posts SET kind=?,title=?,body=?,published=?,rich=? WHERE shop=? AND id=?", in.Kind, in.Title, in.Body, in.Published, in.Rich, owner, id)
				}
			}
		case "remove":
			res, err = s.db.Exec("DELETE FROM billing_posts WHERE shop=? AND id=?", owner, id)
		case "promo":
			if promoPattern.MatchString(in.Code) && in.Remaining <= 1000000 {
				res, err = s.db.Exec(`INSERT INTO billing_promos(shop,code,discount,remaining) VALUES(?,?,?,?) ON CONFLICT(shop,code) DO UPDATE SET discount=excluded.discount,remaining=excluded.remaining`, owner, in.Code, in.Discount, in.Remaining)
			}
		case "plan":
			res, err = s.saveShopPlan(owner, id, in.Plan)
		case "remove-plan":
			// A plan somebody is on stays: without it they would have no limits.
			err = s.inTx(func(tx *sql.Tx) error {
				var used bool
				if e := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM users WHERE plan_id=?1 OR plan_next=?1) FROM hosting_plans WHERE id=?1 AND shop=?2 AND reseller=0`, id, owner).Scan(&used); errors.Is(e, sql.ErrNoRows) {
					return errChanged
				} else if e != nil {
					return e
				}
				if used {
					return errPlanUsed
				}
				var e error
				res, e = tx.Exec("DELETE FROM hosting_plans WHERE shop=? AND id=? AND reseller=0", owner, id)
				return e
			})
		case "remove-promo":
			res, err = s.db.Exec("DELETE FROM billing_promos WHERE shop=? AND code=?", owner, in.Code)
		case "access":
			err = s.inTx(func(tx *sql.Tx) error {
				status := "disabled"
				if in.Enabled {
					status = "active"
				}
				var e error
				res, e = tx.Exec(`UPDATE users SET status=?,shop_blocked=? WHERE shop=? AND id=? AND role='user' AND guest=0 AND trashed=0 AND (status='active' OR shop_blocked=1)`, status, !in.Enabled, owner, id)
				if e != nil {
					return e
				}
				if n, _ := res.RowsAffected(); n != 1 {
					return errChanged
				}
				if !in.Enabled {
					_, e = tx.Exec("DELETE FROM sessions WHERE user_id=?", id)
				}
				return e
			})
		}
	}
	if errors.Is(err, errChanged) {
		apiError(w, 404, "not_found")
		return
	}
	if err != nil && action == "plan" && strings.Contains(err.Error(), "UNIQUE") {
		apiError(w, 409, "plan_name_taken")
		return
	}
	if errors.Is(err, errPlan) {
		apiError(w, 400, "invalid_plan")
		return
	}
	if errors.Is(err, errPlanUsed) {
		apiError(w, 409, "plan_in_use")
		return
	}
	if err != nil || res == nil {
		apiError(w, 400, "bad_request")
		return
	}
	if n, _ := res.RowsAffected(); n != 1 {
		apiError(w, 404, "not_found")
		return
	}
	if action == "plan" && id != 0 {
		go s.planChanged(context.WithoutCancel(r.Context()))
	}
	if action == "grant" {
		s.syncResellerBills()
	}
	s.audit(r, u, "billingpro."+action, r.PathValue("id"), true, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

var errPlanUsed = errors.New("plan in use")

var promoPattern = regexp.MustCompile("^[A-Z0-9_-]{3,32}$")

// Resellers set their own retail prices and quotas. Zero means unlimited,
// so a finite ceiling must never accept zero. Privileged capabilities
// (SSH, modules, PHP and CPU limits) come only from the server owner; of the
// modules the reseller may leave some out of a plan, and of the limits set
// lower ones.
func (s *Server) saveShopPlan(owner, id int64, p HostingPlan) (sql.Result, error) {
	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" || len(p.Name) > 60 || len(p.Description) > 1000 || p.Price < 1 || p.Price > 1e9 {
		return nil, errPlan
	}
	for k, v := range p.Own {
		if !planLimitOK(k, v) {
			return nil, errPlan
		}
	}
	// hosting_plans.name has a global UNIQUE constraint. Readers strip this
	// shop prefix so two resellers can both sell a plan called "Start".
	p.Name = strconv.FormatInt(owner, 10) + ":" + p.Name
	var res sql.Result
	err := s.inTx(func(tx *sql.Tx) error {
		var template sql.NullInt64
		if err := tx.QueryRow("SELECT template FROM billing_shops WHERE id=? AND enabled=1", owner).Scan(&template); err != nil {
			return err
		}
		// Without a plan nothing limits the numbers, and the new plan keeps
		// the defaults: SFTP only, no modules, no Docker apps.
		cap := &HostingPlan{}
		if template.Valid {
			var err error
			if cap, err = scanHostingPlan(tx.QueryRow("SELECT "+planLimitCols+"WHERE shop IS NULL AND id=?", template.Int64)); err != nil {
				return err
			}
		}
		for _, key := range []string{"sites", "databases", "ftp", "mail_domains", "mailboxes", "dns_zones", "cron"} {
			v, l := p.limit(key), cap.limit(key)
			if v < 0 || v > 100000 || l > 0 && (v == 0 || v > l) {
				return errPlan
			}
		}
		if p.DiskMB < 0 || p.DiskMB > 100<<20 || cap.DiskMB > 0 && (p.DiskMB == 0 || p.DiskMB > cap.DiskMB) {
			return errPlan
		}
		var err error
		if id == 0 {
			res, err = tx.Exec(`INSERT INTO hosting_plans(shop,name,description,price,public,sites,databases,ftp,mail_domains,mailboxes,dns_zones,cron,disk_mb) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				owner, p.Name, p.Description, p.Price, p.Public, p.Sites, p.Databases, p.FTP, p.MailDomains, p.Mailboxes, p.DNSZones, p.Cron, p.DiskMB)
		} else {
			res, err = tx.Exec(`UPDATE hosting_plans SET name=?,description=?,price=?,public=?,sites=?,databases=?,ftp=?,mail_domains=?,mailboxes=?,dns_zones=?,cron=?,disk_mb=? WHERE shop=? AND id=?`, p.Name, p.Description, p.Price, p.Public, p.Sites, p.Databases, p.FTP, p.MailDomains, p.Mailboxes, p.DNSZones, p.Cron, p.DiskMB, owner, id)
		}
		if err != nil {
			return err
		}
		made := id
		if id == 0 {
			if made, err = res.LastInsertId(); err != nil {
				return err
			}
		}
		var off string
		if err := tx.QueryRow("SELECT modules_off FROM hosting_plans WHERE shop=? AND id=?", owner, made).Scan(&off); errors.Is(err, sql.ErrNoRows) {
			return nil // not a plan of this shop: nothing was changed
		} else if err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE hosting_plans SET modules_off=? WHERE id=?", modulesOff(off, p), made); err != nil {
			return err
		}
		if cap.ID != 0 {
			if _, err := tx.Exec("UPDATE hosting_plans SET ("+inheritedCols+") = (SELECT "+inheritedCols+" FROM hosting_plans WHERE id=?) WHERE id=?", cap.ID, made); err != nil {
				return err
			}
		} else if _, err := tx.Exec("UPDATE hosting_plans SET ("+inheritedCols+") = "+inheritedNone+" WHERE id=?", made); err != nil {
			return err
		}
		if p.Own != nil {
			own, _ := json.Marshal(p.Own)
			if _, err := tx.Exec("UPDATE hosting_plans SET own_limits=? WHERE id=?", string(own), made); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(applyOwnLimits+" WHERE id=?", made); err != nil {
			return err
		}
		_, err = tx.Exec(dropModulesOff+"WHERE id=?", made)
		return err
	})
	return res, err
}

func (s *Server) orderOwner(r *http.Request) int64 {
	u := userFrom(r)
	if u.IsAdmin() {
		return 0
	}
	if id := s.shopID(u.ID); id > 0 {
		return id
	}
	return -1
}

func (s *Server) registerShopClient(w http.ResponseWriter, r *http.Request, owner int64, p *HostingPlan, login, password, promo string, o BillingOrder) {
	ip := clientIP(r)
	orderLimiter().Fail(ip)
	login = strings.ToLower(strings.TrimSpace(login))
	promo = strings.ToUpper(strings.TrimSpace(promo))
	if !ValidLogin(login) || !s.loginFreeForSystem(login) {
		apiError(w, 400, "invalid_login")
		return
	}
	if e := auth.ValidatePassword(password); e != nil {
		apiError(w, 400, e.Error())
		return
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	// With mail the address is confirmed first: the account is made when the
	// link in the letter is opened. Without mail nobody could confirm, and
	// the registration waits for the reseller to accept it.
	confirm := s.canMail() && s.mailFrom() != ""
	token, status, mark := "", "new", ""
	if confirm {
		token = randomToken()
		status, mark = "unconfirmed", tokenHash(token)
	}
	err = s.inTx(func(tx *sql.Tx) error {
		var discount int
		if promo != "" {
			if e := tx.QueryRow("SELECT discount FROM billing_promos WHERE shop=? AND code=? AND remaining>0", owner, promo).Scan(&discount); e != nil {
				return errInvalidPromo
			}
		}
		if !confirm && promo != "" {
			if _, e := tx.Exec("UPDATE billing_promos SET remaining=remaining-1 WHERE shop=? AND code=?", owner, promo); e != nil {
				return e
			}
		}
		// Typed again: the letter of the last try no longer counts.
		if _, e := tx.Exec("DELETE FROM billing_orders WHERE shop=? AND email=? COLLATE NOCASE AND status='unconfirmed'", owner, o.Email); e != nil {
			return e
		}
		amount := max(1, (p.Price*(100-discount)+50)/100)
		res, e := tx.Exec(`INSERT INTO billing_orders(shop,name,email,phone,comment,plan_id,plan_name,ip,registration,pw_hash,discount,quoted,quoted_currency,status,confirm_hash,promo)
 SELECT ?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,? WHERE NOT EXISTS(SELECT 1 FROM users WHERE login=?)
 AND EXISTS(SELECT 1 FROM hosting_plans WHERE id=? AND shop=? AND public=1 AND price=?)`, owner, o.Name, o.Email, o.Phone, o.Comment, p.ID, p.Name, ip, login, hash, discount, amount, o.Currency, status, mark, promo, login, p.ID, owner, p.Price)
		if e != nil {
			return e
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return errChanged
		}
		return nil
	})
	if errors.Is(err, errInvalidPromo) {
		apiError(w, 400, "invalid_promo")
		return
	}
	if errors.Is(err, errChanged) {
		apiError(w, 409, "login_taken")
		return
	}
	if err != nil && !strings.Contains(err.Error(), "UNIQUE") {
		apiError(w, 500, "internal")
		return
	}
	if err != nil {
		apiError(w, 409, "order_exists")
		return
	}
	if confirm {
		if err := s.mailShopConfirm(r, owner, o, p.Name, token); err != nil {
			s.log.Warn("registration letter", "err", err)
			_, _ = s.db.Exec("DELETE FROM billing_orders WHERE confirm_hash=?", mark)
			apiError(w, 502, "confirm_mail_failed")
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "confirm": true, "mailed": true})
		return
	}
	s.notifyShopOrder(owner, o, p.Name, false)
	writeJSON(w, 200, map[string]any{"ok": true})
}

var errInvalidPromo = errors.New("invalid promo")

// shopConfirmFor is how long the link of a registration letter works.
const shopConfirmFor = 48 * time.Hour

func tokenHash(t string) string {
	sum := sha256.Sum256([]byte(t))
	return hex.EncodeToString(sum[:])
}

func randomToken() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *Server) notifyShopOrder(owner int64, o BillingOrder, plan string, account bool) {
	var reseller int64
	if s.db.QueryRow("SELECT reseller FROM billing_shops WHERE id=?", owner).Scan(&reseller) != nil {
		return
	}
	key := "billing.order"
	if account {
		key = "billing.signup"
	}
	s.notify(notice{Cat: "billing", Users: []int64{reseller}, Text: func(l string) string { return tr(l, key, esc(o.Name), esc(o.Email), esc(plan)) }})
}

// mailShopConfirm sends the letter whose link finishes a registration. The
// link leads to the reseller's site the visitor registered on.
func (s *Server) mailShopConfirm(r *http.Request, owner int64, o BillingOrder, plan, token string) error {
	name := s.branding().public().Name
	_ = s.db.QueryRow(`SELECT title FROM billing_shops WHERE id = ?`, owner).Scan(&name)
	host, _, _ := strings.Cut(strings.ToLower(r.Host), ":")
	who := fullName(splitName(o.Name))
	l := letter{Lang: "uk", Subject: "[" + name + "] Підтвердьте адресу, щоб завершити реєстрацію", Title: "Підтвердьте адресу", Hello: greeting("uk", who),
		Body:   "Цю адресу вказали під час реєстрації. Щоб завершити її, натисніть кнопку нижче: обліковий запис буде створено, і ми надішлемо рахунок за перший місяць.",
		Rows:   []letterRow{{Key: "Тариф", Value: plan}},
		Note:   "Посилання діє 48 годин. Якщо ви не реєструвалися, просто проігноруйте цей лист: без підтвердження нічого не створюється.",
		Button: "Підтвердити адресу", URL: "https://" + host + "/#confirm=" + token,
		Foot: tr("uk", "mail.footer_billing", name)}
	return s.sendLetter(s.mailFrom(), mailTo(who, o.Email), l)
}

// handleShopConfirm finishes a registration whose letter was opened: the
// account is made, and the first invoice goes out. When the shop has no
// free place, the order waits for the reseller as any other.
func (s *Server) handleShopConfirm(w http.ResponseWriter, r *http.Request) {
	owner := portalOwner(r)
	if owner == 0 || !s.ordersOpen(s.billing(), owner) {
		apiError(w, 404, "billing_off")
		return
	}
	var in struct {
		Token string `json:"token"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if len(in.Token) != 48 {
		apiError(w, 404, "confirm_expired")
		return
	}
	var id int64
	var promo string
	err := s.inTx(func(tx *sql.Tx) error {
		if e := tx.QueryRow(`SELECT id, promo FROM billing_orders WHERE shop=? AND status='unconfirmed' AND confirm_hash=? AND created_at>=?`,
			owner, tokenHash(in.Token), time.Now().Add(-shopConfirmFor).Unix()).Scan(&id, &promo); e != nil {
			return errChanged
		}
		if promo != "" {
			res, e := tx.Exec("UPDATE billing_promos SET remaining=remaining-1 WHERE shop=? AND code=? AND remaining>0", owner, promo)
			if e != nil {
				return e
			}
			if n, _ := res.RowsAffected(); n != 1 {
				return errInvalidPromo
			}
		}
		_, e := tx.Exec(`UPDATE billing_orders SET status='new', confirm_hash='' WHERE id=?`, id)
		return e
	})
	switch {
	case errors.Is(err, errChanged):
		apiError(w, 404, "confirm_expired")
		return
	case errors.Is(err, errInvalidPromo):
		apiError(w, 409, "invalid_promo")
		return
	case err != nil && strings.Contains(err.Error(), "UNIQUE"):
		apiError(w, 409, "order_exists")
		return
	case err != nil:
		apiError(w, 500, "internal")
		return
	}
	list := s.billingOrders(`WHERE id = ? AND status = 'new' AND shop = ?`, id, owner)
	if len(list) != 1 {
		apiError(w, 404, "confirm_expired")
		return
	}
	out := map[string]any{"ok": true, "login": list[0].Registration}
	done, code := s.acceptOrder(r, list[0], owner, true)
	if code == "" {
		out["account"], out["mailed"] = true, done.Mailed
	}
	s.notifyShopOrder(owner, list[0], list[0].PlanName, code == "")
	writeJSON(w, 200, out)
}
