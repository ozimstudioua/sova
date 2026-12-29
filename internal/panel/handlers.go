package panel

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/user"
	"regexp"
	"strconv"
	"strings"
	"time"

	"sova/internal/agent"
	"sova/internal/auth"
	"sova/internal/buildinfo"
	"sova/internal/sysinfo"
)

// Issue is something on the server that needs attention.
type Issue struct {
	Level  string `json:"level"` // warning | critical
	Code   string `json:"code"`
	Target string `json:"target,omitempty"`
	Value  string `json:"value,omitempty"`
}

// services lists the server's services. Unless fresh, a list up to 15 s
// old is given as it is, and an older one too while a new one is fetched
// in the background: systemd takes seconds to list its units on some
// servers, and every page of the panel asks. A failed fetch does not take
// the last good list away, and a fetch that began earlier never replaces
// the list of one that began later.
func (s *Server) services(ctx context.Context, fresh bool) ([]agent.Service, error) {
	s.svcMu.Lock()
	if !fresh {
		if s.svcCache != nil {
			list := s.svcCache
			if time.Since(s.svcAt) >= 15*time.Second && !s.svcBusy {
				s.svcBusy = true
				go func() {
					_, _ = s.fetchServices(context.Background(), false)
					s.svcMu.Lock()
					s.svcBusy = false
					s.svcMu.Unlock()
				}()
			}
			s.svcMu.Unlock()
			return list, nil
		}
		// No list yet: the last failure stands for a while, and pages that
		// ask together wait for one fetch.
		if s.svcErr != nil && time.Since(s.svcErrAt) < 15*time.Second {
			err := s.svcErr
			s.svcMu.Unlock()
			return nil, err
		}
		if wait := s.svcWait; wait != nil {
			s.svcMu.Unlock()
			select {
			case <-wait:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			s.svcMu.Lock()
			list, err := s.svcCache, s.svcErr
			s.svcMu.Unlock()
			if list != nil {
				return list, nil
			}
			return nil, err
		}
		wait := make(chan struct{})
		s.svcWait = wait
		s.svcMu.Unlock()
		defer func() {
			s.svcMu.Lock()
			s.svcWait = nil
			s.svcMu.Unlock()
			close(wait)
		}()
		return s.fetchServices(ctx, false)
	}
	s.svcMu.Unlock()
	return s.fetchServices(ctx, true)
}

// fetchServices asks the agent and keeps what it says. The call does not
// end with the request that made it: a page closed meanwhile must not
// leave "canceled" in the cache for everybody.
func (s *Server) fetchServices(ctx context.Context, fresh bool) ([]agent.Service, error) {
	began := time.Now()
	type result struct {
		list []agent.Service
		err  error
	}
	done := make(chan result, 1)
	go func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		var params any
		if fresh {
			params = agent.ServiceListParams{Fresh: true}
		}
		var list []agent.Service
		err := s.agent.Call(cctx, "service.list", params, &list)
		if err == nil && list == nil {
			list = []agent.Service{}
		}
		s.svcMu.Lock()
		if err == nil {
			if !began.Before(s.svcAt) {
				s.svcCache, s.svcAt = list, began
			}
			s.svcErr = nil
		} else if s.svcCache == nil {
			s.svcErr, s.svcErrAt = err, time.Now()
		}
		s.svcMu.Unlock()
		done <- result{list, err}
	}()
	select {
	case r := <-done:
		return r.list, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *Server) handleSystem(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	info := sysinfo.Collect()
	out := map[string]any{"info": info, "version": buildinfo.Version}
	if u.IsAdmin() {
		out["boot"] = bootMarker()
		out["support"] = s.ticketsUnread()
		out["module_updates"] = s.moduleUpdates()
		out["update"] = availableUpdate()
	}
	out["new_files"] = s.newFiles(u)
	if latest, ok := s.metrics.Latest(); ok {
		out["now"] = latest
	}

	issues, summary := s.systemIssues(r.Context(), info, u.IsAdmin())
	if summary != nil {
		out["services"] = summary
	}
	out["issues"] = issues
	writeJSON(w, 200, out)
}

// systemIssues lists what needs attention on the server; admin adds the
// services and certificates, with a count of services by state.
func (s *Server) systemIssues(ctx context.Context, info sysinfo.Info, admin bool) ([]Issue, map[string]int) {
	var summary map[string]int
	issues := []Issue{}
	for _, d := range info.Disks {
		if d.Used+d.Free == 0 {
			continue
		}
		pct := float64(d.Used) / float64(d.Used+d.Free) * 100 // as df computes Use%
		switch {
		case pct >= 95:
			issues = append(issues, Issue{"critical", "disk_full", d.Mount, fmt.Sprintf("%.0f", pct)})
		case pct >= 85:
			issues = append(issues, Issue{"warning", "disk_full", d.Mount, fmt.Sprintf("%.0f", pct)})
		}
		if d.InodesTotal > 0 && float64(d.InodesUsed)/float64(d.InodesTotal) > 0.9 {
			issues = append(issues, Issue{"warning", "inodes_full", d.Mount, ""})
		}
	}
	if latest, ok := s.metrics.Latest(); ok && latest.MemTotal > 0 {
		if float64(latest.MemUsed)/float64(latest.MemTotal) > 0.95 {
			issues = append(issues, Issue{"warning", "memory_low", "", ""})
		}
	}
	if u, ok := s.osUpdates(); ok && admin {
		if u.Security > 0 {
			issues = append(issues, Issue{"warning", "security_updates", "", fmt.Sprint(u.Security)})
		}
		if u.RebootRequired {
			issues = append(issues, Issue{"warning", "reboot_required", "", ""})
		}
	}
	if admin {
		issues = append(issues, s.downSites()...)
		issues = append(issues, s.moduleIssues()...)
		issues = append(issues, s.dockerIssues(ctx)...)
		issues = append(issues, s.mailIssues(0)...)
	}
	if n := s.expiringCerts(14 * 24 * time.Hour); n > 0 && admin {
		issues = append(issues, Issue{"warning", "certs_expiring", "", fmt.Sprint(n)})
	}
	if admin {
		list, err := s.services(ctx, false)
		if err != nil {
			issues = append(issues, Issue{"critical", "agent_down", "", ""})
		}
		for _, sv := range list {
			if sv.Active == "failed" {
				issues = append(issues, Issue{"critical", "service_failed", sv.Name, sv.Unit})
			}
		}
		summary = map[string]int{"total": len(list)}
		for _, sv := range list {
			summary[sv.Active]++
		}
	}
	return issues, summary
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	rng := r.URL.Query().Get("range")
	if rng == "" {
		rng = "1h"
	}
	series, err := s.metrics.Query(r.Context(), rng)
	if err != nil {
		apiError(w, 400, "bad_request", err.Error())
		return
	}
	writeJSON(w, 200, series)
}

func (s *Server) handleServices(w http.ResponseWriter, r *http.Request) {
	list, err := s.services(r.Context(), r.URL.Query().Get("fresh") == "1")
	if err != nil {
		apiError(w, http.StatusBadGateway, agentCode(err), err.Error())
		return
	}
	if list == nil {
		list = []agent.Service{}
	}
	writeJSON(w, 200, list)
}

func agentCode(err error) string {
	if errors.Is(err, agent.ErrUnavailable) {
		return "agent_down"
	}
	return "agent_error"
}

var unitRe = regexp.MustCompile(`^[a-zA-Z0-9@._-]{1,100}$`)

func (s *Server) handleServiceAction(w http.ResponseWriter, r *http.Request) {
	unit, action := r.PathValue("unit"), r.PathValue("action")
	if !unitRe.MatchString(unit) {
		apiError(w, 400, "bad_request")
		return
	}
	p := agent.ServiceActionParams{Unit: unit, Action: action}
	if err := p.Check(); err != nil {
		apiError(w, 400, "bad_request", err.Error())
		return
	}
	u := userFrom(r)
	var res map[string]string
	err := s.agent.Call(r.Context(), "service.action", p, &res)
	s.audit(r, u, "service."+action, unit, err == nil, errString(err))
	if err != nil {
		apiError(w, http.StatusBadGateway, agentCode(err), err.Error())
		return
	}
	_, _ = s.services(r.Context(), true)
	writeJSON(w, 200, res)
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// ---- users ----

var loginRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,31}$`)

// ValidLogin reports whether s is an acceptable panel login.
func ValidLogin(s string) bool { return loginRe.MatchString(s) }

func (s *Server) handleUsers(w http.ResponseWriter, r *http.Request) {
	pro := s.proEnabled()
	rows, err := s.db.Query(`SELECT coalesce(b.capacity,0),coalesce(b.template,0),CASE WHEN u.shop IS NULL THEN '' ELSE coalesce(substr(p.name,instr(p.name,':')+1),'Billing Pro') END,coalesce((SELECT reseller FROM billing_shops WHERE id=u.shop),0), ` + prefixed("u.", userCols) + ` FROM users u LEFT JOIN billing_shops b ON b.reseller=u.id AND b.enabled=1 LEFT JOIN hosting_plans p ON p.id=u.plan_id WHERE u.trashed = 0 ORDER BY u.id`)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	defer rows.Close()
	list := []*User{}
	for rows.Next() {
		var shopPlan string
		var settings resellerSettings
		var under int64
		if u, err := scanUser(rows, &settings.Capacity, &settings.Template, &shopPlan, &under); err == nil {
			if pro && settings.Capacity > 0 && u.Role == "user" && !u.Guest {
				u.Role = "reseller"
				u.Reseller = &settings
			}
			u.ShopPlan = shopPlan
			if pro {
				u.ResellerOf = under
			}
			list = append(list, u)
		}
	}
	writeJSON(w, 200, list)
}

func (s *Server) handleUserCreate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Login        string            `json:"login"`
		Password     string            `json:"password"`
		Role         string            `json:"role"`
		Reseller     *resellerSettings `json:"reseller"`
		PlanID       int64             `json:"plan_id"`
		SSH          string            `json:"ssh"` // "": as in the plan
		WordPress    string            `json:"wordpress"`
		Analytics    string            `json:"analytics"`
		Speed        string            `json:"speed"`
		DiskAnalyzer string            `json:"diskanalyzer"`
		Cloudflare   string            `json:"cloudflare"`
		Replay       string            `json:"replay"`
		DBDoctor     string            `json:"dbdoctor"`
		SiteAudit    string            `json:"siteaudit"`
		Antispam     string            `json:"antispam"`
		AI           string            `json:"ai"` // the same: on, off
		Send         bool              `json:"send_access"`
		userInfo
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.Login = strings.ToLower(strings.TrimSpace(in.Login))
	if !loginRe.MatchString(in.Login) {
		apiError(w, 400, "invalid_login")
		return
	}
	role := in.Role
	// A token must not outlive itself in an administrator it has made.
	if userFrom(r).ViaToken && role == "admin" {
		apiError(w, 403, "token_forbidden")
		return
	}
	if userFrom(r).ClusterID != 0 {
		var allowed bool
		if role != "user" || in.SSH != "" || in.Reseller != nil ||
			in.AI+in.WordPress+in.Speed+in.Analytics+in.Cloudflare+in.DiskAnalyzer+in.Replay+in.DBDoctor+in.SiteAudit+in.Antispam != "" ||
			s.db.QueryRow("SELECT shop IS NULL AND reseller=0 FROM hosting_plans WHERE id=?", in.PlanID).Scan(&allowed) != nil || !allowed {
			apiError(w, 403, "invalid_plan")
			return
		}
	}
	if role == "reseller" {
		if !s.validateReseller(w, r, in.Reseller) {
			return
		}
		in.Role = "user"
	}
	if in.Role != "admin" && in.Role != "user" || in.SSH != "" && !validAccess(in.SSH) ||
		!validModuleOverrides(&in.AI, &in.WordPress, &in.Analytics, &in.Speed, &in.DiskAnalyzer, &in.Cloudflare, &in.Replay, &in.DBDoctor, &in.SiteAudit, &in.Antispam) {
		apiError(w, 400, "bad_request")
		return
	}
	if code := in.clean(); code != "" {
		apiError(w, 400, code)
		return
	}
	// A user's sites get a system account named after the login: the name
	// must not be a reserved or existing system account.
	if in.Role == "user" && !s.loginFreeForSystem(in.Login) {
		apiError(w, 409, "login_system")
		return
	}
	generated := ""
	if in.Password == "" {
		generated = auth.RandomPassword(16)
		in.Password = generated
	}
	if err := auth.ValidatePassword(in.Password); err != nil {
		apiError(w, 400, err.Error())
		return
	}
	hash, err := auth.HashPassword(in.Password)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	var plan any
	if in.PlanID > 0 {
		var valid bool
		if s.db.QueryRow("SELECT shop IS NULL FROM hosting_plans WHERE id=?", in.PlanID).Scan(&valid) != nil || !valid {
			apiError(w, 400, "invalid_plan")
			return
		}
		plan = in.PlanID
	}
	// The plan is checked by the insert itself: a plan deleted meanwhile
	// fails the foreign key instead of leaving the user without limits.
	cols, args := in.sets()
	q := `INSERT INTO users (login, password_hash, role, plan_id, ssh, ai, wordpress, analytics, speed, diskanalyzer, cloudflare, replay, dbdoctor, siteaudit, antispam`
	for _, c := range cols {
		q += ", " + c
	}
	var id int64
	err = s.inTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(q+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?`+strings.Repeat(",?", len(cols))+`)`, append([]any{in.Login, hash, in.Role, plan, in.SSH, in.AI, in.WordPress, in.Analytics, in.Speed, in.DiskAnalyzer, in.Cloudflare, in.Replay, in.DBDoctor, in.SiteAudit, in.Antispam}, args...)...)
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		if err == nil && role == "reseller" {
			return grantReseller(tx, id, in.Reseller)
		}
		return err
	})
	if err != nil {
		switch {
		case s.inTrash("users", "login", in.Login):
			apiError(w, 409, "name_in_trash", in.Login)
		case strings.Contains(err.Error(), "UNIQUE"):
			apiError(w, 409, "login_taken")
		case errors.Is(err, errPlan), strings.Contains(err.Error(), "FOREIGN KEY"):
			apiError(w, 400, "invalid_plan")
		default:
			apiError(w, 500, "internal")
		}
		return
	}
	if role == "reseller" {
		s.syncResellerBills()
	}
	s.audit(r, userFrom(r), "user.create", in.Login, true, "role="+role)
	nu, _ := scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE id = ?`, id))
	out := map[string]any{"user": s.publicUser(nu), "password": generated}
	// The account stands whether or not the letter left: the answer says
	// which, so the password can be passed on by hand.
	if in.Send && nu.Email != "" {
		err := s.mailWelcome(nu)
		if err != nil {
			s.log.Warn("access mail", "user", id, "err", err)
		}
		out["mailed"] = err == nil
	}
	writeJSON(w, 201, out)
}

// mailWelcome sends a new user the panel's address, their login only.
func (s *Server) mailWelcome(u *User) error {
	if !s.canMail() {
		return errors.New("mail is not set up on this server")
	}
	from := s.mailFrom()
	if from == "" {
		return errNoSender
	}
	name := s.branding().public().Name
	who := fullName(u.FirstName, u.LastName)
	title := tr(u.Lang, "mail.access_title")
	l := letter{Lang: u.Lang, Subject: "[" + name + "] " + title, Title: title, Hello: greeting(u.Lang, who),
		Rows: []letterRow{{Key: tr(u.Lang, "mail.login"), Value: u.Login, Code: true}},
		Note: tr(u.Lang, "mail.access_note"), Foot: tr(u.Lang, "mail.footer_billing", name)}
	if addr := s.panelAddress(); addr != "" {
		l.Rows = append([]letterRow{{Key: tr(u.Lang, "mail.panel"), Value: addr}}, l.Rows...)
		l.Button, l.URL = tr(u.Lang, "mail.open"), addr
	}
	return s.sendLetter(from, mailTo(who, u.Email), l)
}

// CreateUser inserts a panel user; shared with the CLI.
func CreateUser(db *sql.DB, login, password, role, email string) (int64, error) {
	hash, err := auth.HashPassword(password)
	if err != nil {
		return 0, err
	}
	res, err := db.Exec(`INSERT INTO users (login, password_hash, role, email) VALUES (?,?,?,?)`, login, hash, role, email)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Server) targetUser(w http.ResponseWriter, r *http.Request) (*User, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		apiError(w, 400, "bad_request")
		return nil, false
	}
	t, err := scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE id = ? AND trashed = 0`, id))
	if err != nil {
		apiError(w, 404, "not_found")
		return nil, false
	}
	return t, true
}

