package panel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"

	"sova/internal/agent"
)

// Hosting plans limit what a panel user may create. Administrators are not
// limited; an administrator signed in as a user is (they act as that user).

type HostingPlan struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Sites       int    `json:"sites"`
	Databases   int    `json:"databases"`
	FTP         int    `json:"ftp"`
	MailDomains int    `json:"mail_domains"`
	Mailboxes   int    `json:"mailboxes"`
	DNSZones    int    `json:"dns_zones"`
	Cron        int    `json:"cron"`
	DiskMB      int    `json:"disk_mb"`
	// PHP of each site: memory per process, processes, seconds per request,
	// upload size. 0: the server's default cap.
	PHPMemoryMB int `json:"php_memory_mb"`
	PHPWorkers  int `json:"php_workers"`
	PHPTime     int `json:"php_time"`
	UploadMB    int `json:"upload_mb"`
	// CPU (100 = one core) and memory of each of the user's owners.
	CPUPercent int `json:"cpu_percent"`
	MemoryMB   int `json:"memory_mb"`
	// Each database user of its clients: connections at a time and seconds a
	// query (0: no limit). Nil keeps the setting, for programs that do not
	// know the fields.
	DBConnections *int `json:"db_connections"`
	DBSeconds     *int `json:"db_seconds"`
	// A shop plan's own limits, below those of its reseller plan (see
	// ownLimits); nil keeps them.
	Own map[string]int `json:"own,omitempty"`
	// What its clients may use over SSH: none, sftp or shell.
	SSH   string `json:"ssh"`
	Users int    `json:"users"` // how many users have it
	Price int    `json:"price"` // a month, in hundredths; 0: free or not billed
	// Offered on the billing site, with a few words about it.
	Public      bool   `json:"public"`
	Description string `json:"description"`
	// Nil preserves the setting for API clients predating a module.
	Analytics    *bool `json:"analytics"`
	Speed        *bool `json:"speed"`
	DiskAnalyzer *bool `json:"diskanalyzer"`
	Cloudflare   *bool `json:"cloudflare"`
	Replay       *bool `json:"replay"`
	DBDoctor     *bool `json:"dbdoctor"`
	SiteAudit    *bool `json:"siteaudit"`
	Antispam     *bool `json:"antispam"`
	WordPress    *bool `json:"wordpress"`
	AI           *bool `json:"ai"`
	// Docker apps from the catalogue: how many (0: none) and their memory.
	DockerApps     *int `json:"docker_apps"`
	DockerMemoryMB *int `json:"docker_memory_mb"`
	// What the sites may send in a month. Past it the client and the
	// administrators are told; the sites go on.
	TrafficGB *int `json:"traffic_gb"`
	// A plan for resellers: limits for each of their clients, and how many
	// clients a new one may have (0: no limit). Set when the plan is made.
	Reseller bool `json:"reseller"`
	Clients  int  `json:"clients"`
	// Kept by a SOVA Cluster controller (its key there): changed only by it.
	Cluster string `json:"cluster,omitempty"`
}

const planLimitCols = `id, CASE WHEN shop IS NULL THEN name ELSE substr(name,instr(name,':')+1) END, sites, databases, ftp, mail_domains, mailboxes, dns_zones, cron, disk_mb, php_memory_mb, php_workers, php_time, upload_mb, cpu_percent, memory_mb,
	(SELECT COUNT(*) FROM users WHERE plan_id = hosting_plans.id), price, public, description, ssh, ai, wordpress, analytics, speed, diskanalyzer, cloudflare, docker_apps, docker_memory_mb, traffic_gb, reseller, clients, replay, dbdoctor, siteaudit, antispam, coalesce(cluster,''), db_connections, db_seconds, own_limits FROM hosting_plans `

func scanHostingPlan(row interface{ Scan(...any) error }) (*HostingPlan, error) {
	var p HostingPlan
	var own string
	err := row.Scan(&p.ID, &p.Name, &p.Sites, &p.Databases, &p.FTP, &p.MailDomains, &p.Mailboxes, &p.DNSZones, &p.Cron, &p.DiskMB, &p.PHPMemoryMB, &p.PHPWorkers, &p.PHPTime, &p.UploadMB, &p.CPUPercent, &p.MemoryMB, &p.Users, &p.Price, &p.Public, &p.Description, &p.SSH, &p.AI, &p.WordPress, &p.Analytics, &p.Speed, &p.DiskAnalyzer, &p.Cloudflare, &p.DockerApps, &p.DockerMemoryMB, &p.TrafficGB, &p.Reseller, &p.Clients, &p.Replay, &p.DBDoctor, &p.SiteAudit, &p.Antispam, &p.Cluster, &p.DBConnections, &p.DBSeconds, &own)
	if own != "{}" {
		_ = json.Unmarshal([]byte(own), &p.Own)
	}
	return &p, err
}

