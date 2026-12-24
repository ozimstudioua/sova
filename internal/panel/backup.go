package panel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"sova/internal/agent"
)

// Backups: storages, plans, runs and restores. What clients have of them is
// in backup_clients.go.

// ---------------------------------------------------------------- storages

type Storage struct {
	ID     int64              `json:"id"`
	Name   string             `json:"name"`
	Type   string             `json:"type"`
	Config agent.BackupTarget `json:"config"`
	Used   int                `json:"used"` // plans using it
	UserID *int64             `json:"-"`    // the client it belongs to
	Space  *StorageSpace      `json:"space,omitempty"`
	gen    string             // tells it from a later one with the same id
	raw    string             // config as stored
}

const secretMask = "••••••••"

// public hides secrets; the UI sends the mask back to keep them.
func (st Storage) public() Storage {
	c := st.Config
	for _, p := range []*string{&c.Password, &c.Key, &c.SecretKey} {
		if *p != "" {
			*p = secretMask
		}
	}
	// An account's keys are never sent, not even as a mask.
	c.ClientID, c.ClientSecret, c.RefreshToken, c.AccountID = "", "", "", ""
	st.Config = c
	return st
}

func (s *Server) storage(id int64) (*Storage, error) {
	var st Storage
	var cfg string
	var uid sql.NullInt64
	err := s.db.QueryRow(`SELECT id, name, type, config, user_id, gen, (SELECT COUNT(*) FROM backup_plans WHERE storage_id = backup_storages.id) FROM backup_storages WHERE id = ?`, id).
		Scan(&st.ID, &st.Name, &st.Type, &cfg, &uid, &st.gen, &st.Used)
	if err != nil {
		return nil, err
	}
	st.raw = cfg
	_ = json.Unmarshal([]byte(cfg), &st.Config)
	st.Config.Type = st.Type
	if uid.Valid {
		st.UserID = &uid.Int64
	}
	st.Config.PublicOnly = uid.Valid
	if st.Type == "gdrive" {
		if a := s.cloudApps(); a.GoogleID == st.Config.ClientID {
			st.Config.ClientSecret = a.GoogleSecret
		}
	}
	return &st, nil
}

// address is the part of a storage that says where archives lie. Secrets
// are left out: they may change, the place stays.
type address struct {
	Type      string `json:"type"`
	Host      string `json:"host,omitempty"`
	Port      int    `json:"port,omitempty"`
	User      string `json:"user,omitempty"`
	HostKey   string `json:"host_key,omitempty"`
	Path      string `json:"path,omitempty"`
	Endpoint  string `json:"endpoint,omitempty"`
	Region    string `json:"region,omitempty"`
	Bucket    string `json:"bucket,omitempty"`
	Prefix    string `json:"prefix,omitempty"`
	PathStyle bool   `json:"path_style,omitempty"`
	Account   string `json:"account,omitempty"` // id of the cloud account
}

func storeAddress(c agent.BackupTarget) string {
	b, _ := json.Marshal(address{c.Type, c.Host, c.Port, c.User, c.HostKey, c.Path, c.Endpoint, c.Region, c.Bucket, c.Prefix, c.PathStyle, c.AccountID})
	return string(b)
}

var errOtherAccount = errors.New("the copy lies in another cloud account than the one connected now")

// backupStorage is the storage of a run, pointed at where that run went:
// the storage's current secrets, the address recorded with the run. Runs
// from before the address was recorded use the current one.
func (s *Server) backupStorage(b *Backup) (*Storage, error) {
	st, err := s.storage(b.StorageID)
	if err != nil || b.target == "" {
		return st, err
	}
	var a address
	if json.Unmarshal([]byte(b.target), &a) != nil {
		return st, nil
	}
	c := &st.Config
	if a.Account != "" && a.Account != c.AccountID {
		return nil, errOtherAccount
	}
	if a.Type != "" {
		c.Type = a.Type
	}
	c.Host, c.Port, c.User, c.HostKey, c.Path = a.Host, a.Port, a.User, a.HostKey, a.Path
	c.Endpoint, c.Region, c.Bucket, c.Prefix, c.PathStyle = a.Endpoint, a.Region, a.Bucket, a.Prefix, a.PathStyle
	return st, nil
}

func (s *Server) storages(owner *int64) []Storage {
	rows, err := s.db.Query(`SELECT id FROM backup_storages WHERE user_id IS ? ORDER BY id`, owner)
	if err != nil {
		return nil
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	list := []Storage{}
	for _, id := range ids {
		if st, err := s.storage(id); err == nil {
			list = append(list, *st)
		}
	}
	return list
}

var hostRe = regexp.MustCompile(`^[A-Za-z0-9.-]{1,253}$|^\[?[0-9a-fA-F:.]+\]?$`)

func (s *Server) handleStorageSave(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name   string             `json:"name"`
		Config agent.BackupTarget `json:"config"`
		Trust  string             `json:"trust_host_key"` // confirm an SFTP server's key
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	c := in.Config
	u := userFrom(r)
	ugen := s.userGenOf(u.ID)
	var old *Storage
	var err error
	if r.PathValue("id") != "" {
		if old, err = s.ownStorage(u, pathID(r, "id")); err != nil || old.Type == "local" {
			apiError(w, 404, "not_found")
			return
		}
		if isCloud(old.Type) { // its account is changed by connecting again
			c = old.Config
		}
	}
	if in.Name == "" || len(in.Name) > 80 || (c.Type != "sftp" && c.Type != "s3" && (old == nil || !isCloud(old.Type))) {
		apiError(w, 400, "bad_request")
		return
	}
	if old == nil {
		if code := s.mayAddStorage(u); code != "" {
			apiError(w, 403, code)
			return
		}
	}
	if c.Type == "sftp" && (!hostRe.MatchString(c.Host) || c.Port < 0 || c.Port > 65535) {
		apiError(w, 400, "invalid_storage", "host")
		return
	}
	var id int64
	if old != nil {
		id = old.ID
		// Masked secrets keep their stored values.
		for _, p := range []struct{ in, old *string }{{&c.Password, &old.Config.Password}, {&c.Key, &old.Config.Key}, {&c.SecretKey, &old.Config.SecretKey}} {
			if *p.in == secretMask {
				*p.in = *p.old
			}
		}
		if c.Host == old.Config.Host && c.HostKey == "" {
			c.HostKey = old.Config.HostKey
		}
	}
	if in.Trust != "" {
		c.HostKey = in.Trust
	}
	c.PublicOnly = !u.IsAdmin()
	// Prove it works before saving.
	if err := s.agent.CallTimeout(r.Context(), 90*time.Second, "backup.test", c, nil); err != nil {
		if key, ok := strings.CutPrefix(err.Error(), "unknown host key: "); ok {
			apiError(w, 409, "host_key_unknown", key)
			return
		}
		apiError(w, 400, "storage_failed", err.Error())
		return
	}
	c.ClientSecret = "" // Google's is the server's setting
	cfg, _ := json.Marshal(c)
	if id == 0 {
		if id, err = s.addStorage(u, ugen, in.Name, c.Type, string(cfg)); err != nil {
			apiError(w, 500, "internal")
			return
		}
		s.audit(r, u, "backup.storage_create", in.Name, true, c.Type)
	} else {
		// The check took its time: this very storage, still theirs.
		res, err := s.db.Exec(`UPDATE backup_storages SET name = ?, type = ?, config = ? WHERE id = ? AND gen = ? AND user_id IS ? AND config = ?`,
			in.Name, c.Type, string(cfg), id, old.gen, ownerOf(u), old.raw)
		if err != nil {
			apiError(w, 500, "internal")
			return
		}
		if n, _ := res.RowsAffected(); n != 1 {
			apiError(w, 409, "storage_changed")
			return
		}
		s.audit(r, u, "backup.storage_update", in.Name, true, c.Type)
	}
	writeJSON(w, 200, map[string]int64{"id": id})
}

// addStorage records a new storage of u; ugen is the account's when the
// request came, as its id may be another one's by now.
func (s *Server) addStorage(u *User, ugen, name, kind, cfg string) (int64, error) {
	res, err := s.db.Exec(`INSERT INTO backup_storages (name, type, config, user_id) SELECT ?,?,?,? WHERE EXISTS (SELECT 1 FROM users WHERE id = ? AND gen = ?)`,
		name, kind, cfg, ownerOf(u), u.ID, ugen)
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return 0, sql.ErrNoRows
	}
	return res.LastInsertId()
}

