// Package panel is the unprivileged web panel: JSON API plus the embedded UI.
package panel

import (
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"path/filepath"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"sova/internal/agent"
	"sova/internal/auth"
	"sova/internal/buildinfo"
	"sova/internal/metrics"
	"sova/internal/store"
	"sova/internal/web"
)

// Config is read from the environment (see cmd/sova).
type Config struct {
	Listen       string // e.g. ":8888"
	AppsListen   string // phpMyAdmin and webmail; the panel's port + 1 by default
	DataDir      string // /var/lib/sova
	AgentSocket  string
	TLSCert      string // optional; a self-signed pair is generated otherwise
	TLSKey       string
	InsecureHTTP bool // development only: serve plain HTTP, non-Secure cookies

	ACMEDirectory string   // certificate authority, Let's Encrypt by default
	ACMECAFile    string   // extra root CA for a test CA's directory (Pebble)
	DNSResolvers  []string // host:port used to check DNS-01 TXT records
}

// Server is the running panel.
type Server struct {
	dockerHealth dockerHealth
	mailHealth   mailHealth
	wakeTLS      chan struct{}
	ftpApplied   [32]byte // what the FTP server was last given; under ftpMu
	fileSpaceMu  sync.Mutex
	fileReserved map[int64]int64
	quotaMu      sync.Mutex // one pass of plan limits at a time
	dbLimitMu    sync.Mutex // one pass over the database users at a time
	cfg          Config
	db           *store.DB
	agent        *agent.Client
	metrics      *metrics.Collector
	log          *slog.Logger

	ipLimit     *auth.Limiter
	loginLimit  *auth.Limiter
	inviteLimit *auth.Limiter
	tokenLimit  *auth.Limiter
	exportLimit *auth.Limiter
	linked      linkedConns

	svcMu    sync.Mutex
	svcCache []agent.Service
	svcAt    time.Time
	svcErr   error // the last failure, while there is no list
	svcErrAt time.Time
	svcBusy  bool          // a refresh in the background is under way
	svcWait  chan struct{} // a first fetch others wait for

	stackMu   sync.Mutex
	stackInfo agent.StackInfo
	stackAt   time.Time

	tg      *telegram
	watchMu sync.Mutex // one file scan at a time
	setupMu sync.Mutex
	// dbUsersMu: whether a database user has other databases, and acting
	// on it, are one step.
	dbUsersMu      sync.Mutex
	remoteMu       sync.Mutex              // one change of the remote access at a time
	transfers      sync.Map                // database id -> conflict code during export or import admission
	trafficMu      sync.Mutex              // serialize log reads with owner changes
	remoteSwitchMu sync.Mutex              // serialize changes to the shared engine settings
	webpNow        atomic.Pointer[webpJob] // nil: no images are being converted
	quietMu        sync.Mutex
	// watchTold: the scan pass (by its start) each owner was last told about,
	// so a pass cut into parts by the file limit sends one message, not one
	// per part.
	watchTold map[int64]int64
	ctx       context.Context // the server's lifetime, for work started by requests

	wake       chan struct{} // nudges the task worker
	wakeBackup chan struct{} // nudges the backup lane
	wakeDeploy chan struct{} // nudges the deploy lane
	wakeDocker chan struct{} // nudges the lane of Docker apps
	wakeVirus  chan struct{} // of the checks for viruses
	virusMu    sync.Mutex
	wakeImport chan struct{} // nudges the lane of database imports
	wakeClient chan struct{} // nudges the lane of clients' own backups
	cloud      cloudPending
	wakeWatch  chan struct{} // runs the file watch now
	wakeTicket chan struct{} // talks to SOVA's support now

	mon siteMonitor
}

