package panel

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"sova/internal/agent"
	"sova/internal/auth"
)

// ---------------------------------------------------------------- SSH / SFTP

type accessInfo struct {
	Owner string   `json:"owner"`
	Mode  string   `json:"mode"`
	Keys  []string `json:"keys"`
	Home  string   `json:"home"`
	// The most this account's client may have, and whether a password is set.
	Allowed     string `json:"allowed"`
	HasPassword bool   `json:"has_password"`
	// For administrators: the client whose account it is.
	Client string `json:"client,omitempty"`
	// Kept: the account was here before the panel and signs in as it did.
	// Mode is then what the server really has, not a choice made here.
	Kept bool `json:"kept,omitempty"`
}

// keptOwner is a variable for tests, which have no such accounts.
var keptOwner = agent.KeptOwner

func (s *Server) handleAccess(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.ownerFor(w, r)
	if !ok {
		return
	}
	o, err := s.ownerAccess(owner)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	info := accessInfo{Owner: owner, Mode: o.Mode, Keys: keyLines(o.Keys), Home: agent.WWWRoot + "/" + owner, Allowed: o.allowed(), HasPassword: o.HasPass}
	if userFrom(r).IsAdmin() {
		info.Client = o.Client
	}
	if keptOwner(owner) {
		var k agent.KeptAccess
		if err := s.agent.Call(r.Context(), "ssh.kept", agent.KeptAccessParams{Owner: owner}, &k); err != nil {
			apiError(w, 500, "agent_error", err.Error())
			return
		}
		info.Kept, info.Mode, info.Keys, info.HasPassword = true, "none", k.Keys, k.Password
		if k.Shell {
			info.Mode = "shell"
		}
	}
	writeJSON(w, 200, info)
}