func (s *Server) handleStorageDelete(w http.ResponseWriter, r *http.Request) {
	id := pathID(r, "id")
	st, err := s.ownStorage(userFrom(r), id)
	if err != nil || st.Type == "local" {
		apiError(w, 404, "not_found")
		return
	}
	var n int
	_ = s.db.QueryRow(`SELECT (SELECT COUNT(*) FROM backup_plans WHERE storage_id = ?) + (SELECT COUNT(*) FROM backups WHERE storage_id = ?)`, id, id).Scan(&n)
	if n > 0 {
		apiError(w, 409, "storage_in_use")
		return
	}
	// A plan or a run that came meanwhile holds it.
	res, err := s.db.Exec(`DELETE FROM backup_storages WHERE id = ? AND gen = ?`, id, st.gen)
	if err != nil {
		apiError(w, 409, "storage_in_use")
		return
	}
	if n, _ := res.RowsAffected(); n != 1 {
		apiError(w, 404, "not_found")
		return
	}
	s.audit(r, userFrom(r), "backup.storage_delete", st.Name, true, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// ---------------------------------------------------------------- plans

type Plan struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	StorageID int64  `json:"storage_id"`
	Frequency string `json:"frequency"`
	Hour      int    `json:"hour"`
	Weekday   int    `json:"weekday"`
	Keep      int    `json:"keep"`
	Sites     string `json:"sites"`
	Databases string `json:"databases"`
	Mail      string `json:"mail"`
	Docker    string `json:"docker"` // apps by name; administrators only
	Enabled   bool   `json:"enabled"`
	LastRunAt *int64 `json:"last_run_at"`
	NextRunAt *int64 `json:"next_run_at"`
	Encrypt   bool   `json:"encrypt"`
	// Incremental: only what changed goes to the storage (see backup_inc.go).
	// Set when the plan is made, for good. Every: hours, when hourly.
	Incremental bool   `json:"incremental"`
	Every       int    `json:"every"`
	CheckedAt   int64  `json:"checked_at,omitempty"`
	TriedAt     int64  `json:"tried_at,omitempty"`
	CheckError  string `json:"check_error,omitempty"`
	// A plan with a source pulls these from another server.
	SourceID       *int64   `json:"source_id"`
	RemotePaths    []string `json:"remote_paths"`
	RemoteExcludes []string `json:"remote_excludes"`
	RemoteDBs      []string `json:"remote_dbs"`
	RemoteItems    []string `json:"remote_items"` // of a server with SOVA (parseLinkPick)
	// Password is only received: empty keeps the current one.
	Password string `json:"password,omitempty"`
	password string
	userID   *int64 // the client it belongs to
	gen      string // tells it from a later one with the same id
	repo     string // where new incremental copies go
}

const planCols = `id, name, storage_id, frequency, hour, weekday, keep, sites, databases, mail, enabled, last_run_at, password,
	source_id, remote_paths, remote_excludes, remote_dbs, user_id, gen, docker, incremental, every, repo, checked_at, tried_at, check_error, remote_items FROM backup_plans `

func scanPlan(row interface{ Scan(...any) error }) (*Plan, error) {
	var p Plan
	var last, src, uid sql.NullInt64
	var paths, excl, rdbs, ritems string
	if err := row.Scan(&p.ID, &p.Name, &p.StorageID, &p.Frequency, &p.Hour, &p.Weekday, &p.Keep, &p.Sites, &p.Databases, &p.Mail, &p.Enabled, &last, &p.password,
		&src, &paths, &excl, &rdbs, &uid, &p.gen, &p.Docker,
		&p.Incremental, &p.Every, &p.repo, &p.CheckedAt, &p.TriedAt, &p.CheckError, &ritems); err != nil {
		return nil, err
	}
	if src.Valid {
		p.SourceID = &src.Int64
	}
	if uid.Valid {
		p.userID = &uid.Int64
	}
	p.RemotePaths, p.RemoteExcludes, p.RemoteDBs = nonNil(lines(paths)), nonNil(lines(excl)), nonNil(lines(rdbs))
	p.RemoteItems = nonNil(lines(ritems))
	p.Encrypt = p.password != ""
	if last.Valid {
		p.LastRunAt = &last.Int64
	}
	if next, ok := p.next(time.Now()); ok {
		n := next.Unix()
		p.NextRunAt = &n
	}
	return &p, nil
}

// next is the first scheduled time after the last run (or now).
func (p *Plan) next(now time.Time) (time.Time, bool) {
	if !p.Enabled || p.Frequency == "manual" {
		return time.Time{}, false
	}
	from := now.In(localZone())
	if p.LastRunAt != nil {
		from = unixLocal(*p.LastRunAt)
	}
	if p.Frequency == "hourly" {
		// On the hour, counted from midnight: every 6 is 0:00, 6:00, 12:00, 18:00.
		t := time.Date(from.Year(), from.Month(), from.Day(), from.Hour(), 0, 0, 0, localZone())
		for !t.After(from) || t.Hour()%max(1, p.Every) != 0 {
			t = t.Add(time.Hour)
		}
		return t, true
	}
	t := time.Date(from.Year(), from.Month(), from.Day(), p.Hour, 0, 0, 0, localZone())
	for !t.After(from) || (p.Frequency == "weekly" && int(t.Weekday()) != p.Weekday) {
		t = t.AddDate(0, 0, 1)
	}
	return t, true
}

var selectionRe = regexp.MustCompile(`^(all|none|[0-9]+(,[0-9]+){0,500})$`)

func validDockerSel(sel string) bool {
	if sel == "all" || sel == "none" {
		return true
	}
	return len(sel) < 10000 && !slices.ContainsFunc(strings.Split(sel, ","), func(n string) bool { return !agent.ValidDockerApp(n) })
}

func (s *Server) plansOf(owner *int64) []*Plan {
	return s.planList(`WHERE user_id IS ? ORDER BY id`, owner)
}

func (s *Server) planList(where string, args ...any) []*Plan {
	rows, err := s.db.Query(`SELECT `+planCols+where, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	list := []*Plan{}
	for rows.Next() {
		if p, err := scanPlan(rows); err == nil {
			list = append(list, p)
		}
	}
	return list
}

func (s *Server) handlePlanSave(w http.ResponseWriter, r *http.Request) {
	var p Plan
	if !readJSON(w, r, &p) {
		return
	}
	p.Name = strings.TrimSpace(p.Name)
	u := userFrom(r)
	id := pathID(r, "id")
	var old *Plan
	if r.PathValue("id") != "" {
		var err error
		if old, err = s.ownPlan(u, id); err != nil {
			apiError(w, 404, "not_found")
			return
		}
	}
	if !u.IsAdmin() {
		p.SourceID = nil // other servers are the administrators'
		p.Docker = "none"
	}
	if p.SourceID != nil && *p.SourceID > 0 {
		src, err := s.source(*p.SourceID)
		if err != nil {
			apiError(w, 400, "invalid_plan")
			return
		}
		if src.Config.Type == linkSource {
			p.RemotePaths, p.RemoteDBs = nil, nil
			if !p.Incremental && (old == nil || !old.Incremental) {
				apiError(w, 400, "backup_link_inc")
				return
			}
			err = checkLinkPlan(&p)
		} else {
			p.RemoteItems = nil
			err = checkRemotePlan(&p)
		}
		if err != nil {
			apiError(w, 400, "invalid_pull", err.Error())
			return
		}
		p.Sites, p.Databases, p.Mail, p.Docker = "none", "none", "none", "none"
	} else {
		p.SourceID, p.RemotePaths, p.RemoteExcludes, p.RemoteDBs, p.RemoteItems = nil, nil, nil, nil, nil
	}
	if p.Docker == "" { // a program that does not know the field
		p.Docker = "none"
		if old != nil {
			p.Docker = old.Docker
		}
	}
	if old != nil { // a plan stays of the kind it was made
		p.Incremental = old.Incremental
	}
	if p.Every == 0 {
		p.Every = 1
		if old != nil {
			p.Every = old.Every
		}
	}
	remote := p.SourceID != nil
	st, err := s.storageFor(ownerOf(u), p.StorageID)
	if err != nil || p.Name == "" || len(p.Name) > 80 ||
		(p.Frequency != "daily" && p.Frequency != "weekly" && p.Frequency != "manual" && !(p.Frequency == "hourly" && p.Incremental)) ||
		p.Every < 1 || p.Every > 12 || 24%p.Every != 0 ||
		p.Hour < 0 || p.Hour > 23 || p.Weekday < 0 || p.Weekday > 6 || p.Keep < 1 || p.Keep > 365 ||
		!selectionRe.MatchString(p.Sites) || !selectionRe.MatchString(p.Databases) || !selectionRe.MatchString(p.Mail) || !validDockerSel(p.Docker) ||
		(!remote && p.Sites == "none" && p.Databases == "none" && p.Mail == "none" && p.Docker == "none") {
		apiError(w, 400, "invalid_plan")
		return
	}
	if p.Incremental {
		if code := checkIncPlan(u, &p, st); code != "" {
			apiError(w, 400, code)
			return
		}
	}
	if !u.IsAdmin() {
		if code := s.checkClientPlan(u, &p, st, id); code != "" {
			apiError(w, 403, code)
			return
		}
	}
	// The password: a new one, the current one kept, or none.
	pw := ""
	if p.Encrypt {
		pw = p.Password
		if pw == "" && old != nil {
			pw = old.password
		}
		if len(pw) < agent.MinBackupPassword || len(pw) > 200 {
			apiError(w, 400, "backup_password_short")
			return
		}
	}
	if p.Incremental {
		if strings.TrimSpace(pw) != pw || strings.ContainsAny(pw, "\r\n") {
			apiError(w, 400, "backup_password_spaces")
			return
		}
		// Another storage or password is another repository; the copies made
		// before stay in theirs.
		if p.repo = newIncRepo(); old != nil && old.repo != "" && old.StorageID == p.StorageID && old.password == pw {
			p.repo = old.repo
		}
	}
	if old != nil {
		res, err := s.db.Exec(`UPDATE backup_plans SET name=?, storage_id=?, frequency=?, hour=?, weekday=?, keep=?, sites=?, databases=?, mail=?, enabled=?, password=?,
			source_id=?, remote_paths=?, remote_excludes=?, remote_dbs=?, docker=?, every=?, repo=?, remote_items=? WHERE id=? AND gen=?`,
			p.Name, p.StorageID, p.Frequency, p.Hour, p.Weekday, p.Keep, p.Sites, p.Databases, p.Mail, p.Enabled, pw,
			p.SourceID, strings.Join(p.RemotePaths, "\n"), strings.Join(p.RemoteExcludes, "\n"), strings.Join(p.RemoteDBs, "\n"), p.Docker, p.Every, p.repo, strings.Join(p.RemoteItems, "\n"), id, old.gen)
		if err != nil {
			apiError(w, 500, "internal")
			return
		}
		if n, _ := res.RowsAffected(); n == 0 {
			apiError(w, 404, "not_found")
			return
		}
		s.audit(r, u, "backup.plan_update", p.Name, true, "")
		writeJSON(w, 200, map[string]int64{"id": id})
		return
	}
	res, err := s.db.Exec(`INSERT INTO backup_plans (name, storage_id, frequency, hour, weekday, keep, sites, databases, mail, enabled, password,
		source_id, remote_paths, remote_excludes, remote_dbs, user_id, docker, incremental, every, repo, remote_items) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		p.Name, p.StorageID, p.Frequency, p.Hour, p.Weekday, p.Keep, p.Sites, p.Databases, p.Mail, p.Enabled, pw,
		p.SourceID, strings.Join(p.RemotePaths, "\n"), strings.Join(p.RemoteExcludes, "\n"), strings.Join(p.RemoteDBs, "\n"), ownerOf(u), p.Docker, p.Incremental, p.Every, p.repo, strings.Join(p.RemoteItems, "\n"))
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	id, _ = res.LastInsertId()
	s.audit(r, u, "backup.plan_create", p.Name, true, "")
	writeJSON(w, 201, map[string]int64{"id": id})
}

func (s *Server) handlePlanDelete(w http.ResponseWriter, r *http.Request) {
	id := pathID(r, "id")
	p, err := s.ownPlan(userFrom(r), id)
	if err != nil {
		apiError(w, 404, "not_found")
		return
	}
	if _, err := s.db.Exec(`DELETE FROM backup_plans WHERE id = ? AND gen = ?`, id, p.gen); err != nil {
		apiError(w, 500, "internal")
		return
	}
	if p.repo != "" {
		if st, err := s.storage(p.StorageID); err == nil {
			go s.dropEmptyRepo(agent.IncRepo{Repo: p.repo, Target: st.Config, Password: p.password})
		}
	}
	s.audit(r, userFrom(r), "backup.plan_delete", p.Name, true, "existing backups kept")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handlePlanRun(w http.ResponseWriter, r *http.Request) {
	p, err := s.ownPlan(userFrom(r), pathID(r, "id"))
	if err != nil {
		apiError(w, 404, "not_found")
		return
	}
	u := userFrom(r)
	if !u.IsAdmin() && !s.clientBackups().Own {
		apiError(w, 403, "backups_own_off")
		return
	}
	// One copy of a client's at a time: the lane is shared by them all.
	if s.backupQueued(p.ID) || (!u.IsAdmin() && len(s.backupTasks(u)) > 0) {
		apiError(w, 409, "backup_running")
		return
	}
	tid, err := s.enqueue(backupKind(p.userID, "run"), nil, u, p.Name, map[string]any{"plan_id": p.ID, "gen": p.gen})
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, u, "backup.run", p.Name, true, "")
	writeJSON(w, 202, map[string]int64{"task_id": tid})
}

func (s *Server) backupQueued(planID int64) bool {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM tasks WHERE kind IN ('backup.run', 'cbackup.run') AND status IN ('queued','running') AND json_extract(params, '$.plan_id') = ?`, planID).Scan(&n)
	return n > 0
}

// backupScheduler queues plans when they are due.
func (s *Server) backupScheduler(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		now := time.Now()
		own := s.clientBackups().Own
		for _, p := range s.planList(`WHERE user_id IS NULL OR user_id IN (SELECT id FROM users WHERE status = 'active') ORDER BY id`) {
			var as *User // a client's copy is a task of theirs
			if p.userID != nil {
				if !own {
					continue
				}
				as = &User{ID: *p.userID}
				if s.db.QueryRow(`SELECT login FROM users WHERE id = ?`, as.ID).Scan(&as.Login) != nil {
					continue
				}
			}
			next, ok := p.next(now)
			if p.LastRunAt == nil {
				// A new plan waits for its first slot from creation on.
				var created int64
				_ = s.db.QueryRow(`SELECT created_at FROM backup_plans WHERE id = ?`, p.ID).Scan(&created)
				cp := *p
				cp.LastRunAt = &created
				next, ok = cp.next(now)
			}
			if p.Incremental {
				s.queueIncCheck(p, now)
			}
			if ok && !next.After(now) && !s.backupQueued(p.ID) {
				// The time is written once the run is queued: a failure tries again next tick.
				if _, err := s.enqueue(backupKind(p.userID, "run"), nil, as, p.Name, map[string]any{"plan_id": p.ID, "gen": p.gen}); err == nil {
					_, _ = s.db.Exec(`UPDATE backup_plans SET last_run_at = ? WHERE id = ? AND gen = ?`, now.Unix(), p.ID, p.gen)
				}
			}
		}
	}
}

// ---------------------------------------------------------------- runs

type BackupItem struct {
	File   string `json:"file"`
	Size   int64  `json:"size"`
	Kind   string `json:"kind"` // site | db | mail | docker; rdir | rdb pulled from another server, ssite | sdb | smail | sdir copied by its key
	SiteID int64  `json:"site_id,omitempty"`
	Domain string `json:"domain,omitempty"`
	Owner  string `json:"owner,omitempty"`
	Engine string `json:"engine,omitempty"`
	DB     string `json:"db,omitempty"`
	App    string `json:"app,omitempty"` // a Docker app
	AppID  string `json:"app_id,omitempty"`
	Error  string `json:"error,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
	// An incremental copy: Size is what it added to the storage, Full what it
	// holds in Files files, Snap its name in the repository.
	Snap  string `json:"snap,omitempty"`
	Full  int64  `json:"full,omitempty"`
	Files int64  `json:"files,omitempty"`
	// Excluded: made with exclusions.
	Excluded bool `json:"excluded,omitempty"`
	// Missing: a site without its folder, there was nothing to copy.
	Missing bool `json:"missing,omitempty"`
	// OwnerGen is users.gen of the client it belonged to when it was made.
	OwnerGen string `json:"owner_gen,omitempty"`
}

type Backup struct {
	ID         int64        `json:"id"`
	Run        string       `json:"run"`
	PlanID     *int64       `json:"plan_id"`
	PlanName   string       `json:"plan_name"`
	StorageID  int64        `json:"storage_id"`
	Storage    string       `json:"storage"`
	Status     string       `json:"status"`
	Items      []BackupItem `json:"items"`
	Size       int64        `json:"size"`
	Error      string       `json:"error"`
	CreatedAt  int64        `json:"created_at"`
	FinishedAt *int64       `json:"finished_at"`
	Encrypted  bool         `json:"encrypted"`
	// Incremental: its archives are made when they are asked for.
	Incremental bool   `json:"incremental,omitempty"`
	ByAdmin     bool   `json:"by_admin,omitempty"` // a client sees their part of an administrators' run
	UserID      *int64 `json:"-"`                  // the client whose run it is
	password    string
	target      string // the storage address the run went to, as JSON
	gen         string // tells it from a later one with the same id
	repo        string // of an incremental copy
}

const backupCols = `b.id, b.run, b.plan_id, COALESCE(p.name, ''), b.storage_id, st.name, b.status, b.items, b.size, b.error, b.created_at, b.finished_at, b.password, b.target, b.user_id, b.gen, b.repo
	FROM backups b JOIN backup_storages st ON st.id = b.storage_id LEFT JOIN backup_plans p ON p.id = b.plan_id `

func scanBackup(row interface{ Scan(...any) error }) (*Backup, error) {
	var b Backup
	var pid, fin, uid sql.NullInt64
	var items string
	if err := row.Scan(&b.ID, &b.Run, &pid, &b.PlanName, &b.StorageID, &b.Storage, &b.Status, &items, &b.Size, &b.Error, &b.CreatedAt, &fin, &b.password, &b.target, &uid, &b.gen, &b.repo); err != nil {
		return nil, err
	}
	b.Encrypted, b.Incremental = b.password != "", b.repo != ""
	if pid.Valid {
		b.PlanID = &pid.Int64
	}
	if uid.Valid {
		b.UserID = &uid.Int64
	}
	if fin.Valid {
		b.FinishedAt = &fin.Int64
	}
	_ = json.Unmarshal([]byte(items), &b.Items)
	if b.Items == nil {
		b.Items = []BackupItem{}
	}
	return &b, nil
}

func (s *Server) handleBackups(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	if !u.IsAdmin() {
		s.clientBackupsView(w, u)
		return
	}
	list, err := s.backupList(`WHERE b.user_id IS NULL ORDER BY b.id DESC LIMIT 500`)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	for _, b := range list {
		for i := range b.Items {
			b.Items[i].OwnerGen = ""
		}
	}
	storages := []Storage{}
	for _, st := range s.storages(nil) {
		if st.Type == "local" {
			s.freshLocal(r.Context(), st.ID)
		}
		pub := st.public()
		pub.Space = s.storageSpace(st.ID)
		storages = append(storages, pub)
	}
	apps := s.cloudApps()
	offers, _ := s.restoreOffers(`ORDER BY o.id DESC LIMIT 50`)
	writeJSON(w, 200, map[string]any{"keys": s.backupKeys(), "asks": s.restoreAsks(), "offers": offers, "backups": list, "plans": s.plansOf(nil), "storages": storages, "sources": s.sources(), "busy": s.backupTasks(u),
		"clients": s.clientBackups(), "clients_have": s.clientsSummary(), "cloud": apps.has(), "cloud_apps": apps.public()})
}

var slugRe = regexp.MustCompile(`[^a-z0-9]+`)

// taskBackupRun makes one backup of a plan, pushes it, then prunes old runs.
func (s *Server) taskBackupRun(ctx context.Context, params string, logf func(string, ...any)) error {
	var in struct {
		PlanID int64  `json:"plan_id"`
		Gen    string `json:"gen"`
	}
	_ = json.Unmarshal([]byte(params), &in)
	p, err := s.planOf(in.PlanID, in.Gen)
	if err != nil {
		return errors.New("the plan no longer exists")
	}
	slug := strings.Trim(slugRe.ReplaceAllString(strings.ToLower(p.Name), "-"), "-")
	if slug == "" || len(slug) > 30 {
		slug = "plan-" + strconv.FormatInt(p.ID, 10)
	}
	if p.userID != nil {
		slug = fmt.Sprintf("c%d-p%d", *p.userID, p.ID)
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, clientTaskTime)
		defer cancel()
		if !s.clientBackups().Own {
			return errors.New("clients' own copies are turned off")
		}
	}
	run := nowLocal().Format("20060102-150405") + "-" + slug
	// The run goes on record together with where it will lie: the storage is
	// the one just read, or it is read again (its account may be changed at
	// this very moment).
	var st *Storage
	var bid int64
	var bgen string
	for try := 0; bid == 0; try++ {
		if st, err = s.storageFor(p.userID, p.StorageID); err != nil {
			return errors.New("the storage no longer exists or may not be used")
		}
		if p.userID != nil && st.Type == "local" && s.overDisk(&User{ID: *p.userID}) {
			return errors.New("the plan's disk space is used up")
		}
		res, err := s.db.Exec(`INSERT INTO backups (run, plan_id, storage_id, password, target, repo, user_id)
			SELECT ?, p.id, st.id, ?, ?, ?, p.user_id FROM backup_plans p, backup_storages st
			WHERE p.id = ? AND p.gen = ? AND p.user_id IS ? AND st.id = ? AND st.gen = ? AND st.config = ?`,
			run, p.password, storeAddress(st.Config), p.repo, p.ID, p.gen, p.userID, st.ID, st.gen, st.raw)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 1 {
			bid, _ = res.LastInsertId()
		} else if _, err := s.planOf(p.ID, p.gen); err != nil {
			return errors.New("the plan no longer exists")
		} else if try == 5 {
			return errors.New("the storage is being changed")
		}
	}
	if err := s.db.QueryRow(`SELECT gen FROM backups WHERE id = ? AND run = ?`, bid, run).Scan(&bgen); err != nil {
		return err
	}
	_, _ = s.db.Exec(`UPDATE backup_plans SET last_run_at = unixepoch() WHERE id = ? AND gen = ?`, p.ID, p.gen)
	if p.userID == nil || st.Type == "local" {
		defer s.recordSpace(context.WithoutCancel(ctx), st.ID, true)
	}

	var items []BackupItem
	failed, missing := 0, 0
	record := func(status, msg string) error {
		b, err := json.Marshal(items)
		if err != nil {
			return err
		}
		var size int64
		for _, it := range items {
			size += it.Size
		}
		res, err := s.db.Exec(`UPDATE backups SET items = ?, size = ?, status = ?, error = ?, finished_at = CASE WHEN ? = 'running' THEN NULL ELSE unixepoch() END WHERE id = ? AND gen = ?`,
			string(b), size, status, msg, status, bid, bgen)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return errRunGone
		}
		return nil
	}
	// save is the progress on the way: what did not get on record now will
	// with the next item, or at the end, which counts.
	save := func(status, msg string) {
		if err := record(status, msg); err != nil {
			s.log.Warn("backup record", "run", run, "err", err)
		}
	}
	// finish writes the result down. Without it there is no copy to speak of.
	finish := func(status, msg string) error {
		var err error
		for try := 0; try < 5; try++ {
			if err = record(status, msg); err == nil || errors.Is(err, errRunGone) {
				return err
			}
			time.Sleep(time.Duration(try+1) * runRetry)
		}
		return fmt.Errorf("the copy was made but could not be recorded: %w", err)
	}
	// unread: a list that could not be read whole. What it would have named
	// is not in the copy, so the copy is not complete.
	unread := func(kind string, err error) {
		if err == nil {
			return
		}
		failed++
		items = append(items, BackupItem{Kind: kind, Error: "the list could not be read: " + err.Error()})
		logf("the list of what to copy (%s) could not be read: %v", kind, err)
		save("running", "")
	}
	// seal encrypts a fresh archive when the plan has a password.
	seal := func(item *BackupItem) {
		if p.password == "" || item.File == "" || p.Incremental {
			return
		}
		var it agent.BackupItem
		if err := s.agent.CallTimeout(ctx, 6*time.Hour, "backup.encrypt", agent.BackupEncryptParams{Run: run, File: item.File, Password: p.password}, &it); err != nil {
			item.Error, item.File, item.Size, item.SHA256 = err.Error(), "", 0, ""
			failed++
			logf("  failed: %v", err)
			return
		}
		item.File, item.Size, item.SHA256 = it.File, it.Size, it.SHA256
	}
	inc := agent.IncRepo{Repo: p.repo, Target: st.Config, Password: p.password}
	if p.Incremental {
		if err := s.agent.CallTimeout(ctx, 30*time.Minute, "backup.inc_open", inc, nil); err != nil {
			_ = finish("failed", err.Error())
			return err
		}
	}
	// copyOf makes one archive, or one incremental copy in place of it.
	copyOf := func(item *BackupItem, call string, plain any, incCall string, incremental any) {
		var it agent.BackupItem
		if p.Incremental {
			call, plain = incCall, incremental
		}
		if err := s.agent.CallTimeout(ctx, 6*time.Hour, call, plain, &it); err != nil {
			item.Error = err.Error()
			failed++
			logf("  failed: %v", err)
			return
		}
		if it.Missing {
			item.Missing = true
			missing++
			logf("  its folder was removed: nothing to copy")
			return
		}
		item.File, item.Size, item.SHA256 = it.File, it.Size, it.SHA256
		item.Snap, item.Full, item.Files = it.Snap, it.Full, it.Files
		if p.Incremental {
			logf("  %s, new %s", humanSize(it.Full), humanSize(it.Size))
		}
		seal(item)
	}
	// Whose each thing is now; a client's plan takes only their own.
	mine := func(uid sql.NullInt64) bool {
		return p.userID == nil || (uid.Valid && uid.Int64 == *p.userID)
	}
	inSel := func(sel string, id int64) bool {
		if sel == "all" {
			return true
		}
		for _, x := range strings.Split(sel, ",") {
			if x == strconv.FormatInt(id, 10) {
				return true
			}
		}
		return false
	}

	if p.SourceID != nil {
		add := func(item BackupItem, err error, it agent.BackupItem) {
			if err != nil {
				item.Error, item.Size = err.Error(), it.Size
				failed++
				logf("  failed: %v", err)
			} else {
				item.File, item.Size, item.SHA256 = it.File, it.Size, it.SHA256
				item.Snap, item.Full, item.Files, item.Excluded = it.Snap, it.Full, it.Files, it.Excluded
				if p.Incremental {
					logf("  %s, new %s", humanSize(it.Full), humanSize(it.Size))
				} else {
					logf("  %s", humanSize(it.Size))
				}
				seal(&item)
			}
			items = append(items, item)
			save("running", "")
		}
		if err := s.pullRun(ctx, p, run, inc, add, logf); err != nil {
			items = append(items, BackupItem{Kind: "rdir", Error: err.Error()})
			failed++
		}
	}

	// Sites.
	rows, err := s.db.Query(`SELECT s.id, s.domain, u.name, s.doc_root, u.panel_user_id, COALESCE(pu.gen, '') FROM sites s JOIN sysusers u ON u.id = s.sysuser_id
		LEFT JOIN users pu ON pu.id = u.panel_user_id WHERE s.status != 'deleting' ORDER BY s.domain`)
	type siteRow struct {
		id                          int64
		domain, owner, docRoot, gen string
		uid                         sql.NullInt64
	}
	var sites []siteRow
	unread("site", eachRow(rows, err, func() error {
		var x siteRow
		if err := rows.Scan(&x.id, &x.domain, &x.owner, &x.docRoot, &x.uid, &x.gen); err != nil {
			return err
		}
		if mine(x.uid) && inSel(p.Sites, x.id) {
			sites = append(sites, x)
		}
		return nil
	}))
	for _, x := range sites {
		logf("site %s", x.domain)
		item := BackupItem{Kind: "site", SiteID: x.id, Domain: x.domain, Owner: x.owner, OwnerGen: x.gen}
		files := agent.BackupSiteParams{Run: run, Owner: x.owner, Domain: x.domain, Dir: siteFolderOf(x.docRoot, x.domain), SkipMissing: true}
		copyOf(&item, "backup.site", files,
			"backup.inc_site", agent.IncSiteParams{IncRepo: inc, BackupSiteParams: files})
		items = append(items, item)
		save("running", "")
	}

	// Databases.
	rows, err = s.db.Query(`SELECT d.id, d.engine, d.name, d.user_id, COALESCE(u.gen, '') FROM databases d LEFT JOIN users u ON u.id = d.user_id WHERE d.trashed = 0 ORDER BY d.engine, d.name`)
	type dbRow struct {
		id                int64
		engine, name, gen string
		uid               sql.NullInt64
	}
	var dbs []dbRow
	unread("db", eachRow(rows, err, func() error {
		var x dbRow
		if err := rows.Scan(&x.id, &x.engine, &x.name, &x.uid, &x.gen); err != nil {
			return err
		}
		if mine(x.uid) && inSel(p.Databases, x.id) {
			dbs = append(dbs, x)
		}
		return nil
	}))
	for _, x := range dbs {
		logf("database %s", x.name)
		item := BackupItem{Kind: "db", Engine: x.engine, DB: x.name, OwnerGen: x.gen}
		copyOf(&item, "backup.db", agent.BackupDBParams{Run: run, Engine: x.engine, Name: x.name},
			"backup.inc_db", agent.IncDBParams{IncRepo: inc, Engine: x.engine, Name: x.name})
		items = append(items, item)
		save("running", "")
	}

	// Mail, one archive per domain.
	rows, err = s.db.Query(`SELECT d.id, d.name, d.user_id, COALESCE(u.gen, '') FROM mail_domains d LEFT JOIN users u ON u.id = d.user_id ORDER BY d.name`)
	type mailRow struct {
		id        int64
		name, gen string
		uid       sql.NullInt64
	}
	var mdoms []mailRow
	unread("mail", eachRow(rows, err, func() error {
		var x mailRow
		if err := rows.Scan(&x.id, &x.name, &x.uid, &x.gen); err != nil {
			return err
		}
		if mine(x.uid) && inSel(p.Mail, x.id) {
			mdoms = append(mdoms, x)
		}
		return nil
	}))
	for _, x := range mdoms {
		logf("mail %s", x.name)
		item := BackupItem{Kind: "mail", Domain: x.name, OwnerGen: x.gen}
		copyOf(&item, "backup.mail", agent.BackupMailParams{Run: run, Domain: x.name},
			"backup.inc_mail", agent.IncMailParams{IncRepo: inc, Domain: x.name})
		items = append(items, item)
		save("running", "")
	}

	// Docker apps: each stops while it is copied.
	if p.Docker != "none" && p.userID == nil {
		var st agent.DockerStatus
		err := s.agent.CallTimeout(ctx, 3*time.Minute, "docker.status", nil, &st)
		unread("docker", err)
		for _, a := range st.Apps {
			if !a.Started || p.Docker != "all" && !slices.Contains(strings.Split(p.Docker, ","), a.Name) {
				continue
			}
			logf("Docker app %s", a.Name)
			var it agent.BackupItem
			item := BackupItem{Kind: "docker", App: a.Name, OwnerGen: s.userGenOf(s.dockerOwner(a.Name))}
			if err := s.agent.CallTimeout(ctx, 12*time.Hour, "backup.docker", agent.BackupDockerParams{Run: run, Name: a.Name}, &it); err != nil {
				item.Error = err.Error()
				failed++
				logf("  failed: %v", err)
			} else {
				item.File, item.Size, item.SHA256 = it.File, it.Size, it.SHA256
				item.AppID = it.AppID
				seal(&item)
			}
			items = append(items, item)
			save("running", "")
		}
	}

	if len(items) == failed+missing {
		_ = finish("failed", "nothing could be backed up")
		_ = s.agent.CallTimeout(ctx, time.Hour, "backup.delete", agent.BackupDeleteParams{Run: run, Target: agent.BackupTarget{Type: "local"}}, nil)
		return errors.New("nothing could be backed up")
	}
	// The client may be gone by now, and their storage with them.
	if err := record("running", ""); errors.Is(err, errRunGone) {
		s.dropLocalRun(run)
		return err
	}
	if st.Type != "local" && !p.Incremental {
		logf("uploading to %s", st.Name)
		var files []string
		for _, it := range items {
			if it.File != "" && it.Error == "" {
				files = append(files, it.File)
			}
		}
		if err := s.agent.CallTimeout(ctx, 12*time.Hour, "backup.push", agent.BackupPushParams{Run: run, Target: st.Config, Files: files, Encrypted: p.password != ""}, nil); err != nil {
			_ = finish("failed", "upload: "+err.Error())
			if p.userID != nil {
				// Not left on the server's disk, where the client may have no room.
				s.dropLocalRun(run)
			}
			return err
		}
	}
	status := "done"
	msg := ""
	if failed > 0 {
		status, msg = "partial", fmt.Sprintf("%d of %d items failed", failed, len(items))
	}
	if err := finish(status, msg); err != nil {
		return err // older copies stay: this one may not be there to replace them
	}
	logf("done")
	if was, now, first := s.shrunk(p); was > 0 {
		logf("this copy holds %s, an older one %s: older copies are kept", humanSize(now), humanSize(was))
		if first { // said once, not every hour
			s.notify(notice{Cat: "backups", Admins: true, Text: func(l string) string {
				return "🔴 <b>" + esc(tr(l, "backup.shrunk", p.Name)) + "</b>\n" + esc(tr(l, "backup.shrunk_text", sizeText(l, now), sizeText(l, was)))
			}})
		}
	} else {
		s.pruneBackups(ctx, p, logf)
	}
	if failed > 0 {
		return errors.New(msg)
	}
	return nil
}

var errRunGone = errors.New("the copy's record is gone: its owner was removed")

// runRetry paces the tries to write a run's result down; tests shorten it.
var runRetry = time.Second

// planOf is the plan a task was made for, not another one with its id.
func (s *Server) planOf(id int64, gen string) (*Plan, error) {
	if gen == "" {
		return nil, sql.ErrNoRows
	}
	return scanPlan(s.db.QueryRow(`SELECT `+planCols+`WHERE id = ? AND gen = ?`, id, gen))
}

// eachRow reads a query to its end; the first error of any kind ends it.
func eachRow(rows *sql.Rows, err error, f func() error) error {
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := f(); err != nil {
			return err
		}
	}
	return rows.Err()
}

// pruneBackups keeps the plan's newest successful runs, and always the
// newest complete one: a run that missed something does not push out the
// last copy that has everything. Nor does a run made after a site's folder was
// removed: it may have been removed by mistake.
//
// A client's copies on this server's disk are counted together, whichever
// plan made them and whether it still exists: the administrator's limit is
// for the client.
func (s *Server) pruneBackups(ctx context.Context, was *Plan, logf func(string, ...any)) {
	p, err := s.planOf(was.ID, was.gen) // as it is now: the run took its time
	if err != nil {
		return
	}
	which, args, keep := `plan_id = ?`, []any{p.ID}, p.Keep
	if st, err := s.storage(p.StorageID); err != nil {
		return
	} else if p.userID != nil && st.Type == "local" {
		which, args = `user_id = ? AND storage_id = ?`, []any{*p.userID, st.ID}
		keep = max(1, min(keep, s.clientBackups().Local))
	}
	all := slices.Concat(args, args, args, []any{keep})
	rows, err := s.db.Query(`SELECT id, gen FROM backups WHERE `+which+` AND status IN ('done','partial')
		AND id IS NOT (SELECT MAX(id) FROM backups WHERE `+which+` AND status = 'done' AND instr(items, '"missing":true') = 0)
		AND id NOT IN (SELECT id FROM backups WHERE `+which+` AND status IN ('done','partial') ORDER BY id DESC LIMIT ?)`, all...)
	type run struct {
		id  int64
		gen string
	}
	var old []run
	if err := eachRow(rows, err, func() error {
		var x run
		err := rows.Scan(&x.id, &x.gen)
		old = append(old, x)
		return err
	}); err != nil {
		logf("older copies are not removed: %v", err)
		return
	}
	for _, x := range old {
		if err := s.deleteBackup(ctx, x.id, x.gen); err != nil {
			logf("removing an old backup failed: %v", err)
		}
	}
	if p.Incremental {
		if err := s.pruneInc(ctx, p); err != nil {
			logf("giving back the space failed: %v", err)
		}
	}
	// Failed runs of a month ago are noise, and what they left on the disk.
	bad, _ := s.backupList(`WHERE b.plan_id = ? AND b.status = 'failed' AND b.created_at < unixepoch() - 30*86400`, p.ID)
	for _, b := range bad {
		if b.repo != "" { // what it made before it failed is in the repository
			if err := s.deleteBackup(ctx, b.ID, b.gen); err != nil {
				logf("removing a failed backup: %v", err)
			}
			continue
		}
		s.dropLocalRun(b.Run)
		_, _ = s.db.Exec(`DELETE FROM backups WHERE id = ? AND gen = ? AND status = 'failed'`, b.ID, b.gen)
	}
}

// clientTaskTime: a client's storage does not hold a task longer than this.
const clientTaskTime = 6 * time.Hour

// dropLocalRun removes a run's archives from this server's disk only.
func (s *Server) dropLocalRun(run string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	if err := s.agent.CallTimeout(ctx, 10*time.Minute, "backup.delete", agent.BackupDeleteParams{Run: run, Target: agent.BackupTarget{Type: "local"}}, nil); err != nil {
		s.log.Warn("removing a failed run", "run", run, "err", err)
	}
}

func (s *Server) deleteBackup(ctx context.Context, id int64, gen string) error {
	if gen == "" {
		return errBackupGone
	}
	b, err := scanBackup(s.db.QueryRow(`SELECT `+backupCols+`WHERE b.id = ? AND b.gen = ?`, id, gen))
	if errors.Is(err, sql.ErrNoRows) {
		return errBackupGone
	}
	if err != nil {
		return err
	}
	st, err := s.backupStorage(b)
	if err != nil {
		return err
	}
	res, err := s.db.Exec(`UPDATE backups SET status = 'deleting' WHERE id = ? AND gen = ? AND user_id IS ? AND status <> 'running'`, id, gen, b.UserID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errBackupGone
	}
	if b.repo != "" {
		err = s.deleteInc(ctx, b, st.Config)
	} else {
		err = s.agent.CallTimeout(ctx, time.Hour, "backup.delete", agent.BackupDeleteParams{Run: b.Run, Target: st.Config}, nil)
	}
	if err != nil {
		_, _ = s.db.Exec(`UPDATE backups SET status = ?, error = ? WHERE id = ? AND gen = ?`, b.Status, "delete: "+err.Error(), id, gen)
		return err
	}
	_, err = s.db.Exec(`DELETE FROM backups WHERE id = ? AND gen = ?`, id, gen)
	return err
}

func (s *Server) deleteAndMeasure(ctx context.Context, id int64, gen string) error {
	b, berr := scanBackup(s.db.QueryRow(`SELECT `+backupCols+`WHERE b.id = ? AND b.gen = ?`, id, gen))
	var storage int64
	if berr == nil && b.UserID == nil {
		storage = b.StorageID
	}
	err := s.deleteBackup(ctx, id, gen)
	if err == nil && storage > 0 {
		s.freeRepo(ctx, b)
		s.recordSpace(ctx, storage, true)
	}
	return err
}

var errBackupGone = errors.New("the backup no longer exists")

// taskBackupDelete removes the copy someone asked to remove: that very one,
// while it is still theirs.
func (s *Server) taskBackupDelete(ctx context.Context, params string, client bool) error {
	var in struct {
		BackupID int64  `json:"backup_id"`
		Gen      string `json:"gen"`
		UserID   int64  `json:"user_id"` // the client who asked
		UserGen  string `json:"user_gen"`
	}
	if err := json.Unmarshal([]byte(params), &in); err != nil {
		return err
	}
	if in.Gen == "" {
		return errBackupGone
	}
	var owner *int64
	if client {
		if in.UserGen == "" || s.userGenOf(in.UserID) != in.UserGen {
			return errors.New("the client no longer exists")
		}
		owner = &in.UserID
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM backups WHERE id = ? AND gen = ? AND user_id IS ?`, in.BackupID, in.Gen, owner).Scan(&n); err != nil {
		return err
	}
	if n != 1 {
		return errBackupGone
	}
	return s.deleteAndMeasure(ctx, in.BackupID, in.Gen)
}

