package panel

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
)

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
	s.syncShopPlans()
	go s.planChanged(context.Background())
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

// What a reseller's client plans take from the reseller plan: everything a
// reseller cannot set. Their names, prices and counts stay the reseller's.
const inheritedCols = `php_memory_mb,php_workers,php_time,upload_mb,cpu_percent,memory_mb,ssh,ai,wordpress,analytics,speed,diskanalyzer,cloudflare,docker_apps,docker_memory_mb,traffic_gb,replay,dbdoctor,siteaudit,antispam,db_connections,db_seconds`

// Without a reseller plan: SFTP and nothing else.
const inheritedNone = `(0,0,0,0,0,0,'sftp',0,0,0,0,0,0,0,0,0,0,0,0,0,0,0)`

// ownLimits are the limits a shop plan may have of its own, no higher than
// its reseller plan's. none is what 0 means: a PHP default, or 0 for no limit.
var ownLimits = []struct {
	key            string
	min, max, none int
}{
	{"cpu_percent", 1, 100 * 1024, 0}, {"memory_mb", 64, 1 << 24, 0},
	{"php_memory_mb", 1, 16384, capMemoryMB}, {"php_workers", 1, 500, capWorkers},
	{"php_time", 1, 86400, capTime}, {"upload_mb", 1, 10240, capUploadMB},
	{"db_connections", 1, 10000, 0}, {"db_seconds", 5, 86400, 0},
}

func planLimitOK(key string, v int) bool {
	for _, l := range ownLimits {
		if l.key == key {
			return v == 0 || v >= l.min && v <= l.max
		}
	}
	return false
}

// applyOwnLimits lowers what a shop plan took from its reseller plan to its
// own limits; a higher one changes nothing.
var applyOwnLimits = func() string {
	var set []string
	for _, l := range ownLimits {
		own := "coalesce(json_extract(own_limits,'$." + l.key + "'),0)"
		cap := "iif(" + l.key + "=0," + strconv.Itoa(l.none) + "," + l.key + ")"
		set = append(set, l.key+"=iif("+own+">0 AND ("+cap+"=0 OR "+own+"<"+cap+"),"+own+","+l.key+")")
	}
	return "UPDATE hosting_plans SET " + strings.Join(set, ",")
}()

// A reseller may leave a module of the reseller plan out of a shop plan.
const dropModulesOff = `UPDATE hosting_plans SET ai = ai AND instr(modules_off,',ai,') = 0,
	wordpress = wordpress AND instr(modules_off,',wordpress,') = 0, analytics = analytics AND instr(modules_off,',analytics,') = 0,
	speed = speed AND instr(modules_off,',speed,') = 0, diskanalyzer = diskanalyzer AND instr(modules_off,',diskanalyzer,') = 0,
	cloudflare = cloudflare AND instr(modules_off,',cloudflare,') = 0,
	dbdoctor = dbdoctor AND instr(modules_off,',dbdoctor,') = 0,
	siteaudit = siteaudit AND instr(modules_off,',siteaudit,') = 0,
	antispam = antispam AND instr(modules_off,',antispam,') = 0,
	replay = replay AND instr(modules_off,',replay,') = 0 `

// modulesOff is the list after a save: a module the request says nothing
// about stays as it was.
func modulesOff(old string, p HostingPlan) string {
	out := ""
	for _, m := range []struct {
		name string
		on   *bool
	}{{"ai", p.AI}, {"wordpress", p.WordPress}, {"analytics", p.Analytics}, {"speed", p.Speed}, {"diskanalyzer", p.DiskAnalyzer}, {"cloudflare", p.Cloudflare}, {"replay", p.Replay}, {"dbdoctor", p.DBDoctor}, {"siteaudit", p.SiteAudit}, {"antispam", p.Antispam}} {
		if m.on != nil && !*m.on || m.on == nil && strings.Contains(old, ","+m.name+",") {
			out += "," + m.name
		}
	}
	if out != "" {
		out += ","
	}
	return out
}

// syncShopPlans brings the client plans of every shop up to its reseller
// plan as it is now; without a plan: SFTP and nothing else.
func (s *Server) syncShopPlans() {
	for _, q := range []string{
		`UPDATE hosting_plans SET (` + inheritedCols + `) = (SELECT t.` + strings.ReplaceAll(inheritedCols, ",", ",t.") + `
			FROM billing_shops b JOIN hosting_plans t ON t.id = b.template WHERE b.id = hosting_plans.shop)
			WHERE shop IN (SELECT id FROM billing_shops WHERE removed = 0 AND template IS NOT NULL)`,
		`UPDATE hosting_plans SET (` + inheritedCols + `) = ` + inheritedNone + `
			WHERE shop IN (SELECT id FROM billing_shops WHERE removed = 0 AND template IS NULL)`,
		dropModulesOff + `WHERE shop IS NOT NULL`,
		applyOwnLimits + ` WHERE shop IS NOT NULL`,
	} {
		if _, err := s.db.Exec(q); err != nil {
			s.log.Warn("shop plans", "error", err)
		}
	}
}

// resellerPlanOf is the reseller plan of a reseller, nil for anyone else and
// for a reseller without one.
func (s *Server) resellerPlanOf(userID int64) *HostingPlan {
	var id sql.NullInt64
	_ = s.db.QueryRow(`SELECT template FROM billing_shops WHERE reseller = ? AND removed = 0 AND enabled = 1`, userID).Scan(&id)
	if !id.Valid {
		return nil
	}
	return s.planByID(id.Int64)
}