func (p *HostingPlan) limit(kind string) int {
	switch kind {
	case "sites":
		return p.Sites
	case "databases":
		return p.Databases
	case "ftp":
		return p.FTP
	case "mail_domains":
		return p.MailDomains
	case "mailboxes":
		return p.Mailboxes
	case "dns_zones":
		return p.DNSZones
	case "cron":
		return p.Cron
	}
	return 0
}

// Usage is what a user has now.
type Usage struct {
	Sites       int   `json:"sites"`
	Databases   int   `json:"databases"`
	FTP         int   `json:"ftp"`
	MailDomains int   `json:"mail_domains"`
	Mailboxes   int   `json:"mailboxes"`
	DNSZones    int   `json:"dns_zones"`
	Cron        int   `json:"cron"`
	DiskBytes   int64 `json:"disk_bytes"`
	DBBytes     int64 `json:"db_bytes"` // of DiskBytes, in databases
	Traffic     int64 `json:"traffic"`  // sent this month
}

func (u *Usage) count(kind string) int {
	switch kind {
	case "sites":
		return u.Sites
	case "databases":
		return u.Databases
	case "ftp":
		return u.FTP
	case "mail_domains":
		return u.MailDomains
	case "mailboxes":
		return u.Mailboxes
	case "dns_zones":
		return u.DNSZones
	case "cron":
		return u.Cron
	}
	return 0
}

func (s *Server) usage(userID int64) Usage {
	u, _ := s.usageErr(userID)
	return u
}

const (
	usedSites = `SELECT COUNT(*) FROM sites s JOIN sysusers o ON o.id = s.sysuser_id WHERE o.panel_user_id = ? AND s.status != 'deleting'`
	// One on its way back from the trash has its place already.
	usedDBs = `SELECT COUNT(*) FROM databases d WHERE d.user_id = ? AND (d.trashed = 0 OR EXISTS (SELECT 1 FROM trash t WHERE t.kind = 'db' AND t.ref = d.id AND t.state = 'opening'))`
)

// usageErr counts what the user has; any failed count is an error, so a
// limit is never checked against a number that is too low.
func (s *Server) usageErr(userID int64) (Usage, error) {
	var u Usage
	var qerr error
	q := func(dst any, query string) {
		if err := s.db.QueryRow(query, userID).Scan(dst); err != nil && qerr == nil {
			qerr = err
		}
	}
	q(&u.Sites, usedSites)
	q(&u.Databases, usedDBs)
	q(&u.FTP, `SELECT COUNT(*) FROM ftp_accounts f JOIN sysusers o ON o.id = f.sysuser_id WHERE o.panel_user_id = ? AND f.login <> o.name`)
	q(&u.MailDomains, `SELECT COUNT(*) FROM mail_domains WHERE user_id = ?`)
	q(&u.Mailboxes, `SELECT COUNT(*) FROM mail_boxes b JOIN mail_domains d ON d.id = b.domain_id WHERE d.user_id = ?`)
	q(&u.DNSZones, `SELECT COUNT(*) FROM dns_zones WHERE user_id = ?`)
	q(&u.Cron, `SELECT COUNT(*) FROM cron_jobs c JOIN sysusers o ON o.id = c.sysuser_id WHERE o.panel_user_id = ?`)
	var files, mail int64
	q(&files, `SELECT COALESCE(SUM(disk_bytes), 0) FROM sysusers WHERE panel_user_id = ?`)
	q(&mail, `SELECT COALESCE(SUM(disk_bytes), 0) FROM mail_domains WHERE user_id = ?`)
	// The client's own copies on this server's disk take its space like the rest.
	var copies int64
	q(&copies, `SELECT COALESCE(SUM(b.size), 0) FROM backups b JOIN backup_storages st ON st.id = b.storage_id WHERE b.user_id = ? AND st.type = 'local'`)
	var apps int64
	q(&apps, `SELECT COALESCE(SUM(disk_bytes), 0) FROM docker_apps WHERE user_id = ?`)
	// In the trash, too: the space is taken until it is emptied.
	q(&u.DBBytes, `SELECT COALESCE(SUM(disk_bytes), 0) FROM databases WHERE user_id = ?`)
	u.DiskBytes = files + mail + copies + apps + u.DBBytes
	q(&u.Traffic, `SELECT COALESCE(SUM(bytes_out), 0) FROM traffic_usage WHERE user_id = ? AND day >= strftime('%Y-%m-01', 'now', 'localtime')`)
	return u, qerr
}