func (s *Server) handleUserUpdate(w http.ResponseWriter, r *http.Request) {
	t, ok := s.targetUser(w, r)
	if !ok {
		return
	}
	var in struct {
		Role         *string           `json:"role"`
		Reseller     *resellerSettings `json:"reseller"`
		Status       *string           `json:"status"`
		Password     *string           `json:"password"`
		ResetTOTP    bool              `json:"reset_totp"`
		Revision     string            `json:"revision"` // optimistic concurrency for Cluster
		PlanID       *int64            `json:"plan_id"`  // 0: none
		SSH          *string           `json:"ssh"`      // "": as in the plan
		WordPress    *string           `json:"wordpress"`
		Analytics    *string           `json:"analytics"`
		Speed        *string           `json:"speed"`
		DiskAnalyzer *string           `json:"diskanalyzer"`
		Cloudflare   *string           `json:"cloudflare"`
		Replay       *string           `json:"replay"`
		DBDoctor     *string           `json:"dbdoctor"`
		SiteAudit    *string           `json:"siteaudit"`
		Antispam     *string           `json:"antispam"`
		AI           *string           `json:"ai"` // the same: on, off
		userInfo
	}
	if !readJSON(w, r, &in) {
		return
	}
	me := userFrom(r)
	if me.ClusterID != 0 && (t.IsAdmin() || t.Guest || in.Role != nil || in.Reseller != nil || in.Password != nil || in.ResetTOTP || in.Revision == "") {
		apiError(w, 403, "forbidden")
		return
	}
	if me.ViaToken && (t.IsAdmin() || in.Role != nil && *in.Role == "admin") {
		apiError(w, 403, "token_forbidden")
		return
	}
	// Check the whole request before anything is written.
	reseller := in.Role != nil && *in.Role == "reseller"
	if reseller {
		if !s.validateReseller(w, r, in.Reseller) {
			return
		}
		if t.IsAdmin() || t.Guest {
			apiError(w, 400, "bad_request")
			return
		}
	} else if in.Role != nil && *in.Role != "admin" && *in.Role != "user" {
		apiError(w, 400, "bad_request")
		return
	}
	if in.Status != nil && *in.Status != "active" && *in.Status != "disabled" || in.SSH != nil && *in.SSH != "" && !validAccess(*in.SSH) ||
		!validModuleOverrides(in.AI, in.WordPress, in.Analytics, in.Speed, in.DiskAnalyzer, in.Cloudflare, in.Replay, in.DBDoctor, in.SiteAudit, in.Antispam) {
		apiError(w, 400, "bad_request")
		return
	}
	if code := in.clean(); code != "" {
		apiError(w, 400, code)
		return
	}
	demotes := (in.Role != nil && *in.Role != "admin") || (in.Status != nil && *in.Status != "active")
	if t.ID == me.ID && demotes {
		apiError(w, 400, "cannot_demote_self")
		return
	}
	generated, hash := "", ""
	if in.Password != nil {
		pw := *in.Password
		if pw == "" {
			generated = auth.RandomPassword(16)
			pw = generated
		}
		if err := auth.ValidatePassword(pw); err != nil {
			apiError(w, 400, err.Error())
			return
		}
		h, err := auth.HashPassword(pw)
		if err != nil {
			apiError(w, 500, "internal")
			return
		}
		hash = h
	}
	var plan any
	if in.PlanID != nil && *in.PlanID > 0 {
		plan = *in.PlanID
	}

	tx, err := s.db.Begin()
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	defer tx.Rollback()
	if me.ClusterID != 0 {
		// Re-read inside the write transaction. An id may have been reused,
		// or a client promoted to admin/reseller while the dialog was open.
		current, err := readClusterClient(tx.QueryRow(clusterClientSQL+" AND u.id=?", t.ID))
		if err != nil || current.Revision != in.Revision {
			apiError(w, 409, "cluster_client_changed")
			return
		}
		if in.PlanID != nil {
			var ok bool
			if tx.QueryRow("SELECT shop IS NULL AND reseller=0 FROM hosting_plans WHERE id=?", *in.PlanID).Scan(&ok) != nil || !ok {
				apiError(w, 400, "invalid_plan")
				return
			}
		}
	}
	var changes []string
	exec := func(q string, args ...any) bool {
		if err == nil {
			_, err = tx.Exec(q, args...)
		}
		return err == nil
	}
	if in.Role != nil {
		if reseller {
			err = grantReseller(tx, t.ID, in.Reseller)
			if errors.Is(err, errPlan) {
				apiError(w, 400, "invalid_plan")
				return
			}
		} else {
			exec(`UPDATE users SET role = ? WHERE id = ?`, *in.Role, t.ID)
			if err == nil {
				err = removeReseller(tx, t.ID)
			}
			if errors.Is(err, errTransferRequired) {
				apiError(w, 409, "reseller_transfer_required")
				return
			}
		}
		changes = append(changes, "role="+*in.Role)
	}
	if in.Status != nil {
		exec(`UPDATE users SET status = ?, shop_blocked=0 WHERE id = ?`, *in.Status, t.ID)
		if *in.Status == "disabled" {
			exec(`DELETE FROM sessions WHERE user_id = ?`, t.ID)
		}
		changes = append(changes, "status="+*in.Status)
	}
	cols, args := in.sets()
	for i, c := range cols {
		exec(`UPDATE users SET `+c+` = ? WHERE id = ?`, args[i], t.ID)
		changes = append(changes, c)
	}
	if hash != "" {
		exec(`UPDATE users SET password_hash = ?, password_changed_at = unixepoch() WHERE id = ?`, hash, t.ID)
		exec(`DELETE FROM sessions WHERE user_id = ? AND token_hash <> ?`, t.ID, sessionFrom(r))
		changes = append(changes, "password")
	}
	if in.PlanID != nil {
		if err == nil {
			var n int
			if err = tx.QueryRow(`SELECT count(*) FROM users u WHERE u.id=? AND
 ((u.shop IS NULL AND ? IS NULL) OR EXISTS(SELECT 1 FROM hosting_plans p WHERE p.id=? AND p.shop IS u.shop))`, t.ID, plan, plan).Scan(&n); err == nil && n == 0 {
				apiError(w, 400, "invalid_plan")
				return
			}
		}
		exec(`UPDATE users SET plan_id = ? WHERE id = ?`, plan, t.ID)
		changes = append(changes, "plan")
	}
	if in.SSH != nil && *in.SSH != t.SSH {
		// The administrator's word also ends what was chosen for single accounts.
		exec(`UPDATE users SET ssh = ? WHERE id = ?`, *in.SSH, t.ID)
		exec(`UPDATE sysusers SET ssh_own = '' WHERE panel_user_id = ?`, t.ID)
		changes = append(changes, "ssh="+*in.SSH)
	}
	for _, m := range []struct {
		column, old string
		value       *string
	}{
		{"wordpress", t.WordPress, in.WordPress}, {"analytics", t.Analytics, in.Analytics}, {"speed", t.Speed, in.Speed}, {"diskanalyzer", t.DiskAnalyzer, in.DiskAnalyzer}, {"cloudflare", t.Cloudflare, in.Cloudflare}, {"replay", t.Replay, in.Replay}, {"dbdoctor", t.DBDoctor, in.DBDoctor}, {"siteaudit", t.SiteAudit, in.SiteAudit}, {"antispam", t.Antispam, in.Antispam},
	} {
		if m.value != nil && *m.value != m.old {
			exec("UPDATE users SET "+m.column+" = ? WHERE id = ?", *m.value, t.ID)
			changes = append(changes, m.column+"="+*m.value)
		}
	}
	if in.AI != nil && *in.AI != t.AI {
		exec(`UPDATE users SET ai = ? WHERE id = ?`, *in.AI, t.ID)
		changes = append(changes, "ai="+*in.AI)
	}
	if in.ResetTOTP {
		exec(`UPDATE users SET totp_enabled = 0, totp_secret = '', totp_pending = '' WHERE id = ?`, t.ID)
		changes = append(changes, "totp_reset")
	}
	// Counted inside the (immediate) transaction: two requests cannot both
	// take away the last administrator.
	if err == nil && demotes {
		var n int
		if err = tx.QueryRow(`SELECT COUNT(*) FROM users WHERE role = 'admin' AND status = 'active'`).Scan(&n); err == nil && n == 0 {
			apiError(w, 400, "last_admin")
			return
		}
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		s.audit(r, me, "user.update", t.Login, false, err.Error())
		apiError(w, 500, "internal")
		return
	}
	if in.PlanID != nil || in.SSH != nil || in.Role != nil {
		go s.planChanged(context.WithoutCancel(r.Context()))
	}
	if in.Status != nil && *in.Status != t.Status {
		go s.accessChanged(context.WithoutCancel(r.Context()))
	}
	if in.Role != nil {
		s.syncResellerBills()
	}
	s.audit(r, me, "user.update", t.Login, true, strings.Join(changes, ","))
	if me.ClusterID != 0 {
		writeJSON(w, 200, map[string]int64{"id": t.ID})
		return
	}
	nu, _ := scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE id = ?`, t.ID))
	writeJSON(w, 200, map[string]any{"user": s.publicUser(nu), "password": generated})
}

// ---- audit ----

type auditEntry struct {
	ID      int64  `json:"id"`
	TS      int64  `json:"ts"`
	Login   string `json:"login"`
	IP      string `json:"ip"`
	Action  string `json:"action"`
	Target  string `json:"target"`
	OK      bool   `json:"ok"`
	Details string `json:"details"`
}

func (s *Server) handleAudit(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
	if before <= 0 {
		before = 1 << 62
	}
	where, args := "id < ?", []any{before}
	if !u.IsAdmin() {
		where += " AND user_id = ?"
		args = append(args, u.ID)
	}
	if f := q.Get("failed"); f == "1" {
		where += " AND ok = 0"
	}
	args = append(args, limit)
	rows, err := s.db.Query(`SELECT id, ts, login, ip, action, target, ok, details FROM audit WHERE `+where+` ORDER BY id DESC LIMIT ?`, args...)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	defer rows.Close()
	list := []auditEntry{}
	for rows.Next() {
		var e auditEntry
		if rows.Scan(&e.ID, &e.TS, &e.Login, &e.IP, &e.Action, &e.Target, &e.OK, &e.Details) == nil {
			if !u.IsAdmin() && strings.Contains(e.Login, "→") {
				e.IP = "" // an administrator's address is not the user's to see
			}
			list = append(list, e)
		}
	}
	writeJSON(w, 200, list)
}

// loginFreeForSystem reports whether a login can become a site owner account:
// not reserved and not a system account the panel did not create.
func (s *Server) loginFreeForSystem(login string) bool {
	if !agent.ValidSysUser(login) {
		return false
	}
	if _, err := user.Lookup(login); err == nil {
		var n int
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM sysusers WHERE name = ?`, login).Scan(&n)
		return n > 0
	}
	return true
}