// handleBackupLog gives the journal of the run that made a copy. To a client
// only of their own copies: the administrator's name other people's sites.
func (s *Server) handleBackupLog(w http.ResponseWriter, r *http.Request) {
	b, err := s.visibleBackup(userFrom(r), pathID(r, "id"))
	if err != nil || b.ByAdmin {
		apiError(w, 404, "not_found")
		return
	}
	var out struct {
		Log string `json:"log"`
	}
	err = s.db.QueryRow(`SELECT t.log FROM tasks t JOIN backups b ON b.id = ? AND b.gen = ?
		WHERE t.kind = ? AND json_extract(t.params, '$.plan_id') = b.plan_id AND t.started_at <= b.created_at
		AND (t.finished_at IS NULL OR t.finished_at >= b.created_at) ORDER BY t.id DESC LIMIT 1`, b.ID, b.gen, backupKind(b.UserID, "run")).Scan(&out.Log)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		apiError(w, 500, "internal")
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleBackupDelete(w http.ResponseWriter, r *http.Request) {
	id, u := pathID(r, "id"), userFrom(r)
	b, err := s.visibleBackup(u, id)
	if err != nil || b.ByAdmin {
		apiError(w, 404, "not_found")
		return
	}
	if b.Status == "running" {
		apiError(w, 409, "backup_running")
		return
	}
	params := map[string]any{"backup_id": id, "gen": b.gen}
	if b.UserID != nil {
		params["user_id"], params["user_gen"] = u.ID, s.userGenOf(u.ID)
	}
	tid, qerr := s.enqueue(backupKind(b.UserID, "delete"), nil, u, b.Run, params)
	if qerr != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, u, "backup.delete", b.Run, true, "")
	writeJSON(w, 202, map[string]int64{"task_id": tid})
}