func (s *Server) userPlan(userID int64) *HostingPlan {
	p, _ := s.userPlanErr(userID)
	return p
}

// userPlanErr tells "no plan" (nil, nil) from a failed read.
func (s *Server) userPlanErr(userID int64) (*HostingPlan, error) {
	p, err := scanHostingPlan(s.db.QueryRow(`SELECT `+planLimitCols+`WHERE id = (SELECT plan_id FROM users WHERE id = ?)`, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return p, err
}

var (
	errDiskFull = errors.New("disk")
	errUnpaid   = errors.New("unpaid")
	// The plan or the use could not be read: nothing new until it can.
	errLimitUnknown = errors.New("unknown")
)

// checkLimit refuses one more item of kind when the user's plan is used up,
// or anything new when the disk limit is passed. The error names the kind.
func (s *Server) checkLimit(u *User, kind string) error {
	if u.IsAdmin() {
		return nil
	}
	// Nothing new while the account waits for a payment.
	var unpaid bool
	if err := s.db.QueryRow(`SELECT billing_suspended FROM users WHERE id = ?`, u.ID).Scan(&unpaid); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return errLimitUnknown
	} else if unpaid {
		return errUnpaid
	}
	p, err := s.userPlanErr(u.ID)
	if err != nil {
		return errLimitUnknown
	}
	if p == nil {
		return nil
	}
	use, err := s.usageErr(u.ID)
	if err != nil {
		return errLimitUnknown
	}
	if p.DiskMB > 0 && use.DiskBytes >= int64(p.DiskMB)<<20 {
		return errDiskFull
	}
	if n := p.limit(kind); n > 0 && use.count(kind) >= n {
		return errors.New(kind)
	}
	return nil
}

// limitError answers a refused creation.
func limitError(w http.ResponseWriter, err error) {
	if errors.Is(err, errUnpaid) {
		apiError(w, 409, "billing_suspended")
		return
	}
	apiError(w, 403, "plan_limit", err.Error())
}

// overDisk reports whether a non-admin user is past the plan's disk limit.
func (s *Server) overDisk(u *User) bool {
	if u.IsAdmin() {
		return false
	}
	p, err := s.userPlanErr(u.ID)
	if err != nil {
		return true
	}
	if p == nil || p.DiskMB == 0 {
		return false
	}
	use, err := s.usageErr(u.ID)
	return err != nil || use.DiskBytes >= int64(p.DiskMB)<<20
}

// ---- API ----

func (s *Server) hostingPlans() []*HostingPlan {
	return s.shopPlans(0)
}

func (s *Server) handleHostingPlans(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"plans": s.hostingPlans(), "reseller_plans": s.resellerPlans(), "currency": s.billing().Currency, "quota": s.quotaStatus(r.Context()), "disk_max_mb": sitesDiskMB()})
}

// sitesDiskMB is the size of the disk the sites live on, in MB (0: unknown).
// No plan can promise one client more than all of it.
func sitesDiskMB() int {
	for _, dir := range []string{"/var/www", "/"} {
		var st syscall.Statfs_t
		if syscall.Statfs(dir, &st) == nil && st.Blocks > 0 {
			return int(st.Blocks * uint64(st.Bsize) >> 20)
		}
	}
	return 0
}

func (s *Server) handleHostingPlanSave(w http.ResponseWriter, r *http.Request) {
	s.saveHostingPlan(w, r, false)
}

func (s *Server) clusterResellerPlan(w http.ResponseWriter, r *http.Request) {
	s.saveHostingPlan(w, r, true)
}