// New opens the database and wires the panel together.
func New(cfg Config, log *slog.Logger) (*Server, error) {
	db, err := store.Open(filepath.Join(cfg.DataDir, "panel.db"))
	if err != nil {
		return nil, err
	}
	return &Server{
		cfg:         cfg,
		db:          db,
		agent:       &agent.Client{Socket: cfg.AgentSocket},
		metrics:     &metrics.Collector{DB: db.DB, Log: log},
		log:         log,
		ipLimit:     auth.NewLimiter(20, 15*time.Minute),
		loginLimit:  auth.NewLimiter(8, 15*time.Minute),
		inviteLimit: auth.NewLimiter(20, 15*time.Minute),
		tokenLimit:  auth.NewLimiter(20, 15*time.Minute),
		exportLimit: auth.NewLimiter(20, 15*time.Minute),
		wakeTLS:     make(chan struct{}, 1),
		wake:        make(chan struct{}, 1),
		wakeBackup:  make(chan struct{}, 1),
		wakeDeploy:  make(chan struct{}, 1),
		wakeDocker:  make(chan struct{}, 1),
		wakeImport:  make(chan struct{}, 1),
		wakeVirus:   make(chan struct{}, 1),
		wakeClient:  make(chan struct{}, 1),
		wakeWatch:   make(chan struct{}, 1),
		wakeTicket:  make(chan struct{}, 1),
		mon:         siteMonitor{health: map[int64]*SiteHealth{}},
	}, nil
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	api := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.authed(guestGate(pattern, h))) }
	admin := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.authed(s.adminOnly(h))) }

	s.clusterRoutes(admin)
	mux.HandleFunc("POST /api/auth/login", s.handleLogin)
	mux.HandleFunc("POST /api/auth/totp", s.handleLoginTOTP)
	mux.HandleFunc("POST /api/auth/logout", s.handleLogout)
	mux.HandleFunc("GET /api/session", s.handleSession)
	mux.HandleFunc("POST /api/invite", s.handleInvite)
	mux.HandleFunc("POST /api/invite/accept", s.handleInviteAccept)
	api("GET /api/sites/{id}/access", s.handleShares)
	api("POST /api/sites/{id}/access", s.handleShareAdd)
	api("PATCH /api/sites/{id}/access/{aid}", s.handleShareUpdate)
	api("DELETE /api/sites/{id}/access/{aid}", s.handleShareDelete)
	mux.HandleFunc("GET /api/brand/logo", s.handleBrandLogo)
	mux.HandleFunc("GET /api/ready", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		defer cancel()
		var n int
		var reply string
		if s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_migrations").Scan(&n) != nil || n == 0 || s.agent.Call(ctx, "ping", nil, &reply) != nil || reply != "pong" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(buildinfo.Version))
	})
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, map[string]string{"status": "ok"}) })

	api("GET /api/system", s.handleSystem)
	api("GET /api/metrics", s.handleMetrics)

	api("PATCH /api/profile", s.handleProfileUpdate)
	api("POST /api/profile/password", noImpersonation(s.handleProfilePassword))
	api("POST /api/profile/totp/setup", noImpersonation(s.handleTOTPSetup))
	api("POST /api/profile/totp/enable", noImpersonation(s.handleTOTPEnable))
	api("POST /api/profile/totp/disable", noImpersonation(s.handleTOTPDisable))
	api("GET /api/profile/sessions", s.handleSessions)
	api("GET /api/profile/devices", s.handleTrustedDevices)
	api("DELETE /api/profile/devices/{id}", noImpersonation(s.handleTrustedDeviceRevoke))
	api("GET /api/profile/dashboard", s.handleDashboard)
	api("PUT /api/profile/dashboard", s.handleDashboardSave)
	api("PUT /api/profile/menu", s.handleMenuSave)
	api("GET /api/profile/telegram", s.handleMyTelegram)
	api("POST /api/profile/telegram/link", noImpersonation(s.handleMyTelegramLink))
	api("POST /api/profile/telegram/code", noImpersonation(s.handleMyTelegramCode))
	api("POST /api/profile/telegram/confirm", noImpersonation(s.handleMyTelegramConfirm))
	api("DELETE /api/profile/telegram", noImpersonation(s.handleMyTelegramUnlink))
	api("PUT /api/profile/telegram", noImpersonation(s.handleMyTelegramPrefs))
	api("POST /api/profile/telegram/test", s.handleMyTelegramTest)
	api("GET /api/profile/mail", s.handleMyMail)
	api("GET /api/profile/channels", s.handleMyChannels)
	api("PUT /api/profile/mail", s.handleMyMailSave)
	api("POST /api/profile/mail/test", s.handleMyMailTest)
	api("GET /api/search", s.handleSearch)
	api("GET /api/sites/{id}/git", s.handleSiteGit)
	api("PUT /api/sites/{id}/git", s.handleSiteGitSave)
	api("DELETE /api/sites/{id}/git", s.handleSiteGitDelete)
	api("POST /api/sites/{id}/git/deploy", s.handleSiteGitDeploy)
	api("POST /api/sites/{id}/git/key", s.handleSiteGitKey)
	mux.HandleFunc("POST /hooks/git/{id}/{secret}", s.handleGitHook)
	api("GET /api/virus", s.handleVirus)
	api("POST /api/virus/scan", s.handleVirusScan)
	api("POST /api/virus/cancel", s.handleVirusCancel)
	api("PUT /api/virus/hits/{id}", s.handleVirusHit)
	admin("PUT /api/virus/settings", s.handleVirusSettings)
	api("GET /api/watch", s.handleWatch)
	api("POST /api/watch/ack", s.handleWatchAck)
	api("PUT /api/watch/mine", s.handleWatchMine)
	admin("PUT /api/watch/settings", s.handleWatchSettings)
	admin("POST /api/watch/scan", s.handleWatchScan)
	admin("PUT /api/watch/owners/{id}", s.handleWatchOwner)
	admin("PUT /api/watch/system", s.handleWatchSystem)
	admin("GET /api/telegram", s.handleTelegramGet)
	admin("PUT /api/telegram", s.handleTelegramSave)
	admin("DELETE /api/telegram", s.handleTelegramDelete)
	api("DELETE /api/profile/sessions/{id}", noImpersonation(s.handleSessionRevoke))

	api("GET /api/audit", s.handleAudit)

	admin("GET /api/services", s.handleServices)
	admin("GET /api/system/swap", s.handleSwap)
	admin("GET /api/system/settings", s.handleSystemSettings)
	api("GET /api/setup", noImpersonation(s.handleSetup))
	api("PUT /api/setup", noImpersonation(s.handleSetupSave))
	admin("PUT /api/system/settings", s.handleSystemSet)
	admin("POST /api/system/reboot", noImpersonation(s.handleSystemReboot))
	admin("GET /api/system/updates", s.handleOSUpdates)
	admin("GET /api/monitor", s.handleMonitor)
	admin("GET /api/site-dns", s.handleSiteDNS)
	admin("PUT /api/monitor", s.handleMonitorSettings)
	admin("POST /api/system/updates/upgrade", s.handleOSUpgrade)
	admin("PUT /api/system/updates/auto", s.handleOSAuto)
	admin("GET /api/branding", s.handleBranding)
	admin("PUT /api/branding", s.handleBrandingSave)
	admin("GET /api/support-code", s.handleSupportCode)
	admin("PUT /api/support-code", s.handleSupportCodeSave)
	admin("GET /api/support", s.handleTickets)
	admin("GET /api/support/new", s.handleTicketForm)
	admin("POST /api/support", s.handleTicketCreate)
	admin("GET /api/support/{id}", s.handleTicket)
	admin("PATCH /api/support/{id}", s.handleTicketNotify)
	admin("POST /api/support/{id}/messages", s.handleTicketMessage)
	admin("POST /api/support/{id}/close", s.handleTicketClose)
	admin("GET /api/support/files/{id}", s.handleTicketFile)
	admin("GET /api/branding/letter", s.handleLetterPreview)
	admin("PUT /api/system/swap", s.handleSwapSet)
	admin("POST /api/services/{unit}/{action}", s.handleServiceAction)

	api("GET /api/sites", s.handleSites)
	api("POST /api/sites", s.handleSiteCreate)
	api("GET /api/sites/{id}", s.handleSite)
	api("PATCH /api/sites/{id}", s.handleSiteUpdate)
	api("DELETE /api/sites/{id}", s.handleSiteDelete)
	admin("POST /api/sites/{id}/transfer", s.handleSiteTransfer)
	api("PUT /api/sites/{id}/analytics", s.handleMeter)
	api("GET /api/sites/{id}/analytics", s.siteReport("analytics"))
	api("GET /api/sites/{id}/analytics/report", s.handleMonths)
	api("PUT /api/sites/{id}/analytics/report", s.handleReportMail)
	api("GET /api/sites/{id}/analytics/report/{month}", s.handleMonthPDF)
	api("GET /api/sites/{id}/replay", s.handleReplay)
	api("GET /api/sites/{id}/replay/pages", s.handleReplayScan)
	api("PUT /api/sites/{id}/replay", s.handleReplaySave)
	api("GET /api/sites/{id}/replay/player", s.replaySite("/ui/player.html"))
	api("GET /api/sites/{id}/replay/visits/{visit}", s.replaySite(""))
	api("DELETE /api/sites/{id}/replay/visits/{visit}", s.replaySite(""))
	api("DELETE /api/sites/{id}/replay/visits", s.replaySite(""))
	api("POST /api/sites/{id}/replay/analyze", noImpersonation(s.replaySite("")))
	api("GET /api/sites/{id}/shield", s.handleShield)
	api("PUT /api/sites/{id}/shield", s.handleShieldSave)
	api("DELETE /api/sites/{id}/shield/events", s.shieldSite)
	api("POST /api/sites/{id}/shield/events/{item}/allow", s.shieldSite)
	api("DELETE /api/sites/{id}/shield/excepts/{item}", s.shieldSite)
	api("GET /api/modules/replay/borrow", s.borrowKey("replay"))
	api("POST /api/modules/replay/borrow", noImpersonation(s.borrowKey("replay")))
	api("GET /api/sites/{id}/speed", s.siteReport("speed"))
	api("PUT /api/sites/{id}/speed", s.handleSpeed)
	api("POST /api/sites/{id}/speed/webp", s.handleWebPNow)
	api("GET /api/sites/{id}/speed/webp", s.handleWebPList)
	api("GET /api/sites/{id}/speed/test", s.handleSpeedTest)
	api("GET /api/modules/siteaudit/borrow", s.borrowKey("siteaudit"))
	api("POST /api/modules/siteaudit/borrow", noImpersonation(s.borrowKey("siteaudit")))
	api("POST /api/sites/{id}/audit/analyze", noImpersonation(s.handleAuditAnalyze))
	api("GET /api/sites/{id}/audit/fix", s.handleAuditFix)
	api("POST /api/sites/{id}/audit/fix", noImpersonation(s.handleAuditFix))
	api("DELETE /api/sites/{id}/audit/fix", noImpersonation(s.handleAuditFix))
	api("POST /api/sites/{id}/audit/fix/apply", noImpersonation(s.handleAuditFixApply))
	api("POST /api/sites/{id}/audit/fix/undo", noImpersonation(s.handleAuditFixUndo))
	api("POST /api/sites/{id}/audit/fix/transfer", noImpersonation(s.handleAuditFixTransfer))
	api("GET /api/sites/{id}/audit/fix/patch", s.handleAuditFixPatch)
	api("GET /api/sites/{id}/audit", s.handleSiteAudit)
	api("POST /api/sites/{id}/audit", s.handleSiteAudit)
	api("PUT /api/sites/{id}/audit", s.handleSiteAudit)
	api("GET /api/sites/{id}/traffic", s.handleSiteTraffic)
	api("GET /api/sites/{id}/log", s.handleSiteLog)
	api("GET /api/tasks", s.handleTasks)
	api("GET /api/now", s.handleNow)
	api("GET /api/certificates", s.handleCertificates)
	api("GET /api/dns", s.handleDNS)
	admin("POST /api/dns/install", s.handleDNSInstall)
	admin("PUT /api/dns/settings", s.handleDNSSettings)
	api("POST /api/dns/zones", s.handleZoneCreate)
	api("GET /api/dns/zones/{id}", s.handleZone)
	api("DELETE /api/dns/zones/{id}", s.handleZoneDelete)
	api("POST /api/dns/zones/{id}/records", s.handleRecordSave)
	api("PATCH /api/dns/zones/{id}/records/{rid}", s.handleRecordSave)
	api("DELETE /api/dns/zones/{id}/records/{rid}", s.handleRecordDelete)
	api("POST /api/dns/zones/{id}/import/preview", s.handleZoneImportPreview)
	api("POST /api/dns/zones/{id}/import", s.handleZoneImport)
	api("PUT /api/dns/zones/{id}/dnssec", s.handleZoneDNSSEC)
	api("GET /api/ftp", s.handleFTP)
	admin("GET /api/addons", s.handleAddons)
	admin("POST /api/addons/{key}", s.handleAddon)
	admin("DELETE /api/addons/{key}", s.handleAddon)
	api("POST /api/modules/cloudflare/sync", s.handleCloudflareSync)
	admin("GET /api/modules", s.handleModules)
	admin("POST /api/modules/check", s.handleModulesCheck)
	admin("POST /api/modules/{name}", s.handleModule)
	admin("DELETE /api/modules/{name}", s.handleModule)
	for _, m := range []string{"GET", "POST", "PUT", "DELETE"} {
		api(m+" /api/modules/{name}/app/{path...}", s.handleModuleApp)
	}
	api("GET /api/docker", s.docker(s.handleDocker))
	admin("POST /api/docker/install", s.docker(s.handleDockerInstall))
	api("GET /api/docker/stats", s.docker(s.handleDockerStats))
	admin("GET /api/docker/things", s.docker(s.handleDockerThings))
	admin("POST /api/docker/drop", s.docker(s.handleDockerDrop))
	api("POST /api/docker/apps", s.docker(s.handleDockerSave))
	api("GET /api/docker/apps/{name}", s.docker(s.handleDockerApp))
	api("PUT /api/docker/apps/{name}", s.docker(s.handleDockerSave))
	api("DELETE /api/docker/apps/{name}", s.docker(s.handleDockerRemove))
	api("POST /api/docker/apps/{name}/{action}", s.docker(s.handleDockerAppAction))
	api("DELETE /api/docker/apps/{name}/copies/{id}", s.docker(s.handleDockerCopyDrop))
	api("GET /api/docker/containers/{id}/logs", s.docker(s.handleDockerLogs))
	admin("POST /api/docker/containers/{id}/exec", s.docker(s.handleDockerExec))
	admin("POST /api/docker/containers/{id}/{action}", s.docker(s.handleDockerContainer))
	admin("GET /api/docker/logins", s.docker(s.handleDockerLogins))
	admin("PUT /api/docker/logins", s.docker(s.handleDockerLogin))
	admin("GET /api/plans", s.handleHostingPlans)
	admin("POST /api/plans", s.handleHostingPlanSave)
	admin("PUT /api/plans/{id}", s.handleHostingPlanSave)
	admin("DELETE /api/plans/{id}", s.handleHostingPlanDelete)
	admin("POST /api/plans/{id}/unlink", s.handlePlanUnlink)
	api("GET /api/usage", s.handleMyUsage)
	admin("POST /api/ftp/install", s.handleFTPInstall)
	api("POST /api/ftp/accounts", s.handleFTPSave)
	api("PATCH /api/ftp/accounts/{id}", s.handleFTPSave)
	api("DELETE /api/ftp/accounts/{id}", s.handleFTPDelete)
	api("GET /api/sites/{id}/ssl", s.handleSiteSSL)
	api("PATCH /api/sites/{id}/ssl", s.handleSSLOptions)
	api("DELETE /api/sites/{id}/ssl", s.handleSSLDelete)
	api("GET /api/sites/{id}/cms", s.handleCMSInfo)
	api("PUT /api/sites/{id}/auth", s.handleSiteAuth)
	api("PUT /api/sites/{id}/monitor", s.handleSiteMonitor)
	api("GET /api/sites/{id}/staging", s.handleStaging)
	api("POST /api/sites/{id}/staging", s.handleStagingCreate)
	api("POST /api/sites/{id}/staging/sync", s.handleStagingSync)
	api("POST /api/sites/{id}/staging/restore", s.handleStagingRestore)
	api("DELETE /api/sites/{id}/staging", s.handleStagingDelete)
	api("POST /api/sites/{id}/wordpress/scan", s.handleWordPress)
	api("POST /api/sites/{id}/wordpress/update", s.handleWordPressUpdate)
	api("POST /api/sites/{id}/cms", s.handleCMSInstall)
	api("POST /api/sites/{id}/ssl/letsencrypt", s.handleSSLLetsEncrypt)
	api("POST /api/sites/{id}/ssl/dns-continue", s.handleSSLDNSContinue)
	api("POST /api/sites/{id}/ssl/custom", s.handleSSLCustom)
	api("GET /api/databases", s.handleDatabases)
	admin("POST /api/databases/install", s.handleDBInstall)
	api("POST /api/databases", s.handleDBCreate)
	api("PATCH /api/databases/{id}", s.handleDBUpdate)
	api("DELETE /api/databases/{id}", s.handleDBDelete)
	admin("PUT /api/databases/remote", s.handleDBRemoteSwitch)
	api("POST /api/databases/{id}/remote", s.handleDBRemoteAdd)
	api("DELETE /api/databases/{id}/remote/{rid}", s.handleDBRemoteDelete)
	api("POST /api/databases/{id}/users", s.handleDBUserAdd)
	api("POST /api/databases/{id}/users/{uid}/password", s.handleDBUserPassword)
	api("DELETE /api/databases/{id}/users/{uid}", s.handleDBUserDelete)
	api("GET /api/databases/{id}/doctor", s.handleDBDoctor)
	api("POST /api/databases/{id}/doctor/tune", noImpersonation(s.handleDBDoctorTune))
	api("GET /api/databases/{id}/doctor/ai", s.handleDBDoctorAI)
	api("POST /api/databases/{id}/doctor/analyze", noImpersonation(s.handleDBDoctorAnalyze))
	api("POST /api/databases/{id}/doctor/apply", noImpersonation(s.handleDBDoctorApply))
	api("POST /api/databases/{id}/doctor/undo", noImpersonation(s.handleDBDoctorUndo))
	api("GET /api/modules/dbdoctor/borrow", s.borrowKey("dbdoctor"))
	api("POST /api/modules/dbdoctor/borrow", noImpersonation(s.borrowKey("dbdoctor")))
	api("GET /api/databases/{id}/export", s.handleDBExport)
	api("GET /api/databases/{id}/import", s.handleDBImportState)
	api("POST /api/databases/{id}/import", s.handleDBImportStart)
	api("DELETE /api/databases/{id}/import", s.handleDBImportCancel)
	api("POST /api/databases/{id}/import/upload", s.handleDBImportUpload)
	api("GET /api/databases/{id}/import/upload/{token}", s.handleDBImportReceived)
	api("PUT /api/databases/{id}/import/upload/{token}", s.handleDBImportChunk)
	api("GET /api/diskanalyzer", s.handleDiskAnalyzer)
	admin("GET /api/diskanalyzer/server", s.handleServerUsage)
	admin("GET /api/diskanalyzer/processes", s.handleProcesses)
	admin("GET /api/diskanalyzer/history", s.handleLoadHistory)
	admin("GET /api/diskanalyzer/processes/{pid}", s.handleProcessInfo)
	admin("POST /api/diskanalyzer/processes", s.handleProcessAction)
	api("GET /api/files", s.handleFileOwners)
	api("GET /api/files/{owner}/list", s.handleFileList)
	api("GET /api/files/{owner}/usage", s.handleFileUsage)
	api("GET /api/files/{owner}/read", s.handleFileRead)
	api("PUT /api/files/{owner}/write", s.handleFileWrite)
	api("POST /api/files/{owner}/op", s.handleFileOp)
	api("PUT /api/files/{owner}/upload", s.handleFileUpload)
	api("GET /api/files/{owner}/download", s.handleFileDownload)
	api("GET /api/owners/{owner}/access", s.handleAccess)
	api("PUT /api/owners/{owner}/access", s.handleAccessUpdate)
	api("GET /api/cron", s.handleCron)
	api("POST /api/cron", s.handleCronCreate)
	api("PATCH /api/cron/{id}", s.handleCronUpdate)
	api("DELETE /api/cron/{id}", s.handleCronDelete)
	api("POST /api/cron/{id}/run", s.handleCronRun)
	admin("GET /api/migrate", s.handleImports)
	admin("POST /api/migrate/export", s.handleExportCreate)
	admin("DELETE /api/migrate/export", s.handleExportRevoke)
	admin("POST /api/migrate/import", s.handleImportConnect)
	admin("POST /api/migrate/import/ssh", s.handleImportConnectSSH)
	admin("GET /api/migrate/import/ssh-key", s.handleMigrateSSHKey)
	admin("GET /api/migrate/import/{id}", s.handleImport)
	admin("POST /api/migrate/import/{id}/start", s.handleImportStart)
	admin("POST /api/migrate/import/{id}/send-access", s.handleImportSendAccess)
	admin("POST /api/migrate/import/{id}/resync", s.handleImportResync)
	admin("DELETE /api/migrate/import/{id}", s.handleImportDelete)
	// Called by the new server with the key, not a session.
	mux.HandleFunc("GET /api/migrate/source/manifest", s.exportAuth(s.handleExportManifest))
	mux.HandleFunc("GET /api/migrate/source/{kind}", s.exportAuth(func(w http.ResponseWriter, r *http.Request) {
		if k := r.PathValue("kind"); k != "site" && k != "db" && k != "mail" {
			apiError(w, 404, "not_found")
			return
		}
		s.handleExportItem(w, r)
	}))
	api("GET /api/antispam/{path...}", s.handleAntispam)
	api("POST /api/antispam/{path...}", s.handleAntispam)
	api("PUT /api/antispam/{path...}", s.handleAntispam)
	api("DELETE /api/antispam/{path...}", s.handleAntispam)
	api("GET /api/mail", s.handleMail)
	admin("POST /api/mail/install", s.handleMailInstall)
	admin("POST /api/mail/webmail", s.handleWebmailInstall)
	admin("PUT /api/mail/settings", s.handleMailSettings)
	admin("PUT /api/mail/sending", s.handleMailSending)
	admin("POST /api/mail/sending/test", s.handleMailSendingTest)
	admin("GET /api/mail/queue", s.handleMailQueue)
	admin("POST /api/mail/queue", s.handleMailQueue)
	api("POST /api/mail/domains", s.handleMailDomainCreate)
	api("GET /api/mail/domains/{id}", s.handleMailDomain)
	api("PATCH /api/mail/domains/{id}", s.handleMailDomainUpdate)
	api("DELETE /api/mail/domains/{id}", s.handleMailDomainDelete)
	api("GET /api/mail/domains/{id}/dns", s.handleMailDomainDNS)
	api("POST /api/mail/domains/{id}/dns", s.handleMailDomainDNS)
	api("GET /api/mail/domains/{id}/cloudflare/dns", s.handleMailCloudflare)
	api("POST /api/mail/domains/{id}/cloudflare/dns", s.handleMailCloudflare)
	api("POST /api/mail/domains/{id}/boxes", s.handleMailBoxCreate)
	api("PATCH /api/mail/boxes/{bid}", s.handleMailBoxUpdate)
	api("DELETE /api/mail/boxes/{bid}", s.handleMailBoxDelete)
	api("POST /api/mail/boxes/{bid}/resume", s.handleMailForwardResume)
	api("POST /api/mail/domains/{id}/aliases", s.handleMailAliasSave)
	api("PUT /api/mail/aliases/{aid}", s.handleMailAliasSave)
	api("DELETE /api/mail/aliases/{aid}", s.handleMailAliasDelete)
	admin("GET /api/update", s.handleUpdate)
	admin("POST /api/update", s.handleUpdateStart)
	admin("PUT /api/update/settings", s.handleUpdateSettings)
	admin("GET /api/firewall", s.handleFirewall)
	admin("PUT /api/firewall", s.handleFirewallSettings)
	admin("POST /api/firewall/rules", s.handleFWRuleSave)
	admin("PUT /api/firewall/rules/{id}", s.handleFWRuleSave)
	admin("DELETE /api/firewall/rules/{id}", s.handleFWRuleDelete)
	admin("POST /api/firewall/order", s.handleFWOrder)
	admin("POST /api/firewall/confirm", s.handleFWConfirm)
	admin("POST /api/firewall/open-web", s.handleFWOpenWeb)
	admin("POST /api/firewall/ssh-port", s.handleSSHPort)
	admin("GET /api/firewall/f2b", s.handleF2B)
	admin("POST /api/firewall/f2b/install", s.handleF2BInstall)
	admin("POST /api/firewall/f2b/unban", s.handleF2BUnban)
	admin("PUT /api/firewall/f2b/config", s.handleF2BConfig)
	api("GET /api/billingpro", s.handlePro)
	api("POST /api/billingpro/{action}/{id}", s.handlePro)
	api("GET /api/billingpro/online", s.shopPayment(s.handlePayOnline))
	api("PUT /api/billingpro/online/{name}", s.shopPayment(s.handlePayOnlineSet))
	api("POST /api/billingpro/attempts/{id}/reviewed", s.shopPayment(s.handlePayReviewed))
	admin("GET /api/billing", s.handleBilling)
	admin("GET /api/billing/report", s.handleReport)
	api("GET /api/billingpro/report", s.handleShopReport)
	admin("PUT /api/billing/settings", s.handleBillingSettings)
	admin("POST /api/billing/clients/{id}/extend", s.handleBillingExtend)
	admin("PUT /api/billing/clients/{id}", s.handleBillingSet)
	admin("GET /api/billing/clients/{id}/payments", s.handleBillingPayments)
	admin("POST /api/billing/clients/{id}/remind", s.handleBillingRemind)
	api("GET /api/billing/me", s.handleMyBilling)
	api("POST /api/billing/me/plan", s.handleMyPlan)
	api("POST /api/billing/invoices/{id}/claim", s.handleInvoiceClaim)
	api("POST /api/billing/invoices/{id}/pay", s.handleInvoicePay)
	api("POST /api/billing/attempts/{id}/check", s.handlePayCheck)
	admin("GET /api/billing/online", s.handlePayOnline)
	admin("PUT /api/billing/online/{name}", s.handlePayOnlineSet)
	admin("POST /api/billing/attempts/{id}/reviewed", s.handlePayReviewed)
	mux.HandleFunc("POST /hooks/pay/{key}", s.handlePayHook)
	mux.HandleFunc("/hooks/pay/{key}/back", s.handlePayBack)
	admin("POST /api/billing/invoices/{id}/paid", s.handleInvoicePaid)
	admin("POST /api/billing/invoices/{id}/send", s.handleInvoiceSend)
	admin("POST /api/billing/invoices/{id}/reject", s.handleInvoiceReject)
	admin("POST /api/billing/invoices/{id}/cancel", s.handleInvoiceCancel)
	admin("POST /api/billing/clients/{id}/invoice", s.handleBillingInvoice)
	admin("POST /api/billing/orders/{id}/accept", s.handleOrderAccept)
	admin("POST /api/billing/orders/{id}/reject", s.handleOrderReject)
	mux.HandleFunc("GET /api/billing/portal", s.handlePortal)
	mux.HandleFunc("POST /api/billing/portal/order", s.handlePortalOrder)
	mux.HandleFunc("POST /api/billing/portal/confirm", s.handleShopConfirm)
	api("GET /api/backups", s.handleBackups)
	admin("PUT /api/backups/settings", s.handleBackupSettings)
	admin("PUT /api/backups/cloud/apps", s.handleCloudApps)
	api("POST /api/backups/cloud/start", s.handleCloudStart)
	api("POST /api/backups/cloud/finish", s.handleCloudFinish)
	api("POST /api/backups/storages", s.handleStorageSave)
	api("PUT /api/backups/storages/{id}", s.handleStorageSave)
	api("DELETE /api/backups/storages/{id}", s.handleStorageDelete)
	api("POST /api/backups/plans", s.handlePlanSave)
	admin("POST /api/backups/sources", s.handleSourceSave)
	admin("POST /api/backups/sources/key", s.handleSourceKey)
	admin("PUT /api/backups/sources/{id}", s.handleSourceSave)
	admin("DELETE /api/backups/sources/{id}", s.handleSourceDelete)
	admin("POST /api/backups/sources/link", s.handleLinkSourceSave)
	admin("PUT /api/backups/sources/link/{id}", s.handleLinkSourceSave)
	admin("POST /api/backups/keys", s.handleBackupKeyCreate)
	admin("PUT /api/backups/keys/{id}", s.handleBackupKeyUpdate)
	admin("DELETE /api/backups/keys/{id}", s.handleBackupKeyDelete)
	admin("POST /api/backups/asks/{id}/{answer}", s.handleAskAnswer)
	admin("POST /api/backups/{id}/offer", s.handleBackupOffer)
	admin("DELETE /api/backups/offers/{id}", s.handleOfferDelete)
	// Called by a backup server with a key made here, not a session.
	mux.HandleFunc("GET /api/backup-link", s.handleBackupLink)
	admin("GET /api/backups/sources/{id}/probe", s.handleSourceProbe)
	admin("POST /api/backups/sources/{id}/size", s.handleSourceSize)
	api("PUT /api/backups/plans/{id}", s.handlePlanSave)
	api("DELETE /api/backups/plans/{id}", s.handlePlanDelete)
	api("POST /api/backups/plans/{id}/run", s.handlePlanRun)
	admin("POST /api/backups/plans/{id}/verify", s.handlePlanVerify)
	api("DELETE /api/backups/{id}", s.handleBackupDelete)
	api("POST /api/backups/{id}/restore", s.handleBackupRestore)
	api("GET /api/backups/{id}/download", s.handleBackupDownload)
	api("GET /api/backups/{id}/log", s.handleBackupLog)
	api("GET /api/stack", s.handleStack)
	admin("POST /api/php/repo", s.handlePHPRepo)
	admin("POST /api/php/{version}/install", s.handlePHPInstall)
	admin("GET /api/php/{version}/extensions", s.handlePHPExtensions)
	admin("POST /api/php/{version}/extensions/{name}", s.handlePHPExt)
	admin("DELETE /api/php/{version}/extensions/{name}", s.handlePHPExt)
	admin("GET /api/sysusers", s.handleSysUsers)
	admin("GET /api/access/pending", s.handleAccessPending)
	admin("PATCH /api/sysusers/{id}", s.handleSysUserUpdate)
	admin("DELETE /api/sysusers/{id}", s.handleSysUserDelete)

	api("GET /api/trash", s.handleTrash)
	admin("PUT /api/trash/settings", s.handleTrashSettings)
	api("DELETE /api/trash", s.handleTrashEmpty)
	api("DELETE /api/trash/{id}", s.handleTrashPurge)
	api("POST /api/trash/{id}/restore", s.handleTrashRestore)
	admin("GET /api/tokens", s.handleTokens)
	admin("POST /api/tokens", s.handleTokenCreate)
	admin("DELETE /api/tokens/{id}", s.handleTokenDelete)
	admin("GET /api/users", s.handleUsers)
	admin("POST /api/users", s.handleUserCreate)
	admin("PATCH /api/users/{id}", s.handleUserUpdate)
	admin("DELETE /api/users/{id}", s.handleUserDelete)
	admin("POST /api/users/{id}/impersonate", s.handleImpersonate)
	admin("POST /api/users/{id}/send-access", s.handleUserSendAccess)
	api("POST /api/auth/impersonate/end", s.handleImpersonateEnd)

	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) { apiError(w, 404, "not_found") })
	apps := s.otherPort(s.appsPort())
	mux.Handle("/phpmyadmin/", apps)
	mux.Handle("/webmail/", apps)
	mux.Handle("GET /webmail", apps)
	mux.Handle("/phpmyadmin", apps)
	mux.Handle("/", web.Handler())
	return s.secure(mux)
}