// ---- swap ----

func (s *Server) handleSwap(w http.ResponseWriter, r *http.Request) {
	var st agent.SwapStatus
	if err := s.agent.Call(r.Context(), "swap.status", nil, &st); err != nil {
		apiError(w, http.StatusBadGateway, agentCode(err), err.Error())
		return
	}
	writeJSON(w, 200, st)
}

func (s *Server) handleSwapSet(w http.ResponseWriter, r *http.Request) {
	var p agent.SwapSetParams
	if !readJSON(w, r, &p) {
		return
	}
	if p.SizeMB != 0 && (p.SizeMB < 256 || p.SizeMB > agent.SwapMaxMB) {
		apiError(w, 400, "bad_request")
		return
	}
	u := userFrom(r)
	var st agent.SwapStatus
	// Emptying a busy swap file, or writing a big one out, takes a while.
	err := s.agent.CallTimeout(r.Context(), 20*time.Minute, "swap.set", p, &st)
	s.audit(r, u, "swap.set", strconv.Itoa(p.SizeMB)+" MB", err == nil, errString(err))
	if err != nil {
		apiError(w, 400, "swap_failed", strings.TrimPrefix(err.Error(), "agent: "))
		return
	}
	writeJSON(w, 200, st)
}

// ---- the server's own settings ----

