package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

// Handler executes one action. params is the raw JSON sent by the panel.
type Handler func(ctx context.Context, params json.RawMessage) (any, error)

// Server is the root agent.
type Server struct {
	Socket   string
	Group    string // group that may connect (the panel's user group)
	handlers map[string]Handler
	streams  map[string]streamHandler
	allowed  map[uint32]bool
	log      *slog.Logger
}

// NewServer prepares an agent with all built-in actions registered.
func NewServer(socket, group string, log *slog.Logger) *Server {
	s := &Server{Socket: socket, Group: group, handlers: map[string]Handler{}, streams: map[string]streamHandler{}, allowed: map[uint32]bool{}, log: log}
	s.handlers["ping"] = func(context.Context, json.RawMessage) (any, error) { return "pong", nil }
	s.handlers["service.list"] = handleServiceList
	s.handlers["limits.set"] = handleLimitsSet
	s.handlers["files.scan"] = handleFileScan
	s.handlers["system.scan"] = handleSysScan
	s.handlers["files.own"] = handleOwnFiles
	s.handlers["git.key"] = handleGitKey
	s.handlers["git.deploy"] = handleGitDeploy
	s.handlers["limits.usage"] = handleLimitsUsage
	s.handlers["mail.status"] = handleMailStatus
	s.handlers["mail.install"] = handleMailInstall
	s.handlers["mail.apply"] = handleMailApply
	s.handlers["mail.queue"] = handleMailQueue
	s.handlers["mail.port25"] = handleMailPort25
	s.handlers["mail.queue_action"] = handleMailQueueAction
	s.handlers["mail.watch"] = handleMailWatch
	s.handlers["antispam.apply"] = handleAntispamApply
	s.handlers["antispam.status"] = handleAntispamStatus
	s.handlers["antispam.read"] = handleAntispamRead
	s.handlers["antispam.ack"] = handleAntispamAck
	s.handlers["antispam.learn"] = handleAntispamLearn
	s.handlers["antispam.letter"] = handleAntispamLetter
	s.handlers["antispam.train"] = handleAntispamTrain
	s.handlers["antispam.antivirus"] = handleAntispamAntivirus
	s.handlers["mail.usage"] = handleMailUsage
	s.handlers["mail.purge"] = handleMailPurge
	s.handlers["mail.dkim_import"] = handleDKIMImport
	s.handlers["mail.webmail_install"] = handleWebmailInstall
	s.handlers["update.start"] = handleUpdateStart
	s.handlers["update.status"] = handleUpdateStatus
	s.handlers["service.action"] = handleServiceAction
	s.handlers["stack.info"] = handleStackInfo
	s.handlers["php.repo_enable"] = handlePHPRepoEnable
	s.handlers["php.install"] = handlePHPInstall
	s.handlers["site.htaccess_php"] = handleHtaccessPHP
	s.handlers["php.extensions"] = handlePHPExtensions
	s.handlers["php.ext"] = handlePHPExt
	s.handlers["ftp.install"] = handleFTPInstall
	s.handlers["ftp.status"] = handleFTPStatus
	s.handlers["ftp.apply"] = handleFTPApply
	s.handlers["ftp.check_dir"] = handleFTPCheckDir
	s.handlers["traffic.read"] = handleTraffic
	s.handlers["virus.status"] = handleVirusStatus
	s.handlers["virus.scan"] = handleVirusScan
	s.handlers["virus.cancel"] = handleVirusCancel
	s.handlers["disk.usage"] = handleDiskUsage
	s.handlers["disk.server"] = handleServerUsage
	s.handlers["process.list"] = handleProcesses
	s.handlers["process.info"] = handleProcessInfo
	s.handlers["process.action"] = handleProcessAction
	s.handlers["logs.trash"] = handleLogTrash
	s.handlers["addons.list"] = handleAddons
	s.handlers["addon"] = handleAddon
	s.handlers["module"] = handleModule
	s.handlers["module.own"] = handleModuleOwn
	s.handlers["site.webp"] = handleWebP
	s.handlers["site.webp_list"] = handleWebPList
	s.handlers["geo.update"] = handleGeoUpdate
	s.handlers["pull.probe"] = handlePullProbe
	s.handlers["pull.size"] = handlePullSize
	s.handlers["pull.path"] = handlePullPath
	s.handlers["pull.db"] = handlePullDB
	s.handlers["quota.status"] = handleQuotaStatus
	s.handlers["quota.set"] = handleQuotaSet
	s.handlers["site.apply"] = handleSiteApply
	s.handlers["site.remove"] = handleSiteRemove
	s.handlers["site.move"] = handleSiteMove
	s.handlers["site.log"] = handleSiteLog
	s.handlers["ssl.csr"] = handleSSLCSR
	s.handlers["ssl.install"] = handleSSLInstall
	s.handlers["ssl.remove"] = handleSSLRemove
	s.handlers["ssl.panel_cert"] = handlePanelTLSCert
	s.handlers["ssl.panel_sign"] = handlePanelTLSSign
	s.handlers["acme.challenge"] = handleACMEChallenge
	s.handlers["dns.install"] = handleDNSInstall
	s.handlers["dns.status"] = handleDNSStatus
	s.handlers["dns.apply"] = handleDNSApply
	s.handlers["dns.remove"] = handleDNSRemove
	s.handlers["dns.query"] = handleDNSQuery
	s.handlers["dns.fetch"] = handleDNSFetch
	s.handlers["backup.encrypt"] = handleBackupEncrypt
	s.handlers["dns.dnssec_status"] = handleDNSSECStatus
	s.handlers["dns.dnssec_import"] = handleDNSSECImport
	s.handlers["db.status"] = handleDBStatus
	s.handlers["db.install"] = handleDBInstall
	s.handlers["db.create"] = handleDBCreate
	s.handlers["db.grants"] = handleDBGrants
	s.handlers["db.exists"] = handleDBExists
	s.handlers["db.password"] = handleDBUserPassword
	s.handlers["db.user_drop"] = handleDBUserDrop
	s.handlers["db.revoke"] = handleDBRevoke
	s.handlers["migrate.rsync"] = handleMigrateRsync
	s.handlers["db.drop"] = handleDBDrop
	s.handlers["db.remote"] = handleDBRemote
	s.handlers["db.sizes"] = handleDBSizes
	s.handlers["db.limits"] = handleDBLimits
	s.handlers["db.doctor"] = handleDBDoctor
	s.handlers["db.doctor.tune"] = handleDBDoctorTune
	s.handlers["db.doctor.schema"] = handleDBDoctorSchema
	s.handlers["db.doctor.index"] = handleDBDoctorIndex
	s.handlers["site.inspect"] = handleSiteInspect
	s.handlers["db.close"] = handleDBClose
	s.handlers["db.open"] = handleDBOpen
	s.handlers["db.import"] = handleDBImport
	s.handlers["db.import_begin"] = handleDBImportBegin
	s.handlers["db.import_status"] = handleDBImportStatus
	s.handlers["db.import_cancel"] = handleDBImportCancel
	s.streams["db.export"] = streamDBExport
	s.streams["db.import_chunk"] = streamDBImportChunk
	s.handlers["pma.install"] = handlePMAInstall
	s.handlers["fs"] = handleFS
	s.handlers["fs.write"] = handleFSWrite
	s.handlers["php.lint"] = handlePHPLint
	s.handlers["ssh.access"] = handleSSHAccess
	s.handlers["ssh.kept"] = handleKeptAccess
	s.handlers["cron.apply"] = handleCronApply
	s.handlers["cron.run"] = handleCronRun
	s.handlers["backup.site"] = handleBackupSite
	s.handlers["backup.db"] = handleBackupDB
	s.handlers["backup.push"] = handleBackupPush
	s.handlers["backup.delete"] = handleBackupDelete
	s.handlers["backup.test"] = handleBackupTest
	s.handlers["backup.restore_site"] = handleRestoreSite
	s.handlers["backup.restore_db"] = handleRestoreDB
	s.handlers["backup.inc_open"] = handleIncOpen
	s.handlers["backup.inc_site"] = handleIncSite
	s.handlers["backup.inc_db"] = handleIncDB
	s.handlers["backup.inc_mail"] = handleIncMail
	s.handlers["backup.inc_pull_path"] = handleIncPullPath
	s.handlers["backup.inc_pull_db"] = handleIncPullDB
	s.handlers["backup.inc_forget"] = handleIncForget
	s.handlers["backup.inc_drop"] = handleIncDrop
	s.handlers["backup.inc_check"] = handleIncCheck
	s.handlers["backup.inc_try"] = handleIncTry
	s.handlers["backup.mail"] = handleBackupMail
	s.handlers["backup.restore_mail"] = handleRestoreMail
	s.handlers["backup.inc_serve"] = handleIncServe
	s.handlers["backup.inc_dir"] = handleIncDir
	s.handlers["backup.restore_dir"] = handleRestoreDir
	s.handlers["backup.dir_sizes"] = handleDirSizes
	s.handlers["backup.space"] = handleBackupSpace
	s.streams["backup.link"] = streamLink
	s.streams["backup.download"] = streamBackupDownload
	s.streams["fs.upload"] = streamFSUpload
	s.streams["fs.download"] = streamFSDownload
	s.handlers["sysuser.remove"] = handleSysUserRemove
	s.handlers["migrate.secrets"] = handleMigrateSecrets
	s.streams["backup.receive"] = streamBackupReceive
	s.handlers["firewall.apply"] = handleFirewallApply
	s.handlers["firewall.confirm"] = handleFirewallConfirm
	s.handlers["firewall.status"] = handleFirewallStatus
	s.handlers["swap.status"] = handleSwapStatus
	s.handlers["swap.set"] = handleSwapSet
	s.handlers["system.settings"] = handleSystemSettings
	s.handlers["system.reboot"] = handleSystemReboot
	s.handlers["system.set"] = handleSystemSet
	s.handlers["os.updates"] = handleOSUpdates
	s.handlers["os.upgrade"] = handleOSUpgrade
	s.handlers["os.auto"] = handleOSAuto
	s.handlers["cms.install"] = handleCMSInstall
	s.handlers["wordpress.manage"] = handleWordPress
	s.handlers["docker.status"] = handleDockerStatus
	s.handlers["docker.stats"] = handleDockerStats
	s.handlers["docker.install"] = handleDockerInstall
	s.handlers["docker.save"] = handleDockerSave
	s.handlers["docker.app"] = handleDockerApp
	s.handlers["docker.ports"] = handleDockerPorts
	s.handlers["docker.deploy"] = handleDockerDeploy
	s.handlers["docker.action"] = handleDockerAction
	s.handlers["docker.logs"] = handleDockerLogs
	s.handlers["docker.things"] = handleDockerThings
	s.handlers["docker.drop"] = handleDockerDrop
	s.handlers["docker.copy"] = handleDockerCopy
	s.handlers["docker.copy_drop"] = handleDockerCopyDrop
	s.handlers["docker.restore"] = handleDockerRestore
	s.handlers["docker.update"] = handleDockerUpdate
	s.handlers["docker.remove"] = handleDockerRemove
	s.handlers["docker.logins"] = handleDockerLogins
	s.handlers["docker.login"] = handleDockerLogin
	s.handlers["docker.newer"] = handleDockerNewer
	s.handlers["docker.exec"] = handleDockerExec
	s.handlers["docker.sick"] = handleDockerSick
	s.handlers["docker.disk"] = handleDockerDisk
	s.handlers["backup.docker"] = handleBackupDocker
	s.handlers["backup.restore_docker"] = handleRestoreDocker
	s.handlers["site.stage"] = handleSiteStage
	s.handlers["site.snapshots"] = handleSnapshots
	s.handlers["site.restore"] = handleRestore
	s.handlers["f2b.install"] = handleF2BInstall
	s.handlers["f2b.status"] = handleF2BStatus
	s.handlers["f2b.unban"] = handleF2BUnban
	s.handlers["f2b.configure"] = handleF2BConfigure
	s.handlers["shield.guard"] = handleShieldGuard
	s.handlers["shield.ban"] = handleShieldBan
	s.handlers["ssh.port"] = handleSSHPort
	s.handlers["mail.send"] = handleMailSend
	return s
}

