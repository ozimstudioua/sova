package panel

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"sova/internal/agent"
	"sova/internal/auth"
)

type FTPAccount struct {
	ID        int64  `json:"id"`
	Login     string `json:"login"`
	OwnerID   int64  `json:"owner_id"`
	Owner     string `json:"owner"`
	Dir       string `json:"dir"`
	Enabled   bool   `json:"enabled"`
	Comment   string `json:"comment"`
	CreatedAt int64  `json:"created_at"`
	hash      string
	blocked   bool // the user it belongs to is
}

const ftpCols = `f.id, f.login, f.sysuser_id, u.name, f.dir, f.enabled, f.comment, f.created_at, f.password_hash,
	COALESCE((SELECT x.status = 'disabled' FROM users x WHERE x.id = u.panel_user_id), 0) OR u.trashed FROM ftp_accounts f JOIN sysusers u ON u.id = f.sysuser_id `

func scanFTP(row interface{ Scan(...any) error }) (*FTPAccount, error) {
	var a FTPAccount
	err := row.Scan(&a.ID, &a.Login, &a.OwnerID, &a.Owner, &a.Dir, &a.Enabled, &a.Comment, &a.CreatedAt, &a.hash, &a.blocked)
	return &a, err
}

func (s *Server) ftpStatus(ctx context.Context) agent.FTPStatus {
	var st agent.FTPStatus
	_ = s.agent.Call(ctx, "ftp.status", nil, &st)
	return st
}

var ftpMu sync.Mutex

// applyFTP sends every account to the agent, which rewrites the database.
func (s *Server) applyFTP(ctx context.Context) error { return s.applyFTPIf(ctx, true) }

// applyFTPIf leaves the server alone when it has these very accounts, unless
// always is set.
func (s *Server) applyFTPIf(ctx context.Context, always bool) error {
	ftpMu.Lock()
	defer ftpMu.Unlock()
	rows, err := s.db.Query(`SELECT ` + ftpCols + `ORDER BY f.login`)
	if err != nil {
		return err
	}
	spec := agent.FTPSpec{Accounts: []agent.FTPAccount{}}
	// A row that cannot be read stops the apply: half a list would remove
	// the accounts left out.
	for rows.Next() {
		a, err := scanFTP(rows)
		if err != nil {
			rows.Close()
			return fmt.Errorf("reading FTP accounts: %w", err)
		}
		spec.Accounts = append(spec.Accounts, agent.FTPAccount{Login: a.Login, Owner: a.Owner, Dir: a.Dir, Hash: a.hash, Enabled: a.Enabled && !a.blocked})
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return fmt.Errorf("reading FTP accounts: %w", err)
	}
	b, _ := json.Marshal(spec)
	sum := sha256.Sum256(b)
	if !always && sum == s.ftpApplied {
		return nil
	}
	s.ftpApplied = [32]byte{}
	if err := s.agent.CallTimeout(ctx, 2*time.Minute, "ftp.apply", spec, nil); err != nil {
		return err
	}
	s.ftpApplied = sum
	return nil
}

// retryFTP applies the accounts if the last try did not reach the server.
func (s *Server) retryFTP(ctx context.Context) {
	if s.ftpStatus(ctx).Installed {
		if err := s.applyFTPIf(ctx, false); err != nil {
			s.log.Warn("ftp", "err", err)
		}
	}
}

// ownerFor finds an owner account the user may use.
func (s *Server) ftpOwner(u *User, id int64) (string, bool) {
	var name string
	var link sql.NullInt64
	if s.db.QueryRow(`SELECT name, panel_user_id FROM sysusers WHERE id = ? AND trashed = 0`, id).Scan(&name, &link) != nil {
		return "", false
	}
	if !u.IsAdmin() && (!link.Valid || link.Int64 != u.ID) {
		return "", false
	}
	return name, true
}

func (s *Server) handleFTP(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	where, args := "WHERE u.trashed = 0 ", []any{}
	if !u.IsAdmin() {
		where, args = "WHERE u.trashed = 0 AND u.panel_user_id = ? ", []any{u.ID}
	}
	rows, err := s.db.Query(`SELECT `+ftpCols+where+`ORDER BY f.login`, args...)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	list := []*FTPAccount{}
	for rows.Next() {
		if a, err := scanFTP(rows); err == nil {
			list = append(list, a)
		}
	}
	rows.Close()
	// Owners with their sites' folders, for the form.
	type owner struct {
		ID    int64    `json:"id"`
		Name  string   `json:"name"`
		Sites []string `json:"sites"`
	}
	owners := []*owner{}
	orows, _ := s.db.Query(`SELECT id, name FROM sysusers `+strings.ReplaceAll(where, "u.", "")+`ORDER BY name`, args...)
	for orows != nil && orows.Next() {
		var o owner
		if orows.Scan(&o.ID, &o.Name) == nil {
			o.Sites = []string{}
			owners = append(owners, &o)
		}
	}
	if orows != nil {
		orows.Close()
	}
	for _, o := range owners {
		srows, _ := s.db.Query(`SELECT doc_root FROM sites WHERE sysuser_id = ? AND trashed = 0 ORDER BY domain`, o.ID)
		for srows != nil && srows.Next() {
			var d string
			if srows.Scan(&d) == nil {
				o.Sites = append(o.Sites, "www/"+d)
			}
		}
		if srows != nil {
			srows.Close()
		}
	}
	host := r.Host
	if h, _, ok := strings.Cut(host, ":"); ok && !strings.Contains(h, "[") {
		host = h
	}
	writeJSON(w, 200, map[string]any{"status": s.ftpStatus(r.Context()), "accounts": list, "owners": owners,
		"host": host, "passive": agent.FTPPassive})
}

