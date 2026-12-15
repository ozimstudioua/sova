package panel

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"sync"
	"time"

	"sova/internal/agent"
	"sova/internal/auth"
)

// How far a client may go over SSH: not at all, files only (SFTP), or a
// command line. The plan says it; an administrator may say otherwise for one
// user; the client may keep less for an owner account, never more.
// Owner accounts of administrators, or of nobody, are set one by one.

const defaultAccess = "sftp"

var accessRank = map[string]int{"none": 0, "sftp": 1, "shell": 2}

func validAccess(m string) bool { _, ok := accessRank[m]; return ok }

// accessMu keeps the record and the server in step: one change at a time.
var accessMu sync.Mutex

type ownerAccess struct {
	ID       int64
	Name     string
	Mode     string
	Keys     string
	Own      string // the client's own lower choice, "" if none
	HasPass  bool
	Init     string // the first password's hash, waiting for the account
	ClientID int64  // 0: an administrator's or nobody's
	Client   string
	ByUser   string // the administrator's choice for the user, "" as in the plan
	ByPlan   string // the plan's level, or the default without a plan
	Disabled bool   // the user it belongs to is blocked
	Held     string // the mode it had before that, "" if not held
	Revoke   bool   // its user is gone: what they knew must stop working
	Error    string // why the last try to bring the server in step failed
}

// allowed is the most the owner's client may have.
func (o *ownerAccess) allowed() string {
	switch {
	case o.ClientID == 0:
		return "shell"
	case o.ByUser != "":
		return o.ByUser
	}
	return o.ByPlan
}

// wanted is the mode the server should have for a client's owner account.
func (o *ownerAccess) wanted() string {
	max := o.allowed()
	if o.Own != "" && accessRank[o.Own] < accessRank[max] {
		return o.Own
	}
	return max
}

// target is what the server should have now: wanted, unless the user is
// blocked or gone.
func (o *ownerAccess) target() string {
	switch {
	case o.Revoke || o.Disabled:
		return "none"
	case o.ClientID != 0:
		return o.wanted()
	case o.Held != "":
		return o.Held
	}
	return o.Mode
}

// closing: the server lets more in than it should.
func (o *ownerAccess) closing() bool {
	return o.Revoke || accessRank[o.target()] < accessRank[o.Mode]
}

func (o *ownerAccess) inStep() bool {
	return !o.Revoke && o.target() == o.Mode && (o.Held == "" || o.Disabled)
}

const ownerAccessCols = `o.id, o.name, o.ssh_mode, o.ssh_keys, o.ssh_own, o.ssh_pass, o.ssh_init, COALESCE(u.id, 0), COALESCE(u.login, ''), COALESCE(u.ssh, ''), COALESCE(p.ssh, '` + defaultAccess + `'),
	COALESCE((SELECT x.status = 'disabled' FROM users x WHERE x.id = o.panel_user_id), 0) OR o.trashed, o.ssh_held, o.ssh_revoke, o.ssh_error
	FROM sysusers o LEFT JOIN users u ON u.id = o.panel_user_id AND u.role = 'user' LEFT JOIN hosting_plans p ON p.id = u.plan_id `

func scanOwnerAccess(row interface{ Scan(...any) error }) (*ownerAccess, error) {
	var o ownerAccess
	err := row.Scan(&o.ID, &o.Name, &o.Mode, &o.Keys, &o.Own, &o.HasPass, &o.Init, &o.ClientID, &o.Client, &o.ByUser, &o.ByPlan,
		&o.Disabled, &o.Held, &o.Revoke, &o.Error)
	return &o, err
}

func (s *Server) ownerAccess(name string) (*ownerAccess, error) {
	return scanOwnerAccess(s.db.QueryRow(`SELECT `+ownerAccessCols+`WHERE o.name = ?`, name))
}

func keyLines(keys string) []string {
	list := []string{}
	for _, l := range strings.Split(keys, "\n") {
		if l != "" {
			list = append(list, l)
		}
	}
	return list
}