func (s *Server) handleAccessUpdate(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.ownerFor(w, r)
	if !ok {
		return
	}
	var in struct {
		Mode     string   `json:"mode"`
		Password string   `json:"password"`
		Generate bool     `json:"generate"`
		Keys     []string `json:"keys"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	u := userFrom(r)
	if keptOwner(owner) {
		s.keptAccessUpdate(w, r, u, owner, in.Password, in.Generate, in.Keys)
		return
	}
	if !validAccess(in.Mode) {
		apiError(w, 400, "bad_request")
		return
	}
	keys, err := agent.NormalizeKeys(in.Keys)
	if err != nil {
		apiError(w, 400, "invalid_key")
		return
	}
	if in.Password != "" && !validAccessPassword(in.Password) {
		apiError(w, 400, "invalid_db_password")
		return
	}
	pass := in.Password
	if in.Generate {
		pass = genPassword()
	}
	accessMu.Lock()
	defer accessMu.Unlock()
	o, err := s.ownerAccess(owner)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	if !u.IsAdmin() && accessRank[in.Mode] > accessRank[o.allowed()] {
		apiError(w, 403, "access_not_allowed")
		return
	}
	if o.Disabled {
		apiError(w, 409, "access_user_blocked")
		return
	}
	if o.Revoke {
		// First what the former client knew stops working.
		if err := s.setAccess(r.Context(), o, "none", "", "", nil); err != nil {
			s.audit(r, u, "ssh.access", owner, false, err.Error())
			apiError(w, 500, "agent_error", err.Error())
			return
		}
	}
	if in.Mode != "none" && !o.HasPass && pass == "" && len(keys) == 0 {
		apiError(w, 400, "access_needs_secret")
		return
	}
	hadPass := o.HasPass
	if err := s.setAccess(r.Context(), o, in.Mode, pass, "", keys); err != nil {
		s.audit(r, u, "ssh.access", owner, false, err.Error())
		apiError(w, 500, "agent_error", err.Error())
		return
	}
	// What was chosen here holds through later changes of the plan: an
	// administrator decides for the client, a client for this account.
	if o.ClientID != 0 {
		if u.IsAdmin() {
			level := in.Mode
			if level == o.ByPlan {
				level = ""
			}
			if level != o.ByUser {
				_, err = s.db.Exec(`UPDATE users SET ssh = ? WHERE id = ?`, level, o.ClientID)
				defer func() { go s.applyAccess(context.WithoutCancel(r.Context()), false) }() // the client's other accounts
			}
			o.ByUser = level
		}
		own := ""
		if in.Mode != o.allowed() {
			own = in.Mode
		}
		if err == nil {
			_, err = s.db.Exec(`UPDATE sysusers SET ssh_own = ? WHERE id = ?`, own, o.ID)
		}
		if err != nil {
			s.audit(r, u, "ssh.access", owner, false, "applied, not recorded: "+err.Error())
			apiError(w, 500, "internal")
			return
		}
	}
	details, ftp := in.Mode, false
	if pass != "" && in.Mode != "none" {
		details += ", password set"
		// The FTP account of the same name keeps the same password.
		if ftp = mainFTP(s.db, o.ID, owner, auth.SHA512Crypt(pass), !hadPass); ftp {
			s.refreshFTP(r.Context())
			ftp = s.ftpStatus(r.Context()).Installed
		}
	}
	s.audit(r, u, "ssh.access", owner, true, details)
	res := map[string]any{"ok": true, "port": s.fwStatus(r.Context()).SSHPorts[0], "ftp": ftp}
	if in.Generate && in.Mode != "none" {
		res["password"] = pass
	}
	writeJSON(w, 200, res)
}

func validAccessPassword(p string) bool {
	return len(p) >= 10 && len(p) <= 128 && !strings.ContainsAny(p, ":\n\r\x00")
}

// keptAccessUpdate changes the keys and the password of an account that was
// here before the panel. It may have a command line, so only an administrator
// decides who gets in.
func (s *Server) keptAccessUpdate(w http.ResponseWriter, r *http.Request, u *User, owner, pass string, generate bool, keys []string) {
	if !u.IsAdmin() {
		apiError(w, 409, "owner_kept")
		return
	}
	if pass != "" && !validAccessPassword(pass) {
		apiError(w, 400, "invalid_db_password")
		return
	}
	if generate {
		pass = genPassword()
	}
	accessMu.Lock()
	defer accessMu.Unlock()
	var k agent.KeptAccess
	if err := s.agent.Call(r.Context(), "ssh.kept", agent.KeptAccessParams{Owner: owner, Set: true, Password: pass, Keys: keys}, &k); err != nil {
		s.audit(r, u, "ssh.access", owner, false, err.Error())
		if strings.Contains(err.Error(), "invalid public key") {
			apiError(w, 400, "invalid_key")
			return
		}
		apiError(w, 500, "agent_error", err.Error())
		return
	}
	details := "keys: " + strconv.Itoa(len(k.Keys))
	if pass != "" {
		details += ", password set"
	}
	s.audit(r, u, "ssh.access", owner, true, details)
	res := map[string]any{"ok": true, "port": s.fwStatus(r.Context()).SSHPorts[0], "ftp": false}
	if generate {
		res["password"] = pass
	}
	writeJSON(w, 200, res)
}

// ---------------------------------------------------------------- cron

type CronJob struct {
	ID        int64  `json:"id"`
	Owner     string `json:"owner"`
	Schedule  string `json:"schedule"`
	Command   string `json:"command"`
	Comment   string `json:"comment"`
	Enabled   bool   `json:"enabled"`
	LastRunAt *int64 `json:"last_run_at"`
	LastExit  *int64 `json:"last_exit"`
}

const cronCols = `c.id, su.name, c.schedule, c.command, c.comment, c.enabled, c.last_run_at, c.last_exit FROM cron_jobs c JOIN sysusers su ON su.id = c.sysuser_id `

func scanCron(row interface{ Scan(...any) error }) (*CronJob, error) {
	var j CronJob
	var lr, le sql.NullInt64
	if err := row.Scan(&j.ID, &j.Owner, &j.Schedule, &j.Command, &j.Comment, &j.Enabled, &lr, &le); err != nil {
		return nil, err
	}
	if lr.Valid {
		j.LastRunAt = &lr.Int64
	}
	if le.Valid {
		j.LastExit = &le.Int64
	}
	return &j, nil
}

var cronMu sync.Mutex

// cronEditMu covers a whole edit (the database, the crontab, a rollback):
// one request's rollback cannot undo another's change.
var cronEditMu sync.Mutex

// applyCron writes an owner's whole crontab from the database.
func (s *Server) applyCron(r *http.Request, owner string) error {
	return s.applyCronCtx(r.Context(), owner)
}

func (s *Server) applyCronCtx(ctx context.Context, owner string) error {
	cronMu.Lock()
	defer cronMu.Unlock()
	rows, err := s.db.Query(`SELECT `+cronCols+`WHERE su.name = ? ORDER BY c.id`, owner)
	if err != nil {
		return err
	}
	off := s.inTrash("sysusers", "name", owner) // an owner in the trash runs nothing
	var jobs []agent.CronJob
	for rows.Next() {
		j, err := scanCron(rows)
		if err != nil {
			rows.Close()
			return fmt.Errorf("reading cron jobs: %w", err)
		}
		jobs = append(jobs, agent.CronJob{ID: j.ID, Schedule: j.Schedule, Command: j.Command, Enabled: j.Enabled && !off})
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return fmt.Errorf("reading cron jobs: %w", err)
	}
	return s.agent.CallTimeout(ctx, time.Minute, "cron.apply", agent.CronParams{Owner: owner, Jobs: jobs}, nil)
}

func (s *Server) handleCron(w http.ResponseWriter, r *http.Request) {
	owners := s.visibleOwners(userFrom(r))
	names := map[string]bool{}
	for _, o := range owners {
		names[o.Name] = true
	}
	rows, err := s.db.Query(`SELECT ` + cronCols + `ORDER BY su.name, c.id`)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	defer rows.Close()
	list := []*CronJob{}
	for rows.Next() {
		if j, err := scanCron(rows); err == nil && names[j.Owner] {
			list = append(list, j)
		}
	}
	writeJSON(w, 200, map[string]any{"jobs": list, "owners": owners})
}

type cronInput struct {
	Owner    string `json:"owner"`
	Schedule string `json:"schedule"`
	Command  string `json:"command"`
	Comment  string `json:"comment"`
	Enabled  *bool  `json:"enabled"`
}

func (in *cronInput) check(w http.ResponseWriter) bool {
	in.Schedule = strings.Join(strings.Fields(in.Schedule), " ")
	in.Command = strings.TrimSpace(in.Command)
	switch {
	case !agent.ValidCronSchedule(in.Schedule):
		apiError(w, 400, "invalid_schedule")
	case !agent.ValidCronCommand(in.Command):
		apiError(w, 400, "invalid_command")
	case len(in.Comment) > 200:
		apiError(w, 400, "bad_request")
	default:
		return true
	}
	return false
}

func (s *Server) cronFor(w http.ResponseWriter, r *http.Request) (*CronJob, bool) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	j, err := scanCron(s.db.QueryRow(`SELECT `+cronCols+`WHERE c.id = ?`, id))
	if err == nil {
		for _, o := range s.visibleOwners(userFrom(r)) {
			if o.Name == j.Owner {
				return j, true
			}
		}
	}
	apiError(w, 404, "not_found")
	return nil, false
}

func (s *Server) handleCronCreate(w http.ResponseWriter, r *http.Request) {
	var in cronInput
	if !readJSON(w, r, &in) || !in.check(w) {
		return
	}
	if err := s.checkLimit(userFrom(r), "cron"); err != nil {
		limitError(w, err)
		return
	}
	r.SetPathValue("owner", in.Owner)
	owner, ok := s.ownerFor(w, r)
	if !ok {
		return
	}
	enabled := in.Enabled == nil || *in.Enabled
	cronEditMu.Lock()
	defer cronEditMu.Unlock()
	res, err := s.db.Exec(`INSERT INTO cron_jobs (sysuser_id, schedule, command, comment, enabled) SELECT id, ?, ?, ?, ? FROM sysusers WHERE name = ?`,
		in.Schedule, in.Command, in.Comment, enabled, owner)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	id, _ := res.LastInsertId()
	if err := s.applyCron(r, owner); err != nil {
		_, _ = s.db.Exec(`DELETE FROM cron_jobs WHERE id = ?`, id)
		apiError(w, 500, "agent_error", err.Error())
		return
	}
	s.audit(r, userFrom(r), "cron.create", owner, true, in.Schedule+" "+in.Command)
	writeJSON(w, 201, map[string]int64{"id": id})
}

func (s *Server) handleCronUpdate(w http.ResponseWriter, r *http.Request) {
	j, ok := s.cronFor(w, r)
	if !ok {
		return
	}
	in := cronInput{Schedule: j.Schedule, Command: j.Command, Comment: j.Comment}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Owner != "" && in.Owner != j.Owner {
		apiError(w, 400, "bad_request")
		return
	}
	if !in.check(w) {
		return
	}
	cronEditMu.Lock()
	defer cronEditMu.Unlock()
	// Read again under the lock: the rollback restores what was there.
	j, err := scanCron(s.db.QueryRow(`SELECT `+cronCols+`WHERE c.id = ?`, j.ID))
	if err != nil {
		apiError(w, 404, "not_found")
		return
	}
	enabled := j.Enabled
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	if _, err := s.db.Exec(`UPDATE cron_jobs SET schedule = ?, command = ?, comment = ?, enabled = ? WHERE id = ?`, in.Schedule, in.Command, in.Comment, enabled, j.ID); err != nil {
		apiError(w, 500, "internal")
		return
	}
	if err := s.applyCron(r, j.Owner); err != nil {
		_, _ = s.db.Exec(`UPDATE cron_jobs SET schedule = ?, command = ?, comment = ?, enabled = ? WHERE id = ?`, j.Schedule, j.Command, j.Comment, j.Enabled, j.ID)
		apiError(w, 500, "agent_error", err.Error())
		return
	}
	s.audit(r, userFrom(r), "cron.update", j.Owner, true, in.Schedule+" "+in.Command)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleCronDelete(w http.ResponseWriter, r *http.Request) {
	j, ok := s.cronFor(w, r)
	if !ok {
		return
	}
	cronEditMu.Lock()
	defer cronEditMu.Unlock()
	if _, err := s.db.Exec(`DELETE FROM cron_jobs WHERE id = ?`, j.ID); err != nil {
		apiError(w, 500, "internal")
		return
	}
	if err := s.applyCron(r, j.Owner); err != nil {
		// The crontab still runs it: keep it in the panel, to delete again.
		_, _ = s.db.Exec(`INSERT INTO cron_jobs (id, sysuser_id, schedule, command, comment, enabled) SELECT ?, id, ?, ?, ?, ? FROM sysusers WHERE name = ?`,
			j.ID, j.Schedule, j.Command, j.Comment, j.Enabled, j.Owner)
		apiError(w, 500, "agent_error", err.Error())
		return
	}
	s.audit(r, userFrom(r), "cron.delete", j.Owner, true, j.Schedule+" "+j.Command)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleCronRun(w http.ResponseWriter, r *http.Request) {
	j, ok := s.cronFor(w, r)
	if !ok {
		return
	}
	var res struct {
		Output   string `json:"output"`
		ExitCode int    `json:"exit_code"`
		TimedOut bool   `json:"timed_out"`
		MS       int64  `json:"ms"`
	}
	if err := s.agent.CallTimeout(r.Context(), 90*time.Second, "cron.run", agent.CronRunParams{Owner: j.Owner, Command: j.Command}, &res); err != nil {
		apiError(w, 500, "agent_error", err.Error())
		return
	}
	_, _ = s.db.Exec(`UPDATE cron_jobs SET last_run_at = unixepoch(), last_exit = ? WHERE id = ?`, res.ExitCode, j.ID)
	s.audit(r, userFrom(r), "cron.run", j.Owner, res.ExitCode == 0, j.Command)
	writeJSON(w, 200, res)
}