func (s *Server) handleFTPInstall(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	id, _ := s.enqueue("ftp.install", nil, u, "Pure-FTPd", nil)
	s.audit(r, u, "ftp.install", "", true, "")
	writeJSON(w, 202, map[string]int64{"task_id": id})
}

func (s *Server) taskFTPInstall(ctx context.Context, logf func(string, ...any)) error {
	logf("installing Pure-FTPd")
	if err := s.agent.CallTimeout(ctx, 30*time.Minute, "ftp.install", nil, nil); err != nil {
		return err
	}
	s.openFirewall(ctx, "tcp", "21,"+agent.FTPPassive, "FTP", logf)
	return s.applyFTP(ctx)
}

func (s *Server) handleFTPSave(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Login    string `json:"login"`
		OwnerID  int64  `json:"owner_id"`
		Dir      string `json:"dir"`
		Password string `json:"password"`
		Enabled  bool   `json:"enabled"`
		Comment  string `json:"comment"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	u := userFrom(r)
	if !s.ftpStatus(r.Context()).Installed {
		apiError(w, 409, "ftp_not_installed")
		return
	}
	in.Login = strings.ToLower(strings.TrimSpace(in.Login))
	in.Dir = strings.Trim(strings.TrimSpace(in.Dir), "/")
	in.Comment = strings.TrimSpace(in.Comment)
	if len(in.Comment) > 200 {
		in.Comment = in.Comment[:200]
	}
	owner, ok := s.ftpOwner(u, in.OwnerID)
	if !ok {
		apiError(w, 400, "invalid_owner")
		return
	}
	if !agent.ValidFTPDir(in.Dir) {
		apiError(w, 400, "invalid_ftp_dir")
		return
	}
	if err := s.agent.Call(r.Context(), "ftp.check_dir", agent.FTPDirParams{Owner: owner, Dir: in.Dir}, nil); err != nil {
		apiError(w, 400, "invalid_ftp_dir", err.Error())
		return
	}
	var id int64
	if v := r.PathValue("id"); v != "" {
		id, _ = strconv.ParseInt(v, 10, 64)
		a, err := scanFTP(s.db.QueryRow(`SELECT `+ftpCols+`WHERE f.id = ?`, id))
		if err != nil {
			apiError(w, 404, "not_found")
			return
		}
		if _, ok := s.ftpOwner(u, a.OwnerID); !ok {
			apiError(w, 404, "not_found")
			return
		}
		hash := a.hash
		if in.Password != "" {
			if len(in.Password) < 8 || len(in.Password) > 128 {
				apiError(w, 400, "password_short")
				return
			}
			hash = auth.SHA512Crypt(in.Password)
		} else if in.Enabled && hash == revokedHash {
			apiError(w, 400, "ftp_needs_password")
			return
		}
		_, _ = s.db.Exec(`UPDATE ftp_accounts SET sysuser_id=?, dir=?, password_hash=?, enabled=?, comment=? WHERE id=?`,
			in.OwnerID, in.Dir, hash, in.Enabled, in.Comment, id)
		s.audit(r, u, "ftp.update", a.Login, true, "")
	} else {
		if !agent.ValidFTPLogin(in.Login) {
			apiError(w, 400, "invalid_ftp_login")
			return
		}
		if len(in.Password) < 8 || len(in.Password) > 128 {
			apiError(w, 400, "password_short")
			return
		}
		if err := s.checkLimit(u, "ftp"); err != nil {
			limitError(w, err)
			return
		}
		res, err := s.db.Exec(`INSERT INTO ftp_accounts (login, sysuser_id, dir, password_hash, enabled, comment) VALUES (?,?,?,?,?,?)`,
			in.Login, in.OwnerID, in.Dir, auth.SHA512Crypt(in.Password), in.Enabled, in.Comment)
		if err != nil {
			apiError(w, 409, "ftp_login_taken")
			return
		}
		id, _ = res.LastInsertId()
		s.audit(r, u, "ftp.create", in.Login, true, owner+"/"+in.Dir)
	}
	if err := s.applyFTP(r.Context()); err != nil {
		apiError(w, 502, "agent_error", err.Error())
		return
	}
	writeJSON(w, 200, map[string]int64{"id": id})
}

func (s *Server) handleFTPDelete(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	u := userFrom(r)
	a, err := scanFTP(s.db.QueryRow(`SELECT `+ftpCols+`WHERE f.id = ?`, id))
	if err == nil {
		if _, ok := s.ftpOwner(u, a.OwnerID); !ok {
			err = errors.New("not yours")
		}
	}
	if err != nil {
		apiError(w, 404, "not_found")
		return
	}
	_, _ = s.db.Exec(`DELETE FROM ftp_accounts WHERE id = ?`, id)
	if err := s.applyFTP(r.Context()); err != nil {
		apiError(w, 502, "agent_error", err.Error())
		return
	}
	s.audit(r, u, "ftp.delete", a.Login, true, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// refreshFTP rewrites the accounts after a site or owner is gone, so none
// points at a removed folder.
func (s *Server) refreshFTP(ctx context.Context) {
	if s.ftpStatus(ctx).Installed {
		if err := s.applyFTP(ctx); err != nil {
			s.log.Warn("ftp", "err", err)
		}
	}
}