func (s *Server) backupItem(w http.ResponseWriter, r *http.Request) (*Backup, *BackupItem, *Storage, bool) {
	b, err := s.visibleBackup(userFrom(r), pathID(r, "id"))
	if err != nil {
		apiError(w, 404, "not_found")
		return nil, nil, nil, false
	}
	file := r.URL.Query().Get("file")
	for i := range b.Items {
		if b.Items[i].File != "" && b.Items[i].File == file {
			st, err := s.backupStorage(b)
			if err != nil {
				apiError(w, 404, "not_found")
				return nil, nil, nil, false
			}
			if b.Status == "running" || b.Status == "deleting" {
				apiError(w, 409, "backup_running")
				return nil, nil, nil, false
			}
			return b, &b.Items[i], st, true
		}
	}
	apiError(w, 404, "not_found")
	return nil, nil, nil, false
}

func (s *Server) handleBackupRestore(w http.ResponseWriter, r *http.Request) {
	b, it, _, ok := s.backupItem(w, r)
	if !ok {
		return
	}
	u := userFrom(r)
	var client *User
	params := map[string]any{"backup_id": b.ID, "gen": b.gen, "file": it.File}
	if !u.IsAdmin() {
		client = u
		params["user_id"], params["user_gen"] = u.ID, s.userGenOf(u.ID)
		if len(s.backupTasks(u)) > 0 {
			apiError(w, 409, "backup_running")
			return
		}
	}
	owner, _, code, msg := s.restoreCheck(b, it, client)
	if code != "" {
		apiError(w, 409, code, msg)
		return
	}
	params["owner"] = owner
	target := it.Domain
	switch it.Kind {
	case "db":
		target = it.DB
	case "docker":
		target = it.App
	}
	tid, qerr := s.enqueue(backupKind(ownerOf(u), "restore"), nil, u, target, params)
	if qerr != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, u, "backup.restore", target, true, b.label())
	writeJSON(w, 202, map[string]int64{"task_id": tid})
}