func (s *Server) saveHostingPlan(w http.ResponseWriter, r *http.Request, wholesale bool) {
	var p HostingPlan
	if !readJSON(w, r, &p) {
		return
	}
	if userFrom(r).ClusterID != 0 {
		id := r.PathValue("id")
		var allowed bool
		if p.Reseller != wholesale || wholesale && !s.proEnabled() || id != "" && (s.db.QueryRow("SELECT shop IS NULL AND reseller=? FROM hosting_plans WHERE id=?", wholesale, id).Scan(&allowed) != nil || !allowed) {
			apiError(w, 403, "invalid_plan")
			return
		}
	}
	if id := r.PathValue("id"); id != "" && s.clusterKept(id) {
		apiError(w, 409, "plan_cluster")
		return
	}
	if status, code, arg := s.checkPlan(&p, r.PathValue("id"), true); status != 0 {
		apiError(w, status, code, arg...)
		return
	}
	u := userFrom(r)
	var err error
	if v := r.PathValue("id"); v != "" {
		p.ID, _ = strconv.ParseInt(v, 10, 64)
		var res sql.Result
		res, err = s.db.Exec(`UPDATE hosting_plans SET name=?, sites=?, databases=?, ftp=?, mail_domains=?, mailboxes=?, dns_zones=?, cron=?, disk_mb=?,
			php_memory_mb=?, php_workers=?, php_time=?, upload_mb=?, cpu_percent=?, memory_mb=?, price=?, public=?, description=?, ssh=?, ai=?, wordpress=?, analytics=?, speed=?, diskanalyzer=?, cloudflare=?, docker_apps=?, docker_memory_mb=?, traffic_gb=?, clients=?, replay=?, dbdoctor=?, siteaudit=?, antispam=?, db_connections=?, db_seconds=? WHERE id=? AND shop IS NULL`,
			p.Name, p.Sites, p.Databases, p.FTP, p.MailDomains, p.Mailboxes, p.DNSZones, p.Cron, p.DiskMB,
			p.PHPMemoryMB, p.PHPWorkers, p.PHPTime, p.UploadMB, p.CPUPercent, p.MemoryMB, p.Price, p.Public, p.Description, p.SSH, *p.AI, *p.WordPress, *p.Analytics, *p.Speed, *p.DiskAnalyzer, *p.Cloudflare, *p.DockerApps, *p.DockerMemoryMB, *p.TrafficGB, p.Clients, *p.Replay, *p.DBDoctor, *p.SiteAudit, *p.Antispam, *p.DBConnections, *p.DBSeconds, p.ID)
		if err == nil {
			if n, _ := res.RowsAffected(); n == 0 {
				apiError(w, 404, "not_found")
				return
			}
		}
		s.audit(r, u, "plan.update", p.Name, err == nil, "")
	} else {
		var res sql.Result
		res, err = s.db.Exec(`INSERT INTO hosting_plans (name, sites, databases, ftp, mail_domains, mailboxes, dns_zones, cron, disk_mb,
			php_memory_mb, php_workers, php_time, upload_mb, cpu_percent, memory_mb, price, public, description, ssh, ai, wordpress, analytics, speed, diskanalyzer, cloudflare, docker_apps, docker_memory_mb, traffic_gb, reseller, clients, replay, dbdoctor, siteaudit, antispam, db_connections, db_seconds) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			p.Name, p.Sites, p.Databases, p.FTP, p.MailDomains, p.Mailboxes, p.DNSZones, p.Cron, p.DiskMB,
			p.PHPMemoryMB, p.PHPWorkers, p.PHPTime, p.UploadMB, p.CPUPercent, p.MemoryMB, p.Price, p.Public, p.Description, p.SSH, *p.AI, *p.WordPress, *p.Analytics, *p.Speed, *p.DiskAnalyzer, *p.Cloudflare, *p.DockerApps, *p.DockerMemoryMB, *p.TrafficGB, p.Reseller, p.Clients, *p.Replay, *p.DBDoctor, *p.SiteAudit, *p.Antispam, *p.DBConnections, *p.DBSeconds)
		if err == nil {
			p.ID, _ = res.LastInsertId()
		}
		s.audit(r, u, "plan.create", p.Name, err == nil, "")
	}
	if err != nil {
		apiError(w, 409, "plan_name_taken")
		return
	}
	go s.planChanged(context.WithoutCancel(r.Context()))
	if p.Reseller {
		s.syncResellerBills()
	}
	writeJSON(w, 200, map[string]int64{"id": p.ID})
}

// checkPlan validates a plan about to be saved under id ("" for a new one)
// and fills in what an older program left out from the plan as it is.
// diskCap: no more disk than this server has (a cluster's plan is the same
// on every server and may promise more than a small one).
func (s *Server) checkPlan(p *HostingPlan, id string, diskCap bool) (int, string, []string) {
	p.Name = strings.TrimSpace(p.Name)
	for _, v := range []int{p.Sites, p.Databases, p.FTP, p.MailDomains, p.Mailboxes, p.DNSZones, p.Cron} {
		if v < 0 || v > 100000 {
			return 400, "invalid_plan", nil
		}
	}
	if p.PHPMemoryMB < 0 || p.PHPMemoryMB > 16384 || p.PHPWorkers < 0 || p.PHPWorkers > 500 || p.PHPTime < 0 || p.PHPTime > 86400 || p.UploadMB < 0 || p.UploadMB > 10240 ||
		p.CPUPercent < 0 || p.CPUPercent > 100*1024 || p.MemoryMB < 0 || p.MemoryMB > 1<<24 || (p.MemoryMB > 0 && p.MemoryMB < 64) {
		return 400, "invalid_plan", nil
	}
	if p.Clients < 0 || p.Clients > 100000 {
		return 400, "invalid_plan", nil
	}
	// A reseller's plan is never sold to clients.
	if v := id; v != "" {
		_ = s.db.QueryRow(`SELECT reseller FROM hosting_plans WHERE id = ?`, v).Scan(&p.Reseller)
	}
	if p.Reseller {
		p.Public = false // priced for the reseller, never offered to clients
	}
	if p.SSH == "" { // a program that does not know the field
		p.SSH = defaultAccess
		if v := id; v != "" {
			_ = s.db.QueryRow(`SELECT ssh FROM hosting_plans WHERE id = ?`, v).Scan(&p.SSH)
		}
	}
	// Preserve module grants omitted by older clients.
	if p.Analytics == nil || p.Speed == nil || p.DiskAnalyzer == nil || p.Cloudflare == nil || p.WordPress == nil || p.AI == nil || p.Replay == nil || p.DBDoctor == nil || p.SiteAudit == nil || p.Antispam == nil {
		var analytics, speed, diskanalyzer, cloudflare, wordpress, ai, replay, dbdoctor, siteaudit, antispam bool
		if v := id; v != "" {
			err := s.db.QueryRow("SELECT analytics, speed, diskanalyzer, cloudflare, wordpress, ai, replay, dbdoctor, siteaudit, antispam FROM hosting_plans WHERE id=?", v).Scan(&analytics, &speed, &diskanalyzer, &cloudflare, &wordpress, &ai, &replay, &dbdoctor, &siteaudit, &antispam)
			if errors.Is(err, sql.ErrNoRows) {
				return 404, "not_found", nil
			}
			if err != nil {
				return 500, "internal", nil
			}
		}
		if p.Analytics == nil {
			p.Analytics = &analytics
		}
		if p.Speed == nil {
			p.Speed = &speed
		}
		if p.Cloudflare == nil {
			p.Cloudflare = &cloudflare
		}
		if p.DiskAnalyzer == nil {
			p.DiskAnalyzer = &diskanalyzer
		}
		if p.WordPress == nil {
			p.WordPress = &wordpress
		}
		if p.AI == nil {
			p.AI = &ai
		}
		if p.Replay == nil {
			p.Replay = &replay
		}
		if p.DBDoctor == nil {
			p.DBDoctor = &dbdoctor
		}
		if p.SiteAudit == nil {
			p.SiteAudit = &siteaudit
		}
		if p.Antispam == nil {
			p.Antispam = &antispam
		}
	}
	if p.TrafficGB == nil {
		var gb int
		if v := id; v != "" {
			if err := s.db.QueryRow(`SELECT traffic_gb FROM hosting_plans WHERE id = ?`, v).Scan(&gb); err != nil {
				return 404, "not_found", nil
			}
		}
		p.TrafficGB = &gb
	}
	if *p.TrafficGB < 0 || *p.TrafficGB > 1<<20 {
		return 400, "invalid_plan", nil
	}
	if p.DBConnections == nil || p.DBSeconds == nil {
		var conns, seconds int
		if v := id; v != "" {
			if err := s.db.QueryRow(`SELECT db_connections, db_seconds FROM hosting_plans WHERE id = ?`, v).Scan(&conns, &seconds); err != nil {
				return 404, "not_found", nil
			}
		}
		if p.DBConnections == nil {
			p.DBConnections = &conns
		}
		if p.DBSeconds == nil {
			p.DBSeconds = &seconds
		}
	}
	if !planLimitOK("db_connections", *p.DBConnections) || !planLimitOK("db_seconds", *p.DBSeconds) {
		return 400, "invalid_plan", nil
	}
	if p.DockerApps == nil || p.DockerMemoryMB == nil {
		var apps, memory int
		if v := id; v != "" {
			if err := s.db.QueryRow(`SELECT docker_apps, docker_memory_mb FROM hosting_plans WHERE id = ?`, v).Scan(&apps, &memory); err != nil {
				return 404, "not_found", nil
			}
		}
		if p.DockerApps == nil {
			p.DockerApps = &apps
		}
		if p.DockerMemoryMB == nil {
			p.DockerMemoryMB = &memory
		}
	}
	if *p.DockerApps < 0 || *p.DockerApps > 100 || *p.DockerMemoryMB < 0 || *p.DockerMemoryMB > 1<<24 {
		return 400, "invalid_plan", nil
	}
	if !validAccess(p.SSH) {
		return 400, "invalid_plan", nil
	}
	p.Description = strings.TrimSpace(strings.ReplaceAll(p.Description, "\r\n", "\n"))
	if len(p.Description) > 1000 {
		return 400, "invalid_plan", nil
	}
	if p.Name == "" || len(p.Name) > 60 || p.DiskMB < 0 || p.DiskMB > 100<<20 || p.Price < 0 || p.Price > 1e9 {
		return 400, "invalid_plan", nil
	}
	// Not more disk than the server has; a plan already above it (moved
	// from a bigger server) may keep its value while other fields change.
	if max := sitesDiskMB(); diskCap && max > 0 && p.DiskMB > max {
		var was int
		if v := id; v != "" {
			_ = s.db.QueryRow(`SELECT disk_mb FROM hosting_plans WHERE id = ?`, v).Scan(&was)
		}
		if p.DiskMB != was {
			return 400, "plan_disk_too_big", []string{fmt.Sprintf("%.1f", float64(max)/1024)}
		}
	}
	return 0, "", nil
}

// clusterKept: the plan with this id is kept by a cluster controller.
func (s *Server) clusterKept(id any) bool {
	var kept bool
	return s.db.QueryRow("SELECT cluster IS NOT NULL FROM hosting_plans WHERE id=?", id).Scan(&kept) == nil && kept
}

func (s *Server) handleHostingPlanDelete(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var name string
	if s.db.QueryRow(`SELECT name FROM hosting_plans WHERE id = ?`, id).Scan(&name) != nil {
		apiError(w, 404, "not_found")
		return
	}
	if s.clusterKept(id) {
		apiError(w, 409, "plan_cluster")
		return
	}
	var used bool
	if s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM billing_shops WHERE template = ? AND removed = 0)`, id).Scan(&used) == nil && used {
		apiError(w, 409, "plan_has_resellers")
		return
	}
	// One statement: the foreign key (ON DELETE SET NULL) frees the users.
	res, err := s.db.Exec(`DELETE FROM hosting_plans WHERE id = ? AND shop IS NULL`, id)
	if err != nil {
		s.audit(r, userFrom(r), "plan.delete", name, false, err.Error())
		apiError(w, 500, "internal")
		return
	}
	if n, _ := res.RowsAffected(); n != 1 {
		apiError(w, 404, "not_found")
		return
	}
	s.audit(r, userFrom(r), "plan.delete", name, true, "")
	go s.planChanged(context.WithoutCancel(r.Context()))
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// handleMyUsage: the signed-in user's plan and what is used of it.
func (s *Server) handleMyUsage(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	writeJSON(w, 200, map[string]any{"plan": s.userPlan(u.ID), "usage": s.usage(u.ID)})
}

// ---- disk use and filesystem quotas ----

func (s *Server) quotaStatus(ctx context.Context) agent.QuotaStatus {
	var st agent.QuotaStatus
	_ = s.agent.Call(ctx, "quota.status", nil, &st)
	return st
}

// measureDisk updates disk_bytes of every owner and mail domain.
func (s *Server) measureDisk(ctx context.Context) {
	var p agent.DiskUsageParams
	// A long disk scan must not overwrite a newer file manager charge.
	before := make(map[string]int64)
	rows, err := s.db.Query(`SELECT name,disk_bytes FROM sysusers`)
	if err != nil {
		return
	}
	for rows.Next() {
		var n string
		var used int64
		if rows.Scan(&n, &used) == nil {
			before[n] = used
			p.Owners = append(p.Owners, n)
		}
	}
	rows.Close()
	rows, err = s.db.Query(`SELECT name FROM mail_domains`)
	if err == nil {
		for rows.Next() {
			var n string
			if rows.Scan(&n) == nil {
				p.MailDomains = append(p.MailDomains, n)
			}
		}
		rows.Close()
	}
	var res agent.DiskUsage
	if err := s.agent.CallTimeout(ctx, 30*time.Minute, "disk.usage", p, &res); err != nil {
		s.log.Warn("disk usage", "err", err)
		return
	}
	for n, b := range res.Owners {
		_, _ = s.db.Exec(`UPDATE sysusers SET disk_bytes = ? WHERE name = ? AND disk_bytes = ?`, b, n, before[n])
	}
	for n, b := range res.MailDomains {
		_, _ = s.db.Exec(`UPDATE mail_domains SET disk_bytes = ? WHERE name = ?`, b, n)
	}
}

// measureDocker updates disk_bytes of the clients' apps, copies included.
func (s *Server) measureDocker(ctx context.Context) {
	names, err := s.column(`SELECT name FROM docker_apps WHERE user_id IS NOT NULL`)
	if err != nil || len(names) == 0 {
		return
	}
	var res map[string]int64
	if err := s.agent.CallTimeout(ctx, 30*time.Minute, "docker.disk", names, &res); err != nil {
		s.log.Warn("disk use of Docker apps", "err", err)
		return
	}
	for n, b := range res {
		_, _ = s.db.Exec(`UPDATE docker_apps SET disk_bytes = ? WHERE name = ?`, b, n)
	}
}

// applyQuotas sets each owner's CPU and memory limits, and its filesystem
// quota when the filesystem has quotas turned on, from its user's plan.
// Several owners of one user each get the whole limit; the panel's own disk
// check counts them together.
func (s *Server) applyQuotas(ctx context.Context) {
	// One pass at a time, each reading the limits once it runs: an older
	// pass cannot write its values after a newer one.
	s.quotaMu.Lock()
	defer s.quotaMu.Unlock()
	rows, err := s.db.Query(`SELECT o.name, COALESCE(p.disk_mb, 0), COALESCE(p.cpu_percent, 0), COALESCE(p.memory_mb, 0) FROM sysusers o
		LEFT JOIN users u ON u.id = o.panel_user_id LEFT JOIN hosting_plans p ON p.id = u.plan_id`)
	if err != nil {
		return
	}
	type q struct {
		owner        string
		mb, cpu, mem int
	}
	var list []q
	for rows.Next() {
		var x q
		if rows.Scan(&x.owner, &x.mb, &x.cpu, &x.mem) == nil {
			list = append(list, x)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		s.log.Warn("limits: read", "err", err)
		return
	}
	quotas := s.quotaStatus(ctx).Enabled
	for _, x := range list {
		if err := s.agent.Call(ctx, "limits.set", agent.LimitsParams{Owner: x.owner, CPUPercent: x.cpu, MemoryMB: x.mem}, nil); err != nil {
			s.log.Warn("limits", "owner", x.owner, "err", err)
		}
		if !quotas {
			continue
		}
		if err := s.agent.Call(ctx, "quota.set", agent.QuotaSetParams{Owner: x.owner, MB: x.mb}, nil); err != nil {
			s.log.Warn("quota", "owner", x.owner, "err", err)
		}
	}
	s.applyDBLimits(ctx)
}

// applyDBLimits sets what each database user may take, from the plan of the
// user its database belongs to.
func (s *Server) applyDBLimits(ctx context.Context) {
	s.dbLimitMu.Lock()
	defer s.dbLimitMu.Unlock()
	rows, err := s.db.Query(`SELECT x.engine, x.name, MAX(COALESCE(p.db_connections, 0)), MAX(COALESCE(p.db_seconds, 0))
		FROM db_users x JOIN databases d ON d.id = x.database_id
		LEFT JOIN users u ON u.id = d.user_id LEFT JOIN hosting_plans p ON p.id = u.plan_id GROUP BY x.engine, x.name`)
	if err != nil {
		s.log.Warn("database limits: read", "err", err)
		return
	}
	var in agent.DBLimitsParams
	for rows.Next() {
		var l agent.DBLimit
		if rows.Scan(&l.Engine, &l.User, &l.Connections, &l.Seconds) == nil && agent.ValidDBUser(l.User) {
			in.Limits = append(in.Limits, l)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil || len(in.Limits) == 0 {
		return
	}
	if err := s.agent.CallTimeout(ctx, 2*time.Minute, "db.limits", in, nil); err != nil {
		s.log.Warn("database limits", "err", err)
	}
}

// ownerLimits applies one owner's CPU and memory limits, as soon as the
// owner exists.
func (s *Server) ownerLimits(ctx context.Context, owner string) {
	s.quotaMu.Lock()
	defer s.quotaMu.Unlock()
	var mb, cpu, mem int
	// A failed read must not send zeros: to the agent they lift the limits.
	if err := s.db.QueryRow(`SELECT COALESCE(p.disk_mb, 0), COALESCE(p.cpu_percent, 0), COALESCE(p.memory_mb, 0) FROM sysusers o
		LEFT JOIN users u ON u.id = o.panel_user_id LEFT JOIN hosting_plans p ON p.id = u.plan_id WHERE o.name = ?`, owner).Scan(&mb, &cpu, &mem); err != nil {
		s.log.Warn("limits: read", "owner", owner, "err", err)
		return
	}
	if err := s.agent.Call(ctx, "limits.set", agent.LimitsParams{Owner: owner, CPUPercent: cpu, MemoryMB: mem}, nil); err != nil {
		s.log.Warn("limits", "owner", owner, "err", err)
	}
	// The disk quota too, not only at the next half-hourly pass.
	if s.quotaStatus(ctx).Enabled {
		if err := s.agent.Call(ctx, "quota.set", agent.QuotaSetParams{Owner: owner, MB: mb}, nil); err != nil {
			s.log.Warn("quota", "owner", owner, "err", err)
		}
	}
}

// diskWatcher measures disk use every half hour.
func (s *Server) diskWatcher(ctx context.Context) {
	t := time.NewTimer(2 * time.Minute)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		s.measureDisk(ctx)
		s.measureDBs(ctx)
		s.measureDocker(ctx)
		s.applyQuotas(ctx)
		t.Reset(30 * time.Minute)
	}
}

// ---- PHP caps ----

// Default caps for sites of users who are not administrators: one site
// cannot take the server's memory (memory × processes) or hold workers for
// long, whatever its owner sets.
const (
	capMemoryMB = 512
	capWorkers  = 10
	capTime     = 300
	capUploadMB = 256
)

type phpCaps struct{ MemoryMB, Workers, Time, UploadMB int }

func (s *Server) phpCaps(u *User) *phpCaps {
	if u.IsAdmin() {
		return nil
	}
	c := &phpCaps{capMemoryMB, capWorkers, capTime, capUploadMB}
	if p := s.userPlan(u.ID); p != nil {
		for _, x := range []struct {
			dst *int
			v   int
		}{{&c.MemoryMB, p.PHPMemoryMB}, {&c.Workers, p.PHPWorkers}, {&c.Time, p.PHPTime}, {&c.UploadMB, p.UploadMB}} {
			if x.v > 0 {
				*x.dst = x.v
			}
		}
	}
	return c
}

// iniMB reads a php.ini size (128M, 1G, 512K, bytes; -1 is no limit).
func iniMB(v string) (int, bool) {
	v = strings.TrimSpace(strings.ToUpper(v))
	if v == "" {
		return 0, true
	}
	if v == "-1" {
		return 1 << 30, true
	}
	mul := 1.0 / (1 << 20)
	switch v[len(v)-1] {
	case 'K':
		mul, v = 1.0/1024, v[:len(v)-1]
	case 'M':
		mul, v = 1, v[:len(v)-1]
	case 'G':
		mul, v = 1024, v[:len(v)-1]
	}
	n, err := strconv.ParseFloat(v, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	return int(n*mul + 0.999), true
}

// checkPHPCaps refuses PHP settings past the user's caps. Values that did
// not change are let through, so an administrator's settings stay.
func (s *Server) checkPHPCaps(u *User, old, x *Site) error {
	c := s.phpCaps(u)
	if c == nil {
		return nil
	}
	over := func(name string, v, was, max int) error {
		if v > max && v != was {
			return fmt.Errorf("%s ≤ %d", name, max)
		}
		return nil
	}
	mem, _ := iniMB(x.MemoryLimit)
	up, _ := iniMB(x.UploadMax)
	post, _ := iniMB(x.PHP.Ini["post_max_size"])
	var omem, oup, opost, ochildren, otime, obody int
	if old != nil {
		omem, _ = iniMB(old.MemoryLimit)
		oup, _ = iniMB(old.UploadMax)
		opost, _ = iniMB(old.PHP.Ini["post_max_size"])
		ochildren, otime, obody = old.MaxChildren, old.MaxExecTime, old.MaxBodyMB
	}
	for _, e := range []error{
		over("memory_limit (MB)", mem, omem, c.MemoryMB),
		over("max_children", x.MaxChildren, ochildren, c.Workers),
		over("max_execution_time", x.MaxExecTime, otime, c.Time),
		over("upload_max_filesize (MB)", up, oup, c.UploadMB),
		over("post_max_size (MB)", post, opost, c.UploadMB),
		over("client_max_body_size (MB)", x.MaxBodyMB, obody, c.UploadMB),
	} {
		if e != nil {
			return e
		}
	}
	for _, k := range []string{"max_input_time"} {
		if v, ok := x.PHP.Ini[k]; ok && (old == nil || old.PHP.Ini[k] != v) {
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err != nil || n < -1 || n > c.Time || n == -1 {
				return fmt.Errorf("%s ≤ %d", k, c.Time)
			}
		}
	}
	return nil
}