func (s *Server) handleSystemSettings(w http.ResponseWriter, r *http.Request) {
	var st agent.SystemSettings
	if err := s.agent.Call(r.Context(), "system.settings", nil, &st); err != nil {
		apiError(w, http.StatusBadGateway, agentCode(err), err.Error())
		return
	}
	writeJSON(w, 200, st)
}

func (s *Server) handleSystemSet(w http.ResponseWriter, r *http.Request) {
	var p agent.SystemSetParams
	if !readJSON(w, r, &p) {
		return
	}
	p.Timezone, p.Hostname = strings.TrimSpace(p.Timezone), strings.ToLower(strings.TrimSuffix(strings.TrimSpace(p.Hostname), "."))
	if (p.Timezone != "" && !agent.ValidTimezone(p.Timezone)) || (p.Hostname != "" && !agent.ValidHostname(p.Hostname)) {
		apiError(w, 400, "system_invalid")
		return
	}
	u := userFrom(r)
	var st agent.SystemSettings
	err := s.agent.CallTimeout(r.Context(), 5*time.Minute, "system.set", p, &st)
	detail := strings.TrimSpace(strings.Join([]string{p.Timezone, p.Hostname}, " "))
	if p.NTP != nil {
		detail += fmt.Sprintf(" ntp=%v", *p.NTP)
	}
	s.audit(r, u, "system.set", "server", err == nil, strings.TrimSpace(detail+" "+errString(err)))
	if err != nil {
		apiError(w, 400, "system_failed", strings.TrimPrefix(err.Error(), "agent: "))
		return
	}
	// The panel's own dates (billing, mails) follow the zone at once.
	if p.Timezone != "" {
		if loc, err := time.LoadLocation(p.Timezone); err == nil {
			serverZone.Store(loc)
		}
	}
	writeJSON(w, 200, st)
}

// A panel restart alone must not be reported as a completed server reboot.
func bootMarker() string {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil || len(b) == 0 {
		return ""
	}
	return auth.HashToken(string(b))[:16]
}

func (s *Server) handleSystemReboot(w http.ResponseWriter, r *http.Request) {
	var in agent.RebootParams
	if !readJSON(w, r, &in) {
		return
	}
	if !in.Confirm {
		apiError(w, 400, "bad_request")
		return
	}
	u := userFrom(r)
	var running bool
	if err := s.db.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM tasks WHERE status='running')`).Scan(&running); err != nil {
		apiError(w, 500, "internal")
		return
	}
	if running {
		apiError(w, 409, "reboot_busy")
		return
	}
	boot := bootMarker()
	err := s.agent.Call(r.Context(), "system.reboot", in, nil)
	s.audit(r, u, "system.reboot", "", err == nil, errString(err))
	if err != nil {
		apiError(w, 502, agentCode(err), err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"boot": boot})
}