func (s *Server) taskBackupRestore(ctx context.Context, params string, logf func(string, ...any)) error {
	var in struct {
		BackupID int64  `json:"backup_id"`
		Gen      string `json:"gen"`
		File     string `json:"file"`
		Owner    string `json:"owner"`
		UserID   int64  `json:"user_id"` // the client who asked
		UserGen  string `json:"user_gen"`
	}
	if err := json.Unmarshal([]byte(params), &in); err != nil {
		return err
	}
	// Everything is checked again: what is whose may have changed while
	// this waited.
	as := &User{Role: "admin"}
	var client *User
	if in.UserID != 0 {
		if in.UserGen == "" || s.userGenOf(in.UserID) != in.UserGen {
			return errors.New("the client no longer exists")
		}
		as = &User{ID: in.UserID, Role: "user"}
		client = as
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, clientTaskTime)
		defer cancel()
	}
	b, err := s.visibleBackup(as, in.BackupID)
	if err != nil || in.Gen == "" || b.gen != in.Gen {
		return errBackupGone
	}
	st, err := s.backupStorage(b)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(b.Items, func(x BackupItem) bool { return x.File != "" && x.File == in.File })
	if i < 0 {
		return errors.New("the archive is not in this backup")
	}
	it := &b.Items[i]
	owner, dir, code, _ := s.restoreCheck(b, it, client)
	if code != "" || owner != in.Owner {
		return errors.New("what the copy was made of is gone or has changed hands: not restored")
	}
	fp := fileParams(b, it, st.Config)
	made := time.Unix(b.CreatedAt, 0).In(localZone()).Format("2006-01-02 15:04")
	switch it.Kind {
	case "site":
		logf("restoring the files of %s from %s", it.Domain, made)
		quiet := s.panelWriting(owner, "www/"+dir, "restore")
		err = s.agent.CallTimeout(ctx, 6*time.Hour, "backup.restore_site", agent.BackupRestoreSiteParams{BackupFileParams: fp, Owner: owner, Domain: it.Domain, Dir: dir}, nil)
		s.panelWrote(owner, quiet, true)
	case "mail":
		logf("restoring the mail of %s from %s (merged with what arrived since)", it.Domain, made)
		err = s.agent.CallTimeout(ctx, 6*time.Hour, "backup.restore_mail", agent.BackupRestoreMailParams{BackupFileParams: fp, Domain: it.Domain}, nil)
	case "docker":
		logf("restoring the Docker app %s from %s", it.App, made)
		_, clients, perr := s.sitePorts(it.App)
		if perr != nil {
			return perr
		}
		err = s.agent.CallTimeout(ctx, 12*time.Hour, "backup.restore_docker", agent.BackupRestoreDockerParams{BackupFileParams: fp, Name: it.App, AppID: it.AppID, Clients: clients}, nil)
	default:
		logf("restoring database %s from %s", it.DB, made)
		err = s.agent.CallTimeout(ctx, 6*time.Hour, "backup.restore_db", agent.BackupRestoreDBParams{BackupFileParams: fp, Engine: it.Engine, Name: it.DB}, nil)
	}
	if err != nil && b.ByAdmin {
		// The error may name the administrators' storage.
		s.log.Warn("a client's restore from an administrators' copy", "run", b.Run, "file", it.File, "err", err)
		return errRestoreForeign
	}
	return err
}

