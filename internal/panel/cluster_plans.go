package panel

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"sova/internal/agent"
)

// Plans of a SOVA Cluster: the controller keeps the catalogue and sends it
// here. Only plans carrying a cluster key are ever touched; this server's own
// plans stay as they are unless the controller names one to take over (adopt).
// Nothing is removed unless the controller names its key in remove.

var clusterKeyPattern = regexp.MustCompile(`^[a-z0-9]{16,32}$`)

type clusterPlanIn struct {
	HostingPlan
	Key   string `json:"key"`
	Adopt int64  `json:"adopt,omitempty"` // this server's own plan to take over
}

func (s *Server) clusterCatalog(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Plans  []clusterPlanIn `json:"plans"`
		Remove []string        `json:"remove"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if len(in.Plans) > 500 || len(in.Remove) > 5000 {
		apiError(w, 400, "invalid_plan")
		return
	}
	// The whole request first: nothing is saved of a wrong one.
	for _, x := range in.Plans {
		if !clusterKeyPattern.MatchString(x.Key) {
			apiError(w, 400, "invalid_plan")
			return
		}
	}
	results := map[string]string{}
	changed := false
	for _, x := range in.Plans {
		code := s.clusterPlanSave(x)
		if code == "" || code == "same" {
			changed = changed || code == ""
			code = "ok"
		}
		results[x.Key] = code
	}
	removed := map[string]string{}
	for _, key := range in.Remove {
		if !clusterKeyPattern.MatchString(key) {
			continue
		}
		var id int64
		var users int
		if s.db.QueryRow(`SELECT id,(SELECT count(*) FROM users WHERE plan_id=hosting_plans.id)+
			(SELECT count(*) FROM billing_shops WHERE template=hosting_plans.id AND removed=0) FROM hosting_plans WHERE cluster=?`, key).Scan(&id, &users) != nil {
			continue
		}
		// A plan someone has stays here as this server's own.
		q, state := "DELETE FROM hosting_plans WHERE id=? AND cluster IS NOT NULL", "deleted"
		if users > 0 {
			q, state = "UPDATE hosting_plans SET cluster=NULL WHERE id=?", "kept"
		}
		if _, err := s.db.Exec(q, id); err == nil {
			removed[key], changed = state, true
		}
	}
	if changed {
		go s.planChanged(context.WithoutCancel(r.Context()))
		s.audit(r, userFrom(r), "cluster.plans", "", true, strconv.Itoa(len(in.Plans))+" / -"+strconv.Itoa(len(removed)))
	}
	writeJSON(w, 200, map[string]any{"results": results, "removed": removed})
}

// clusterPlanSave writes one plan of the catalogue: "" when it changed,
// "same" when it was already so, otherwise an error code.
func (s *Server) clusterPlanSave(x clusterPlanIn) string {
	p := x.HostingPlan
	p.Reseller, p.Clients = false, 0
	if p.Analytics == nil || p.Speed == nil || p.DiskAnalyzer == nil || p.Cloudflare == nil || p.WordPress == nil || p.AI == nil || p.Replay == nil ||
		p.DockerApps == nil || p.DockerMemoryMB == nil || p.TrafficGB == nil || p.SSH == "" {
		return "invalid_plan" // the controller always sends every field
	}
	var id int64
	err := s.db.QueryRow("SELECT id FROM hosting_plans WHERE cluster=?", x.Key).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) && x.Adopt > 0 {
		err = s.db.QueryRow("SELECT id FROM hosting_plans WHERE id=? AND cluster IS NULL AND shop IS NULL AND reseller=0", x.Adopt).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return "cluster_adopt"
		}
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "internal"
	}
	ref := ""
	if id > 0 {
		ref = strconv.FormatInt(id, 10)
	}
	if status, code, _ := s.checkPlan(&p, ref, false); status != 0 {
		return code
	}
	if id > 0 {
		if was, err := scanHostingPlan(s.db.QueryRow("SELECT "+planLimitCols+"WHERE id=?", id)); err == nil {
			p.ID, p.Users, p.Cluster = was.ID, was.Users, x.Key
			if samePlan(*was, p) {
				return "same"
			}
		}
		_, err = s.db.Exec(`UPDATE hosting_plans SET name=?, sites=?, databases=?, ftp=?, mail_domains=?, mailboxes=?, dns_zones=?, cron=?, disk_mb=?,
			php_memory_mb=?, php_workers=?, php_time=?, upload_mb=?, cpu_percent=?, memory_mb=?, price=?, public=?, description=?, ssh=?, ai=?, wordpress=?, analytics=?, speed=?, diskanalyzer=?, cloudflare=?, docker_apps=?, docker_memory_mb=?, traffic_gb=?, replay=?, dbdoctor=?, siteaudit=?, antispam=?, db_connections=?, db_seconds=?, cluster=? WHERE id=? AND shop IS NULL AND reseller=0`,
			p.Name, p.Sites, p.Databases, p.FTP, p.MailDomains, p.Mailboxes, p.DNSZones, p.Cron, p.DiskMB,
			p.PHPMemoryMB, p.PHPWorkers, p.PHPTime, p.UploadMB, p.CPUPercent, p.MemoryMB, p.Price, p.Public, p.Description, p.SSH, *p.AI, *p.WordPress, *p.Analytics, *p.Speed, *p.DiskAnalyzer, *p.Cloudflare, *p.DockerApps, *p.DockerMemoryMB, *p.TrafficGB, *p.Replay, *p.DBDoctor, *p.SiteAudit, *p.Antispam, *p.DBConnections, *p.DBSeconds, x.Key, id)
	} else {
		_, err = s.db.Exec(`INSERT INTO hosting_plans (name, sites, databases, ftp, mail_domains, mailboxes, dns_zones, cron, disk_mb,
			php_memory_mb, php_workers, php_time, upload_mb, cpu_percent, memory_mb, price, public, description, ssh, ai, wordpress, analytics, speed, diskanalyzer, cloudflare, docker_apps, docker_memory_mb, traffic_gb, replay, dbdoctor, siteaudit, antispam, db_connections, db_seconds, cluster) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			p.Name, p.Sites, p.Databases, p.FTP, p.MailDomains, p.Mailboxes, p.DNSZones, p.Cron, p.DiskMB,
			p.PHPMemoryMB, p.PHPWorkers, p.PHPTime, p.UploadMB, p.CPUPercent, p.MemoryMB, p.Price, p.Public, p.Description, p.SSH, *p.AI, *p.WordPress, *p.Analytics, *p.Speed, *p.DiskAnalyzer, *p.Cloudflare, *p.DockerApps, *p.DockerMemoryMB, *p.TrafficGB, *p.Replay, *p.DBDoctor, *p.SiteAudit, *p.Antispam, *p.DBConnections, *p.DBSeconds, x.Key)
	}
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return "plan_name_taken" // a plan of this server has the name
		}
		return "internal"
	}
	return ""
}