// setAccess changes the owner on the server, then the record. hash and
// password are optional; without them the password stays as it is.
func (s *Server) setAccess(ctx context.Context, o *ownerAccess, mode, password, hash string, keys []string) error {
	if mode == "none" {
		keys = nil
	}
	p := agent.SSHAccessParams{Owner: o.Name, Mode: mode, Password: password, PasswordHash: hash, Keys: keys,
		Unlock: o.Held != "" && o.HasPass, End: accessRank[mode] < accessRank[o.Mode]}
	if err := s.agent.CallTimeout(ctx, 2*time.Minute, "ssh.access", p, nil); err != nil {
		return err
	}
	pass := o.HasPass || password != "" || hash != ""
	if mode == "none" { // the server locks the account and drops its keys
		pass, keys = false, nil
	}
	_, err := s.db.Exec(`UPDATE sysusers SET ssh_mode = ?, ssh_keys = ?, ssh_pass = ?, ssh_init = '', ssh_held = '', ssh_revoke = 0, ssh_error = '' WHERE id = ?`,
		mode, strings.Join(keys, "\n"), pass, o.ID)
	if err == nil {
		o.Mode, o.Keys, o.HasPass, o.Init, o.Held, o.Revoke, o.Error = mode, strings.Join(keys, "\n"), pass, "", "", false, ""
	}
	return err
}

// holdAccess closes the account of a blocked user. The keys and the password
// stay on record, to come back with the user.
func (s *Server) holdAccess(ctx context.Context, o *ownerAccess) error {
	if err := s.agent.CallTimeout(ctx, 2*time.Minute, "ssh.access", agent.SSHAccessParams{Owner: o.Name, Mode: "none"}, nil); err != nil {
		return err
	}
	_, err := s.db.Exec(`UPDATE sysusers SET ssh_held = CASE WHEN ssh_held = '' THEN ssh_mode ELSE ssh_held END, ssh_mode = 'none', ssh_error = '' WHERE id = ?`, o.ID)
	return err
}

// applyAccess brings the owner accounts to what their users and plans allow
// now. What fails is kept on record and tried again by accessLoop; retry
// leaves out what only gives more and has not failed yet, which belongs to
// whoever is at it (a new account, a move).
func (s *Server) applyAccess(ctx context.Context, retry bool) {
	accessMu.Lock()
	defer accessMu.Unlock()
	rows, err := s.db.Query(`SELECT ` + ownerAccessCols + `WHERE o.ssh_init = '' ORDER BY o.id`)
	if err != nil {
		s.log.Warn("ssh access", "err", err)
		return
	}
	var list []*ownerAccess
	for rows.Next() {
		o, err := scanOwnerAccess(rows)
		if err != nil {
			s.log.Warn("ssh access", "err", err)
			continue
		}
		if agent.KeptOwner(o.Name) {
			continue // signs in as it did before the panel
		}
		if !o.inStep() && (!retry || o.closing() || o.Held != "" || o.Error != "") {
			list = append(list, o)
		} else if o.inStep() && o.Error != "" {
			_, _ = s.db.Exec(`UPDATE sysusers SET ssh_error = '' WHERE id = ?`, o.ID)
		}
	}
	if err := rows.Err(); err != nil {
		s.log.Warn("ssh access", "err", err)
	}
	rows.Close()
	for _, o := range list {
		closing := o.closing()
		var err error
		if o.Disabled && !o.Revoke {
			err = s.holdAccess(ctx, o)
		} else {
			err = s.setAccess(ctx, o, o.target(), "", "", keyLines(o.Keys))
			if err == nil && !o.inStep() {
				// Closed for the former client: the new one has the level,
				// and sets a password of their own.
				err = s.setAccess(ctx, o, o.target(), "", "", nil)
			}
		}
		if err == nil {
			continue
		}
		s.log.Warn("ssh access", "owner", o.Name, "err", err)
		msg := strings.TrimSpace(err.Error())
		_, _ = s.db.Exec(`UPDATE sysusers SET ssh_error = ? WHERE id = ?`, cutRunes(msg, 500), o.ID)
		if closing && o.Error == "" { // told once
			s.notify(notice{Cat: "security", Admins: true, Text: func(l string) string {
				return tr(l, "security.access_open", esc(o.Name), esc(cutRunes(msg, 300)))
			}})
		}
	}
}

// accessChanged puts in force what happened to a user: blocked, let in
// again, deleted, or with another account now.
func (s *Server) accessChanged(ctx context.Context) {
	s.applyAccess(ctx, false)
	s.refreshFTP(ctx)
	_, _ = s.syncRemote(ctx, false)
}

// accessLoop finishes what did not work at once: the agent was away, the
// panel was stopped halfway.
func (s *Server) accessLoop(ctx context.Context) {
	t := time.NewTimer(20 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		s.applyAccess(ctx, true)
		s.retryFTP(ctx)
		_, _ = s.syncRemote(ctx, false)
		t.Reset(5 * time.Minute)
	}
}

