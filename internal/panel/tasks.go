package panel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"sova/internal/agent"
)

// Task is a background job as the API shows it.
type Task struct {
	ID         int64  `json:"id"`
	Kind       string `json:"kind"`
	SiteID     *int64 `json:"site_id"`
	Login      string `json:"login"`
	Target     string `json:"target"`
	Status     string `json:"status"`
	Log        string `json:"log"`
	Error      string `json:"error"`
	CreatedAt  int64  `json:"created_at"`
	StartedAt  *int64 `json:"started_at"`
	FinishedAt *int64 `json:"finished_at"`
}

const taskCols = `id, kind, site_id, login, target, status, log, error, created_at, started_at, finished_at`

func scanTask(row interface{ Scan(...any) error }) (*Task, error) {
	var t Task
	var site, started, finished sql.NullInt64
	if err := row.Scan(&t.ID, &t.Kind, &site, &t.Login, &t.Target, &t.Status, &t.Log, &t.Error, &t.CreatedAt, &started, &finished); err != nil {
		return nil, err
	}
	if site.Valid {
		t.SiteID = &site.Int64
	}
	if started.Valid {
		t.StartedAt = &started.Int64
	}
	if finished.Valid {
		t.FinishedAt = &finished.Int64
	}
	return &t, nil
}

// enqueue adds a job and wakes the worker.
func (s *Server) enqueue(kind string, siteID *int64, u *User, target string, params any) (int64, error) {
	id, err := enqueueTx(s.db.DB, kind, siteID, u, target, params)
	if err != nil {
		return 0, err
	}
	s.wakeFor(kind)
	return id, nil
}

// changeAndQueue publishes a change only if its task has been saved.
func (s *Server) changeAndQueue(kind string, siteID *int64, u *User, target string, params any, change func(*sql.Tx) error) error {
	err := s.inTx(func(tx *sql.Tx) error {
		if err := change(tx); err != nil {
			return err
		}
		_, err := enqueueTx(tx, kind, siteID, u, target, params)
		return err
	})
	if err == nil {
		s.wakeFor(kind)
	}
	return err
}

// enqueueTx writes a task within a caller's transaction (or on the
// database); the caller wakes the worker with wakeFor once it is committed.
func enqueueTx(db interface {
	Exec(string, ...any) (sql.Result, error)
}, kind string, siteID *int64, u *User, target string, params any) (int64, error) {
	b, _ := json.Marshal(params)
	var uid any
	login := "system"
	if u != nil {
		uid, login = u.ID, u.Login
	}
	res, err := db.Exec(`INSERT INTO tasks (kind, site_id, user_id, login, target, params) VALUES (?,?,?,?,?,?)`,
		kind, siteID, uid, login, target, string(b))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Server) wakeFor(kind string) {
	w := s.wake
	switch laneOf(kind) {
	case "backup":
		w = s.wakeBackup
	case "cbackup":
		w = s.wakeClient
	case "deploy":
		w = s.wakeDeploy
	case "docker":
		w = s.wakeDocker
	case "dbimport":
		w = s.wakeImport
	case "virus":
		w = s.wakeVirus
	}
	select {
	case w <- struct{}{}:
	default:
	}
}

func (s *Server) recoverTasks() error {
	return s.inTx(func(tx *sql.Tx) error {
		if _, err := tx.Exec("UPDATE backups SET status='failed',error='interrupted',finished_at=unixepoch() WHERE status='running'"); err != nil {
			return err
		}
		// What the other server's connection was doing ended with it.
		if _, err := tx.Exec("UPDATE restore_asks SET status='failed',error='interrupted' WHERE status='running'"); err != nil {
			return err
		}
		_, err := tx.Exec("UPDATE tasks SET status='queued' WHERE status='running'")
		return err
	})
}