// ListenAndServe runs until ctx is cancelled.
func (s *Server) ListenAndServe(ctx context.Context) error {
	cleanFetched()
	cleanInc()
	sweepImports()
	gid := -1
	if g, err := user.LookupGroup(s.Group); err == nil {
		gid, _ = strconv.Atoi(g.Gid)
	} else {
		s.log.Warn("panel group not found; only root may connect", "group", s.Group)
	}
	// Peers allowed to talk to the agent: root, ourselves, and the panel user
	// (a user named like the group).
	s.allowed[0] = true
	s.allowed[uint32(os.Getuid())] = true
	if u, err := user.Lookup(s.Group); err == nil {
		uid, _ := strconv.Atoi(u.Uid)
		s.allowed[uint32(uid)] = true
	}

	dir := filepath.Dir(s.Socket)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	if gid >= 0 {
		_ = os.Chown(dir, 0, gid)
		_ = os.Chmod(dir, 0o750)
	}
	_ = os.Remove(s.Socket)
	ln, err := net.Listen("unix", s.Socket)
	if err != nil {
		return err
	}
	if gid >= 0 {
		_ = os.Chown(s.Socket, 0, gid)
	}
	if err := os.Chmod(s.Socket, 0o660); err != nil {
		return err
	}
	s.log.Info("agent listening", "socket", s.Socket)
	preparePanelWebDir(s.Group, s.log)
	if err := prepareAntispamDir(s.Group); err != nil {
		s.log.Warn("antispam folder", "err", err)
	}
	markInstalled()
	fwRecover(ctx, s.log)
	go func() {
		closeLeftHomes(WWWRoot, accountExists, s.log)
		refreshConfigs(ctx)
		lowMemoryTune(ctx, s.log)
		migrateSitePools(ctx, s.log)
		fixMySQLGrants(ctx, s.log)
		imports.turn.Lock()
		_ = lowerMySQLLimits(ctx) // an import was cut off
		imports.turn.Unlock()
		go keepDocker(ctx, s.log)
	}()

	go func() {
		<-ctx.Done()
		ln.Close()
	}()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				_ = os.Remove(s.Socket)
				return nil
			}
			s.log.Error("accept", "err", err)
			time.Sleep(100 * time.Millisecond)
			continue
		}
		go s.serve(ctx, conn.(*net.UnixConn))
	}
}