// handleAccessPending lists the accounts the server still lets in further
// than it should, or where the last change failed.
func (s *Server) handleAccessPending(w http.ResponseWriter, r *http.Request) {
	type row struct {
		Owner string `json:"owner"`
		Login string `json:"login"`
		Mode  string `json:"mode"`   // what the server has
		Want  string `json:"wanted"` // what it should have
		Error string `json:"error"`
	}
	rows, err := s.db.Query(`SELECT ` + ownerAccessCols + `WHERE o.ssh_error != '' ORDER BY o.name`)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	defer rows.Close()
	list := []row{}
	for rows.Next() {
		if o, err := scanOwnerAccess(rows); err == nil {
			list = append(list, row{o.Name, o.Client, o.Mode, o.target(), o.Error})
		}
	}
	writeJSON(w, 200, list)
}

// planChanged puts a plan's limits in force for those who have it.
func (s *Server) planChanged(ctx context.Context) {
	s.applyQuotas(ctx)
	s.applyAccess(ctx, false)
}

// revokedHash fits no password (see migration 044).
const revokedHash = "$6$revoked$......................................................................................"

// mainFTP gives the owner the FTP account of the same name, with the same
// password; create is false to change only one that is there. It reports
// whether the owner has it. It works once the FTP server is installed.
func mainFTP(db interface {
	Exec(string, ...any) (sql.Result, error)
}, ownerID int64, owner, hash string, create bool) bool {
	if !agent.ValidFTPLogin(owner) {
		return false
	}
	res, err := db.Exec(`UPDATE ftp_accounts SET enabled = CASE WHEN password_hash = ? THEN 1 ELSE enabled END, password_hash = ? WHERE login = ? AND sysuser_id = ?`,
		revokedHash, hash, owner, ownerID)
	if err != nil {
		return false
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return true
	}
	if !create {
		return false
	}
	res, err = db.Exec(`INSERT INTO ftp_accounts (login, sysuser_id, dir, password_hash, enabled, comment) VALUES (?,?,'www',?,1,'') ON CONFLICT DO NOTHING`, owner, ownerID, hash)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n > 0
}

// newOwnerAccess prepares a new owner's first way in, one password for SFTP
// and FTP; firstAccess turns it on once the account exists.
func newOwnerAccess(tx *sql.Tx, ownerID int64, owner string) (password string, ftp bool, err error) {
	password = genPassword()
	hash := auth.SHA512Crypt(password)
	if _, err = tx.Exec(`UPDATE sysusers SET ssh_init = ? WHERE id = ?`, hash, ownerID); err != nil {
		return "", false, err
	}
	return password, mainFTP(tx, ownerID, owner, hash, true), nil
}

// firstAccess opens a new owner's account with the password made for it.
func (s *Server) firstAccess(ctx context.Context, owner string, logf func(string, ...any)) {
	accessMu.Lock()
	defer accessMu.Unlock()
	o, err := s.ownerAccess(owner)
	if err != nil || o.Init == "" {
		return
	}
	if o.Disabled {
		return // when the user is let in again and the site applied
	}
	mode := defaultAccess
	if o.ClientID != 0 {
		mode = o.wanted()
	}
	if mode == "none" {
		_, _ = s.db.Exec(`UPDATE sysusers SET ssh_init = '' WHERE id = ?`, o.ID)
	} else if err := s.setAccess(ctx, o, mode, "", o.Init, nil); err != nil {
		// Tried again the next time a site of this owner is applied.
		logf("SFTP access: %v", err)
	} else {
		logf("SFTP access on for %s", owner)
	}
	s.refreshFTP(ctx)
}

// keepAccess records an owner's mode, set from elsewhere (a move from another
// server), as the one to hold: a shell is allowed, less is a choice.
func (s *Server) keepAccess(owner string) {
	accessMu.Lock()
	defer accessMu.Unlock()
	o, err := s.ownerAccess(owner)
	if err != nil || o.ClientID == 0 {
		return
	}
	if accessRank[o.Mode] > accessRank[o.allowed()] {
		_, _ = s.db.Exec(`UPDATE users SET ssh = ? WHERE id = ?`, o.Mode, o.ClientID)
		_, _ = s.db.Exec(`UPDATE sysusers SET ssh_own = ssh_mode WHERE panel_user_id = ? AND id <> ? AND ssh_init = ''`, o.ClientID, o.ID)
	} else if o.Mode == "sftp" && o.allowed() == "shell" {
		_, _ = s.db.Exec(`UPDATE sysusers SET ssh_own = 'sftp' WHERE id = ?`, o.ID)
	}
}