// worker runs queued tasks one at a time. Jobs interrupted by a restart run
// again: every job is safe to repeat.
func (s *Server) worker(ctx context.Context) {
	// A backup cut off by a restart is run again as a new one: the old
	// record is closed, so it can be deleted and is pruned like any other.
	for {
		err := s.recoverTasks()
		if err == nil {
			break
		}
		s.log.Error("recover interrupted tasks", "err", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
	// Backups and deploys get lanes of their own so hours of archiving never
	// hold up everyday work such as creating a site, nor a deploy after a push.
	// Installing a CMS and copying sites share the deploy lane.
	go s.lane(ctx, "backup", s.wakeBackup)
	go s.lane(ctx, "deploy", s.wakeDeploy)
	// Docker's images are large and its apps' copies larger.
	go s.lane(ctx, "docker", s.wakeDocker)
	// A large dump loads for hours.
	go s.lane(ctx, "dbimport", s.wakeImport)
	// One at a time: each holds over a gigabyte of memory.
	go s.lane(ctx, "virus", s.wakeVirus)
	// Clients' own backups wait on storages of theirs, not on ours.
	go s.lane(ctx, "cbackup", s.wakeClient)
	s.lane(ctx, "main", s.wake)
}

// laneOf names the lane a kind of task runs in.
func laneOf(kind string) string {
	switch {
	case strings.HasPrefix(kind, "backup."), strings.HasPrefix(kind, "migrate."):
		return "backup"
	case strings.HasPrefix(kind, "cbackup."):
		return "cbackup"
	case strings.HasPrefix(kind, "deploy."), strings.HasPrefix(kind, "cms."), strings.HasPrefix(kind, "staging."):
		return "deploy"
	case strings.HasPrefix(kind, "docker."):
		return "docker"
	case strings.HasPrefix(kind, "dbimport."):
		return "dbimport"
	case strings.HasPrefix(kind, "virus."), strings.HasPrefix(kind, "antispam."):
		return "virus"
	}
	return "main"
}

var laneCond = map[string]string{
	"cbackup":  `kind LIKE 'cbackup.%'`,
	"backup":   `(kind LIKE 'backup.%' OR kind LIKE 'migrate.%')`,
	"deploy":   `(kind LIKE 'deploy.%' OR kind LIKE 'cms.%' OR kind LIKE 'staging.%')`,
	"docker":   `kind LIKE 'docker.%'`,
	"dbimport": `kind LIKE 'dbimport.%'`,
	"virus":    `(kind LIKE 'virus.%' OR kind LIKE 'antispam.%')`,
	"main":     `NOT (kind LIKE 'virus.%' OR kind LIKE 'antispam.%' OR kind LIKE 'backup.%' OR kind LIKE 'cbackup.%' OR kind LIKE 'migrate.%' OR kind LIKE 'deploy.%' OR kind LIKE 'cms.%' OR kind LIKE 'staging.%' OR kind LIKE 'docker.%' OR kind LIKE 'dbimport.%')`,
}

func (s *Server) lane(ctx context.Context, lane string, wake chan struct{}) {
	for {
		for s.runNext(ctx, lane) {
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-time.After(30 * time.Second):
		}
	}
}

func (s *Server) runNext(ctx context.Context, lane string) bool {
	if ctx.Err() != nil {
		return false // stopping: what is queued waits for the next start
	}
	var id int64
	var kind, params string
	var siteID sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT id, kind, params, site_id FROM tasks WHERE status = 'queued' AND `+laneCond[lane]+` ORDER BY id LIMIT 1`).Scan(&id, &kind, &params, &siteID)
	if err != nil {
		return false
	}
	// Claimed, or nothing runs: a database that cannot record the claim
	// (disk full) must not make the lane repeat the task in a loop.
	res, err := s.db.Exec(`UPDATE tasks SET status = 'running', started_at = unixepoch() WHERE id = ? AND status = 'queued'`, id)
	if err != nil {
		s.log.Warn("task claim", "id", id, "err", err)
		return false
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return false
	}
	var lines []string
	logf := func(f string, a ...any) {
		lines = append(lines, fmt.Sprintf(f, a...))
		_, _ = s.db.Exec(`UPDATE tasks SET log = ? WHERE id = ?`, strings.Join(lines, "\n"), id)
	}

	runErr := s.safeRunTask(ctx, kind, params, siteID.Int64, logf)
	status, msg := "done", ""
	if runErr != nil {
		status, msg = "failed", runErr.Error()
		s.log.Warn("task failed", "id", id, "kind", kind, "err", runErr)
	}
	if runErr != nil && ctx.Err() != nil {
		// Cut short by the panel stopping: left as running, the next start
		// queues it again rather than call it failed.
		s.log.Info("task interrupted", "id", id, "kind", kind)
		return false
	}
	// The result must stick: a task left "running" would run again at the
	// next start.
	for try := 0; ; try++ {
		_, err = s.db.Exec(`UPDATE tasks SET status = ?, error = ?, finished_at = unixepoch() WHERE id = ?`, status, msg, id)
		if err == nil || try == 5 {
			break
		}
		time.Sleep(time.Duration(try+1) * time.Second)
	}
	if err != nil {
		s.log.Error("task result not recorded", "id", id, "kind", kind, "status", status, "err", err)
	}
	return true
}

// safeRunTask turns a panic into the task's failure instead of the panel's
// end (and a crash loop, as the task would run again at start).
func (s *Server) safeRunTask(ctx context.Context, kind, params string, siteID int64, logf func(string, ...any)) (err error) {
	defer func() {
		if r := recover(); r != nil {
			s.log.Error("task panic", "kind", kind, "panic", r, "stack", string(debug.Stack()))
			err = fmt.Errorf("internal error: %v", r)
		}
	}()
	return s.runTask(ctx, kind, params, siteID, logf)
}

func (s *Server) runTask(ctx context.Context, kind, params string, siteID int64, logf func(string, ...any)) error {
	switch kind {
	case "site.apply":
		return s.taskSiteApply(ctx, siteID, logf)
	case "site.transfer":
		return s.taskSiteTransfer(ctx, siteID, params, logf)
	case "site.delete":
		return s.runSiteDelete(ctx, siteID, params, logf)
	case "staging.sync":
		return s.taskStagingSync(ctx, params, logf)
	case "dbimport.doctor":
		return s.taskDoctorChange(ctx, params, logf)
	case "staging.restore":
		return s.taskStagingRestore(ctx, params, logf)
	case "staging.delete":
		return s.taskStagingDelete(ctx, siteID, logf)
	case "sysuser.delete":
		var p agent.SysUserRemoveParams
		if err := json.Unmarshal([]byte(params), &p); err != nil {
			return err
		}
		return s.purgeOwner(ctx, p, logf)
	case "trash.close":
		return s.taskTrashClose(ctx, params, logf)
	case "trash.open":
		return s.taskTrashOpen(ctx, params, logf)
	case "trash.purge":
		return s.taskTrashPurge(ctx, params, logf)
	case "ssl.issue", "ssl.renew":
		return s.taskSSLIssue(ctx, siteID, logf)
	case "ssl.dns_continue":
		return s.taskSSLDNSContinue(ctx, siteID, logf)
	case "ssl.remove":
		return s.taskSSLRemove(ctx, siteID, logf)
	case "dns.install", "dns.apply", "dns.remove":
		return s.taskDNS(ctx, kind, params, logf)
	case "mail.install", "mail.webmail", "mail.apply", "mail.purge":
		return s.taskMail(ctx, kind, params, logf)
	case "antispam.train", "antispam.virus":
		return s.taskAntispam(ctx, kind, params, logf)
	case "module.install", "module.remove":
		return s.taskModule(ctx, kind, params, logf)
	case "addon.install", "addon.remove":
		return s.taskAddon(ctx, kind, params, logf)
	case "docker.install", "docker.deploy", "docker.action", "docker.copy", "docker.restore", "docker.update", "docker.remove":
		return s.taskDocker(ctx, kind, params, logf)
	case "ftp.install":
		return s.taskFTPInstall(ctx, logf)
	case "migrate.run":
		return s.taskMigrate(ctx, params, logf)
	case "migrate.resync":
		return s.taskMigrateResync(ctx, params, logf)
	case "f2b.install":
		logf("installing Fail2Ban")
		return s.agent.CallTimeout(ctx, 15*time.Minute, "f2b.install", json.RawMessage(params), nil)
	case "backup.run", "cbackup.run":
		return s.taskBackupRun(ctx, params, logf)
	case "wordpress.update":
		return s.taskWordPress(ctx, siteID, params, logf)
	case "cms.install":
		return s.taskCMSInstall(ctx, siteID, params, logf)
	case "os.upgrade":
		return s.taskOSUpgrade(ctx, params, logf)
	case "deploy.git":
		return s.taskGitDeploy(ctx, siteID, logf)
	case "backup.offer":
		return s.taskBackupOffer(ctx, params, logf)
	case "backup.verify":
		return s.taskBackupVerify(ctx, params, logf)
	case "backup.restore", "cbackup.restore":
		return s.taskBackupRestore(ctx, params, logf)
	case "backup.delete", "cbackup.delete":
		return s.taskBackupDelete(ctx, params, kind == "cbackup.delete")
	case "virus.scan":
		return s.taskVirusScan(ctx, params, logf)
	case "dbimport.run":
		return s.taskDBImport(ctx, params, logf)
	case "db.install":
		return s.taskDBInstall(ctx, params, logf)
	case "php.repo_enable":
		logf("adding the additional PHP repository")
		err := s.agent.CallTimeout(ctx, 30*time.Minute, "php.repo_enable", nil, nil)
		s.invalidateStack()
		return err
	case "php.install":
		var p agent.PHPInstallParams
		if err := json.Unmarshal([]byte(params), &p); err != nil {
			return err
		}
		logf("installing PHP %s", p.Version)
		err := s.agent.CallTimeout(ctx, 40*time.Minute, "php.install", p, nil)
		s.invalidateStack()
		return err
	case "php.ext":
		var p agent.PHPExtParams
		if err := json.Unmarshal([]byte(params), &p); err != nil {
			return err
		}
		if p.Remove {
			logf("removing php%s-%s", p.Version, p.Name)
		} else {
			logf("installing php%s-%s", p.Version, p.Name)
		}
		return s.agent.CallTimeout(ctx, 40*time.Minute, "php.ext", p, nil)
	}
	return fmt.Errorf("unknown task %q", kind)
}

func (s *Server) taskSiteApply(ctx context.Context, siteID int64, logf func(string, ...any)) error {
	spec, err := s.siteSpec(siteID)
	if errors.Is(err, sql.ErrNoRows) {
		logf("site no longer exists")
		return nil
	}
	if errors.Is(err, errSiteTrashed) {
		logf("%v", err)
		return nil
	}
	if err != nil {
		return err
	}
	var res agent.ApplyResult
	if err := s.agent.CallTimeout(ctx, 15*time.Minute, "site.apply", spec, &res); err != nil {
		_, _ = s.db.Exec(`UPDATE sites SET status = 'error', error = ?, updated_at = unixepoch() WHERE id = ?`, err.Error(), siteID)
		return err
	}
	if spec.Mode == "panel" {
		s.refreshAppsCertificates()
	}
	for _, st := range res.Steps {
		logf("%s", st)
	}
	s.ownerLimits(ctx, spec.User)
	s.firstAccess(ctx, spec.User, logf)
	_, err = s.db.Exec(`UPDATE sites SET status = 'active', error = '', updated_at = unixepoch() WHERE id = ? AND status <> 'deleting'`, siteID)
	return err
}

func (s *Server) runSiteDelete(ctx context.Context, siteID int64, params string, logf func(string, ...any)) error {
	var p agent.SiteRemoveParams
	if err := json.Unmarshal([]byte(params), &p); err != nil {
		return err
	}
	var res struct{ Steps []string }
	if err := s.agent.CallTimeout(ctx, 10*time.Minute, "site.remove", p, &res); err != nil {
		_, _ = s.db.Exec(`UPDATE sites SET status = 'error', error = ? WHERE id = ?`, err.Error(), siteID)
		return err
	}
	for _, st := range res.Steps {
		logf("%s", st)
	}
	err := s.inTx(func(tx *sql.Tx) error {
		// Ids are reused: a later site must not show this one's task logs.
		if _, err := tx.Exec(`UPDATE tasks SET site_id = NULL WHERE site_id = ?`, siteID); err != nil {
			return err
		}
		_, err := tx.Exec(`DELETE FROM sites WHERE id = ?`, siteID)
		return err
	})
	s.refreshFTP(ctx)
	return err
}

// ---- API ----

func (s *Server) handleTasks(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	q := r.URL.Query()
	where, args := "1=1", []any{}
	if v := q.Get("site_id"); v != "" {
		id, _ := strconv.ParseInt(v, 10, 64)
		if _, shared := s.sharedWith(u)[id]; !shared && !s.canSeeSite(u, id) {
			apiError(w, 404, "not_found")
			return
		}
		where += " AND site_id = ?"
		args = append(args, id)
	} else if !u.IsAdmin() {
		where += " AND user_id = ?"
		args = append(args, u.ID)
	}
	if only, kinds := u.taskKinds(); only != "" {
		where += only
		args = append(args, kinds...)
	}
	if q.Get("active") == "1" {
		where += " AND status IN ('queued', 'running')"
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	args = append(args, limit)
	rows, err := s.db.Query(`SELECT `+taskCols+` FROM tasks WHERE `+where+` ORDER BY id DESC LIMIT ?`, args...)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	defer rows.Close()
	list := []*Task{}
	for rows.Next() {
		if t, err := scanTask(rows); err == nil {
			list = append(list, t)
		}
	}
	writeJSON(w, 200, list)
}