// Run serves until ctx is cancelled.
func (s *Server) Run(ctx context.Context) error {
	s.ctx = ctx
	s.tg = &telegram{s: s, httpc: &http.Client{Timeout: 70 * time.Second}}
	s.tg.start(ctx)
	go s.keepRunning(ctx, "watch", s.watch)
	go s.keepRunning(ctx, "file watch", s.fileWatcher)
	go s.metrics.Run(ctx)
	go s.janitor(ctx)
	s.rerenderSites()
	go s.worker(ctx)
	go s.renewer(ctx)
	go s.backupScheduler(ctx)
	go s.keepRunning(ctx, "restore offers", s.offersLoop)
	go s.keepRunning(ctx, "backup space", s.spaceLoop)
	go s.updater(ctx)
	go s.osUpdateChecker(ctx)
	go s.siteMonitorLoop(ctx)
	go s.billingLoop(ctx)
	go s.supportCodeLoop(ctx)
	go s.keepRunning(ctx, "support", s.ticketLoop)
	go s.modulesLoop(ctx)
	go s.cloudflareLoop(ctx)
	go s.keepRunning(ctx, "antispam", s.antispamLoop)
	go s.dockerLoop(ctx)
	go s.keepRunning(ctx, "analytics days", s.analyticsLoop)
	go s.keepRunning(ctx, "site audits", s.siteAuditLoop)
	go s.keepRunning(ctx, "webp", s.webpLoop)
	go s.onlineLoop(ctx)
	go s.accessLoop(ctx)
	go s.keepRunning(ctx, "trash", s.trashLoop)
	go s.diskWatcher(ctx)
	go s.keepRunning(ctx, "virus checks", s.virusLoop)
	go s.keepRunning(ctx, "traffic", s.trafficLoop)
	go s.keepRunning(ctx, "load history", s.loadLoop)
	go s.openAppsPort(ctx)
	go s.repairOnce(ctx)

	handler := s.routes()
	go s.servePanelWeb(ctx, handler)
	srv := &http.Server{
		Addr:              s.cfg.Listen,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      120 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          slog.NewLogLogger(s.log.Handler(), slog.LevelWarn),
	}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()

	apps := &http.Server{
		Addr:              s.appsAddr(),
		Handler:           s.appsRoutes(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          slog.NewLogLogger(s.log.Handler(), slog.LevelWarn),
	}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = apps.Shutdown(sctx)
	}()

	var err error
	if s.cfg.InsecureHTTP {
		s.log.Warn("serving plain HTTP: development mode only", "addr", s.cfg.Listen)
		go func() {
			if err := apps.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				s.log.Error("apps port", "addr", apps.Addr, "err", err)
			}
		}()
		err = srv.ListenAndServe()
	} else {
		cert, key := s.cfg.TLSCert, s.cfg.TLSKey
		if cert == "" {
			cert, key, err = ensureSelfSigned(filepath.Join(s.cfg.DataDir, "tls"))
			if err != nil {
				return err
			}
		}
		srv.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		apps.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		if s.cfg.TLSCert == "" {
			apps.TLSConfig.GetCertificate = s.managedAppsCertificates(ctx)
		}
		go func() {
			if err := apps.ListenAndServeTLS(cert, key); err != nil && !errors.Is(err, http.ErrServerClosed) {
				s.log.Error("apps port", "addr", apps.Addr, "err", err)
			}
		}()
		s.log.Info("panel listening", "addr", s.cfg.Listen, "apps", apps.Addr, "cert", cert)
		err = srv.ListenAndServeTLS(cert, key)
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// janitor drops expired sessions and old audit entries.
func (s *Server) janitor(ctx context.Context) {
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	for {
		now := time.Now().Unix()
		_, _ = s.db.Exec(`DELETE FROM sessions WHERE expires_at < ? OR (mfa_pending = 1 AND created_at < ?)`, now, now-600)
		_, _ = s.db.Exec(`DELETE FROM trusted_devices WHERE expires_at < ?`, now)
		_, _ = s.db.Exec(`DELETE FROM audit WHERE ts < ?`, now-365*24*3600)
		_, _ = s.db.Exec(`DELETE FROM billing_orders WHERE status = 'unconfirmed' AND created_at < ?`, now-int64(shopConfirmFor/time.Second))
		s.forgetInModules(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Close releases the database.
func (s *Server) Close() error { return s.db.Close() }

// keepRunning runs a background loop and starts it again a minute after a
// panic, so one bad moment does not take the panel down.
func (s *Server) keepRunning(ctx context.Context, name string, loop func(context.Context)) {
	for ctx.Err() == nil {
		func() {
			defer func() {
				if r := recover(); r != nil {
					s.log.Error("background loop panic", "loop", name, "panic", r, "stack", string(debug.Stack()))
				}
			}()
			loop(ctx)
		}()
		select {
		case <-ctx.Done():
		case <-time.After(time.Minute):
		}
	}
}

// siteTemplates names the revision of the web server and PHP templates. When
// it changes, every site is applied again once, so existing sites get what
// the new templates bring (static sites do not give out PHP source).
const siteTemplates = "2026-12-html-gzip"

func (s *Server) rerenderSites() {
	var done string
	s.getSetting("site_templates", &done)
	if done == siteTemplates {
		return
	}
	err := s.inTx(func(tx *sql.Tx) error {
		if _, err := tx.Exec("INSERT INTO tasks(kind,site_id,login,target,params) SELECT 'site.apply',id,'system',domain,'null' FROM sites WHERE status NOT IN ('error','deleting') OR status IS NULL"); err != nil {
			return err
		}
		version, err := json.Marshal(siteTemplates)
		if err != nil {
			return err
		}
		_, err = tx.Exec("INSERT INTO settings(key,value) VALUES('site_templates',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", string(version))
		return err
	})
	if err != nil {
		s.log.Error("queue site templates", "err", err)
		return
	}
	s.wakeFor("site.apply")
}
