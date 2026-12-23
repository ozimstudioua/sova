package panel

import (
	"net/http"
	"syscall"
	"time"

	"sova/internal/buildinfo"
	"sova/internal/sysinfo"
)

// Only a dedicated key may enter here. Ordinary API tokens retain their
// existing restrictions (including /api/update), as do browser sessions.
func (s *Server) clusterRoutes(admin func(string, http.HandlerFunc)) {
	route := func(pattern string, h http.HandlerFunc) {
		admin(pattern, func(w http.ResponseWriter, r *http.Request) {
			if userFrom(r).ClusterID == 0 || s.cfg.InsecureHTTP {
				apiError(w, 403, "token_forbidden")
				return
			}
			h(w, r)
		})
	}
	route("GET /api/cluster/status", s.clusterStatus)
	route("GET /api/cluster/sites", s.clusterSites)
	route("GET /api/cluster/backups", s.clusterBackups)
	route("POST /api/cluster/backups/{id}", s.handlePlanRun)
	route("POST /api/cluster/storage", s.handleStorageSave)
	route("POST /api/cluster/clients", s.handleUserCreate)
	route("GET /api/cluster/clients", s.clusterClients)
	route("POST /api/cluster/clients/{id}", s.handleUserUpdate)
	route("POST /api/cluster/plans", s.handleHostingPlanSave)
	route("POST /api/cluster/plans/{id}", s.handleHostingPlanSave)
	route("GET /api/cluster/billing", s.clusterBilling)
	route("GET /api/cluster/billing-profile", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, profileFor(s.billing(), s.proEnabled(), 0, s.payOnline()))
	})
	route("POST /api/cluster/billing-profile", s.clusterBillingProfile)
	route("POST /api/cluster/reseller-plans", s.clusterResellerPlan)
	route("POST /api/cluster/reseller-plans/{id}", s.clusterResellerPlan)
	route("POST /api/cluster/shop/{id}", s.clusterShop)
	route("POST /api/cluster/shop-plan/{id}", s.clusterShopPlan)
	route("POST /api/cluster/invoice/{id}", s.handleBillingInvoice)
	route("POST /api/cluster/send-invoice/{id}", s.handleInvoiceSend)
	route("POST /api/cluster/paid/{id}", s.handleInvoicePaid)
	route("POST /api/cluster/mail", s.handleMailDomainCreate)
	route("POST /api/cluster/dns", s.handleZoneCreate)
	route("POST /api/cluster/db", s.handleDBCreate)
	route("POST /api/cluster/export", s.clusterExport)
	route("POST /api/cluster/import", s.clusterImport)
	route("POST /api/cluster/catalog", s.clusterCatalog)
	route("POST /api/cluster/pay-methods", s.clusterPayMethods)
	route("POST /api/cluster/extend/{id}", s.handleBillingExtend)
	route("POST /api/cluster/remind/{id}", s.handleBillingRemind)
	route("POST /api/cluster/reject/{id}", s.handleInvoiceReject)
	route("POST /api/cluster/cancel/{id}", s.handleInvoiceCancel)
	route("GET /api/cluster/modules", s.handleModules)
	route("POST /api/cluster/modules/check", s.handleModulesCheck)
	route("POST /api/cluster/modules/{name}", s.clusterModuleInstall)
	route("GET /api/cluster/update", s.handleUpdate)
	route("POST /api/cluster/update", func(w http.ResponseWriter, r *http.Request) {
		if s.busyTasks() != 0 {
			apiError(w, 409, "cluster_busy")
			return
		}
		s.handleUpdateStart(w, r)
	})
}