func samePlan(a, b HostingPlan) bool {
	eq := func(x, y *bool) bool { return x != nil && y != nil && *x == *y }
	eqi := func(x, y *int) bool { return x != nil && y != nil && *x == *y }
	return a.Name == b.Name && a.Sites == b.Sites && a.Databases == b.Databases && a.FTP == b.FTP && a.MailDomains == b.MailDomains &&
		a.Mailboxes == b.Mailboxes && a.DNSZones == b.DNSZones && a.Cron == b.Cron && a.DiskMB == b.DiskMB && a.PHPMemoryMB == b.PHPMemoryMB &&
		a.PHPWorkers == b.PHPWorkers && a.PHPTime == b.PHPTime && a.UploadMB == b.UploadMB && a.CPUPercent == b.CPUPercent && a.MemoryMB == b.MemoryMB &&
		a.Price == b.Price && a.Public == b.Public && a.Description == b.Description && a.SSH == b.SSH && a.Cluster == b.Cluster &&
		eq(a.AI, b.AI) && eq(a.WordPress, b.WordPress) && eq(a.Analytics, b.Analytics) && eq(a.Speed, b.Speed) && eq(a.DiskAnalyzer, b.DiskAnalyzer) &&
		eq(a.Cloudflare, b.Cloudflare) && eq(a.Replay, b.Replay) && eq(a.DBDoctor, b.DBDoctor) && eq(a.SiteAudit, b.SiteAudit) && eq(a.Antispam, b.Antispam) && eqi(a.DockerApps, b.DockerApps) && eqi(a.DockerMemoryMB, b.DockerMemoryMB) && eqi(a.TrafficGB, b.TrafficGB) &&
		eqi(a.DBConnections, b.DBConnections) && eqi(a.DBSeconds, b.DBSeconds)
}

// handlePlanUnlink makes a cluster's plan this server's own again, for a
// controller that is gone. The controller then sees the plan missing here.
func (s *Server) handlePlanUnlink(w http.ResponseWriter, r *http.Request) {
	res, err := s.db.Exec("UPDATE hosting_plans SET cluster=NULL WHERE id=? AND cluster IS NOT NULL", r.PathValue("id"))
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	if n, _ := res.RowsAffected(); n != 1 {
		apiError(w, 404, "not_found")
		return
	}
	s.audit(r, userFrom(r), "plan.unlink", r.PathValue("id"), true, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// clusterModules: which paid modules are in place here and may work.
func (s *Server) clusterModuleState() map[string]map[string]any {
	l, _ := s.license()
	now := time.Now()
	out := map[string]map[string]any{}
	for name, m := range installedModules() {
		if !agent.LocalModule(name) {
			out[name] = map[string]any{"version": m.Version, "licensed": l.allows(name, now)}
		}
	}
	for name := range l.Modules {
		if _, ok := out[name]; !ok && !agent.LocalModule(name) {
			out[name] = map[string]any{"version": "", "licensed": l.allows(name, now)}
		}
	}
	return out
}

// A controller installs or updates a module here; it never removes one, and
// the Cluster module itself belongs on the controller only.
func (s *Server) clusterModuleInstall(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("name") == "cluster" {
		apiError(w, 403, "forbidden")
		return
	}
	s.handleModule(w, r)
}