func (s *Server) handleBackupDownload(w http.ResponseWriter, r *http.Request) {
	b, it, st, ok := s.backupItem(w, r)
	if !ok {
		return
	}
	longTransfer(w)
	var info agent.BackupItem
	// The administrators' password is not the client's to know: they get
	// the archive itself.
	decrypt := (b.ByAdmin || r.URL.Query().Get("decrypt") == "1") && b.password != ""
	fp := fileParams(b, it, st.Config)
	fp.Decrypt = decrypt
	rc, err := s.agent.Download(r.Context(), "backup.download", fp, &info)
	if err != nil {
		if b.ByAdmin {
			s.log.Warn("a client's download of an administrators' copy", "run", b.Run, "file", it.File, "err", err)
			err = errors.New("ask the administrator")
		}
		apiError(w, 502, "agent_error", err.Error())
		return
	}
	defer rc.Close()
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	if info.Size >= 0 {
		h.Set("Content-Length", strconv.FormatInt(info.Size, 10))
	}
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": b.label() + "-" + info.File}))
	_, _ = io.Copy(w, rc)
	detail := ""
	if decrypt {
		detail = "decrypted"
	}
	s.audit(r, userFrom(r), "backup.download", b.label()+"/"+it.File, true, detail)
}

func nonNil(l []string) []string {
	if l == nil {
		return []string{}
	}
	return l
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%d KB", n>>10)
}

// siteFolderOf: the folder in data/www a site's files live in, the first
// part of its document root.
func siteFolderOf(docRoot, domain string) string {
	if docRoot == "" {
		return domain
	}
	top, _, _ := strings.Cut(docRoot, "/")
	return top
}

// siteOwnerFolder: a site's owner and folder, by domain.
func (s *Server) siteOwnerFolder(domain string) (owner, dir string, err error) {
	var docRoot string
	err = s.db.QueryRow(`SELECT u.name, s.doc_root FROM sites s JOIN sysusers u ON u.id = s.sysuser_id WHERE s.domain = ? AND s.status != 'deleting'`, domain).Scan(&owner, &docRoot)
	return owner, siteFolderOf(docRoot, domain), err
}