func (s *Server) clusterStatus(w http.ResponseWriter, r *http.Request) {
	var sites, clients, mail, zones, dbs int
	err := s.db.QueryRow(`SELECT
      (SELECT COUNT(*) FROM sites WHERE trashed=0 AND status!='deleting'),
      (SELECT COUNT(*) FROM users WHERE trashed=0 AND guest=0 AND role='user'),
      (SELECT COUNT(*) FROM mail_domains),
      (SELECT COUNT(*) FROM dns_zones WHERE status!='deleting'),
      (SELECT COUNT(*) FROM databases WHERE trashed=0)`).Scan(&sites, &clients, &mail, &zones, &dbs)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	info := sysinfo.Collect()
	// Stat the hosting volume directly, including bind mounts and containers.
	var disk sysinfo.Disk
	for _, dir := range []string{"/var/www", "/var", "/"} {
		var st syscall.Statfs_t
		if syscall.Statfs(dir, &st) == nil && st.Blocks > 0 {
			disk.Used = (st.Blocks - st.Bfree) * uint64(st.Bsize)
			disk.Free = st.Bavail * uint64(st.Bsize)
			break
		}
	}
	pro := s.proEnabled()
	var resellerPlans []*HostingPlan
	if pro {
		resellerPlans = s.resellerPlans()
	}
	m, ok := s.metrics.Latest()
	writeJSON(w, 200, map[string]any{"panel": s.panelID(), "version": buildinfo.Version, "host": info.Hostname,
		"cores": info.Cores, "cpu": m.CPU, "ram": m.MemUsed, "memory": m.MemTotal, "used": disk.Used, "disk": disk.Used + disk.Free,
		"fresh": ok && time.Since(time.Unix(m.TS, 0)) < time.Minute, "busy": s.busyTasks(),
		"billing_pro": pro, "reseller_plans": resellerPlans, "sites": sites, "clients": clients, "client_settings": true, "catalog": true, "diagnostics": true, "antispam": true, "modules": s.clusterModuleState(), "mail": mail, "dns": zones, "db": dbs, "plans": s.hostingPlans(), "currency": s.billing().Currency})
}

func (s *Server) clusterSites(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.Query(`SELECT s.domain,s.mode,s.status,(SELECT count(*) FROM databases d WHERE d.site_id=s.id AND d.trashed=0)
        FROM sites s WHERE s.trashed=0 AND s.status!='deleting' AND s.staging_of IS NULL ORDER BY s.domain`)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	defer rows.Close()
	type site struct {
		Domain string `json:"domain"`
		Mode   string `json:"mode"`
		Status string `json:"status"`
		DBs    int    `json:"dbs"`
	}
	sites := []site{}
	for rows.Next() {
		var x site
		if rows.Scan(&x.Domain, &x.Mode, &x.Status, &x.DBs) != nil {
			apiError(w, 500, "internal")
			return
		}
		sites = append(sites, x)
	}
	if rows.Err() != nil {
		apiError(w, 500, "internal")
		return
	}
	rows.Close()
	// Do not return the import key, manifest or generated credentials.
	history := []map[string]any{}
	moves, err := s.db.Query(`SELECT id,json_extract(items,'$[0].key'),status,created_at FROM migrations
        WHERE token LIKE 'sc.%' ORDER BY id DESC LIMIT 30`)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	defer moves.Close()
	for moves.Next() {
		var id, at int64
		var domain, status string
		if moves.Scan(&id, &domain, &status, &at) == nil {
			history = append(history, map[string]any{"id": id, "domain": domain, "status": status, "at": at})
		}
	}
	writeJSON(w, 200, map[string]any{"sites": sites, "moves": history})
}

func (s *Server) clusterBackups(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.Query(`SELECT st.name,st.type,coalesce(p.id,0),coalesce(p.name,''),coalesce(p.last_run_at,0),
        coalesce((SELECT status FROM backups b WHERE b.plan_id=p.id ORDER BY b.id DESC LIMIT 1),'')
        FROM backup_storages st LEFT JOIN backup_plans p ON p.storage_id=st.id AND p.user_id IS NULL
        WHERE st.user_id IS NULL ORDER BY st.name,p.name`)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	defer rows.Close()
	list := []map[string]any{}
	for rows.Next() {
		var storage, kind, plan, status string
		var id, at int64
		if rows.Scan(&storage, &kind, &id, &plan, &at, &status) != nil {
			apiError(w, 500, "internal")
			return
		}
		list = append(list, map[string]any{"storage": storage, "type": kind, "id": id, "name": plan, "at": at, "status": status})
	}
	if rows.Err() != nil {
		apiError(w, 500, "internal")
		return
	}
	writeJSON(w, 200, list)
}