func peerUID(c *net.UnixConn) (uint32, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return 0, err
	}
	var cred *syscall.Ucred
	var cerr error
	if err := raw.Control(func(fd uintptr) {
		cred, cerr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return 0, err
	}
	if cerr != nil {
		return 0, cerr
	}
	return cred.Uid, nil
}

func (s *Server) serve(ctx context.Context, c *net.UnixConn) {
	defer c.Close()
	uid, err := peerUID(c)
	if err != nil || !s.allowed[uid] {
		s.log.Warn("rejected peer", "uid", uid, "err", err)
		return
	}
	// The request line comes at once; how long the work may take is the
	// panel's to say (it gives some jobs hours), so the answer always gets out.
	_ = c.SetDeadline(time.Now().Add(time.Minute))

	var req Request
	r := bufio.NewReader(c)
	line, err := readLine(r, maxRequestLine)
	if errors.Is(err, errLineTooLong) {
		s.log.Warn("request too large", "uid", uid)
		out, _ := json.Marshal(Response{Error: "request too large"})
		_, _ = c.Write(append(out, '\n'))
		return
	}
	if err != nil && !errors.Is(err, os.ErrClosed) && len(line) == 0 {
		return
	}
	resp := Response{}
	if err := json.Unmarshal(line, &req); err == nil {
		if h, ok := s.streams[req.Action]; ok {
			_ = c.SetDeadline(time.Now().Add(3 * time.Hour))
			start := time.Now()
			herr := h(ctx, req.Params, r, c)
			s.log.Info("stream", "action", req.Action, "uid", uid, "err", herr, "ms", time.Since(start).Milliseconds())
			return
		}
	}
	_ = c.SetDeadline(time.Time{})
	if err := json.Unmarshal(line, &req); err != nil {
		resp.Error = "invalid request"
	} else if h, ok := s.handlers[req.Action]; !ok {
		resp.Error = "unknown action: " + req.Action
	} else {
		start := time.Now()
		if req.usageScan() {
			// Non-stream requests have no body after the JSON line.
			var cancel context.CancelFunc
			ctx, cancel = context.WithCancel(ctx)
			defer cancel()
			go func() { _, _ = r.ReadByte(); cancel() }()
		}
		data, herr := h(ctx, req.Params)
		if herr != nil {
			resp.Error = herr.Error()
		} else {
			resp.OK = true
			resp.Data, _ = json.Marshal(data)
		}
		// Asked many times a minute: only their failures are worth a line.
		quiet := req.Action == "ssl.panel_sign" || req.Action == "ssl.panel_cert" || req.Action == "process.list"
		if !quiet || herr != nil {
			s.log.Info("action", "action", req.Action, "uid", uid, "ok", resp.OK, "err", resp.Error, "ms", time.Since(start).Milliseconds())
		}
	}
	out, _ := json.Marshal(resp)
	out = append(out, '\n')
	_ = c.SetWriteDeadline(time.Now().Add(time.Minute))
	_, _ = c.Write(out)
}

// maxRequestLine bounds one request; the panel's own bodies are far smaller,
// so a larger line is a bug or an attack and must not cost root memory.
const maxRequestLine = 16 << 20

var errLineTooLong = errors.New("request line too long")

// readLine reads up to and including '\n', refusing lines over max bytes.
// The reader stays usable for streams that follow the line.
func readLine(r *bufio.Reader, max int) ([]byte, error) {
	var line []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if len(line)+len(chunk) > max {
			return nil, errLineTooLong
		}
		line = append(line, chunk...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return line, err
	}
}

// decode unmarshals params strictly: unknown fields and trailing data are
// errors, so a mistyped or unexpected field never passes silently.
func decode(params json.RawMessage, v any) error {
	if len(params) == 0 {
		return errors.New("missing params")
	}
	d := json.NewDecoder(bytes.NewReader(params))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return fmt.Errorf("invalid params: %w", err)
	}
	if d.More() {
		return errors.New("invalid params: trailing data")
	}
	return nil
}
