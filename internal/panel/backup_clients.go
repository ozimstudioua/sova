package panel

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"sova/internal/agent"
)

// Clients' backups. A client makes copies of what is theirs, into storages
// of their own or onto this server's disk as far as the administrator lets
// them, and sees in the administrators' runs the archives that are theirs.
//
// An archive in an administrators' run is a client's when it was theirs at
// the time it was made: the run remembers that (BackupItem.OwnerGen). Names
// prove nothing, a domain or a database name may have been someone else's
// before. Putting an archive back asks in addition that the site, database
// or mail domain is theirs today.

type ClientBackups struct {
	Own   bool `json:"own"`   // clients may make their own copies
	See   bool `json:"see"`   // and see what is theirs in the administrators'
	Local int  `json:"local"` // copies a client may keep on this server's disk; 0: none
}

const (
	clientMaxPlans    = 5
	clientMaxStorages = 5
	clientMaxKeep     = 60
)

func (s *Server) clientBackups() ClientBackups {
	c := ClientBackups{Own: true, See: true, Local: 3}
	s.getSetting("client_backups", &c)
	return c
}

// ownerOf is whose backups u works with: NULL for an administrator.
func ownerOf(u *User) *int64 {
	if u.IsAdmin() {
		return nil
	}
	return &u.ID
}

func sameOwner(a, b *int64) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

// ownStorage is a storage u may change.
func (s *Server) ownStorage(u *User, id int64) (*Storage, error) {
	st, err := s.storage(id)
	if err == nil && !sameOwner(st.UserID, ownerOf(u)) {
		return nil, sql.ErrNoRows
	}
	return st, err
}

// storageFor is a storage owner's plans may write to: their own, and for a
// client also this server's disk where allowed.
func (s *Server) storageFor(owner *int64, id int64) (*Storage, error) {
	st, err := s.storage(id)
	if err != nil {
		return nil, err
	}
	if sameOwner(st.UserID, owner) || (owner != nil && st.Type == "local" && s.clientBackups().Local > 0) {
		return st, nil
	}
	return nil, sql.ErrNoRows
}

func (s *Server) ownPlan(u *User, id int64) (*Plan, error) {
	return scanPlan(s.db.QueryRow(`SELECT `+planCols+`WHERE id = ? AND user_id IS ?`, id, ownerOf(u)))
}

func (s *Server) userGenOf(id int64) string {
	var gen string
	_ = s.db.QueryRow(`SELECT gen FROM users WHERE id = ?`, id).Scan(&gen)
	return gen
}

// clientPart leaves in an administrators' run only what was the client's
// when it was made. Nothing left: nil. What else the run says (the storage,
// its name, its errors, its size) is the administrators' business.
func clientPart(b *Backup, gen string) *Backup {
	if gen == "" || b.UserID != nil || (b.Status != "done" && b.Status != "partial") {
		return nil
	}
	c := &Backup{ID: b.ID, Run: b.Run, Status: "done", Items: []BackupItem{}, CreatedAt: b.CreatedAt, ByAdmin: true,
		password: b.password, target: b.target, gen: b.gen, repo: b.repo, Incremental: b.Incremental, StorageID: b.StorageID}
	for _, it := range b.Items {
		if it.OwnerGen == gen && it.File != "" && it.Error == "" {
			if it.Snap != "" { // how it is kept is not their business: what they get is all of it
				it.Size = it.Full
			}
			c.Items = append(c.Items, it)
			c.Size += it.Size
		}
	}
	if len(c.Items) == 0 {
		return nil
	}
	return c
}

// visibleBackup is a run as u may see it.
func (s *Server) visibleBackup(u *User, id int64) (*Backup, error) {
	b, err := scanBackup(s.db.QueryRow(`SELECT `+backupCols+`WHERE b.id = ?`, id))
	if err != nil {
		return nil, err
	}
	if sameOwner(b.UserID, ownerOf(u)) {
		return b, nil
	}
	if !u.IsAdmin() && s.clientBackups().See {
		if c := clientPart(b, s.userGenOf(u.ID)); c != nil {
			return c, nil
		}
	}
	return nil, sql.ErrNoRows
}

func (s *Server) backupList(where string, args ...any) ([]*Backup, error) {
	rows, err := s.db.Query(`SELECT `+backupCols+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []*Backup{}
	for rows.Next() {
		if b, err := scanBackup(rows); err == nil {
			list = append(list, b)
		}
	}
	return list, rows.Err()
}

// forClient hides what a client has no use for.
func (b *Backup) forClient() {
	for i := range b.Items {
		b.Items[i].OwnerGen, b.Items[i].SHA256 = "", ""
	}
	if b.ByAdmin {
		b.Run, b.StorageID, b.Encrypted = "", 0, false
	}
}

func (s *Server) clientBackupsView(w http.ResponseWriter, u *User) {
	set := s.clientBackups()
	list, err := s.backupList(`WHERE b.user_id = ? ORDER BY b.id DESC LIMIT 300`, u.ID)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	if gen := s.userGenOf(u.ID); set.See && gen != "" {
		theirs, err := s.backupList(`WHERE b.user_id IS NULL AND b.status IN ('done', 'partial') AND instr(b.items, ?) > 0 ORDER BY b.id DESC LIMIT 200`, gen)
		if err != nil {
			apiError(w, 500, "internal")
			return
		}
		for _, b := range theirs {
			if c := clientPart(b, gen); c != nil {
				list = append(list, c)
			}
		}
	}
	for _, b := range list {
		b.forClient()
	}
	storages := []Storage{}
	for _, st := range s.storages(&u.ID) {
		storages = append(storages, st.public())
	}
	if set.Local > 0 {
		for _, st := range s.storages(nil) {
			if st.Type == "local" {
				storages = append(storages, st.public())
			}
		}
	}
	plans := s.plansOf(&u.ID)
	for _, p := range plans { // what is kept is what is allowed now
		if st, err := s.storage(p.StorageID); err == nil && st.Type == "local" && set.Local > 0 {
			p.Keep = min(p.Keep, set.Local)
		}
	}
	writeJSON(w, 200, map[string]any{"backups": list, "plans": plans, "storages": storages,
		"busy": s.backupTasks(u), "clients": set, "cloud": s.cloudApps().has()})
}

// clientsSummary tells the administrators how much clients keep here.
type clientSummary struct {
	Login  string `json:"login"`
	Plans  int    `json:"plans"`
	Copies int    `json:"copies"`
	Local  int64  `json:"local"` // bytes on this server's disk
}

func (s *Server) clientsSummary() []clientSummary {
	list := []clientSummary{}
	rows, err := s.db.Query(`SELECT login, plans, copies, local FROM (SELECT u.login,
		(SELECT COUNT(*) FROM backup_plans WHERE user_id = u.id) plans,
		(SELECT COUNT(*) FROM backups WHERE user_id = u.id) copies,
		(SELECT COALESCE(SUM(b.size), 0) FROM backups b JOIN backup_storages st ON st.id = b.storage_id WHERE b.user_id = u.id AND st.type = 'local') local
		FROM users u) WHERE plans + copies > 0 ORDER BY local DESC, login`)
	if err != nil {
		return list
	}
	defer rows.Close()
	for rows.Next() {
		var c clientSummary
		if rows.Scan(&c.Login, &c.Plans, &c.Copies, &c.Local) == nil {
			list = append(list, c)
		}
	}
	return list
}

func (s *Server) handleBackupSettings(w http.ResponseWriter, r *http.Request) {
	var in ClientBackups
	if !readJSON(w, r, &in) {
		return
	}
	if in.Local < 0 || in.Local > 30 {
		apiError(w, 400, "bad_request")
		return
	}
	if err := s.setSetting("client_backups", in); err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, userFrom(r), "backup.settings", "", true, "")
	writeJSON(w, 200, in)
}

// checkClientPlan holds a client's plan to what clients may have. The code
// of the refusal, or "".
func (s *Server) checkClientPlan(u *User, p *Plan, st *Storage, id int64) string {
	set := s.clientBackups()
	if !set.Own {
		return "backups_own_off"
	}
	var plans, local int
	if s.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(CASE WHEN st.type = 'local' THEN 1 ELSE 0 END), 0) FROM backup_plans p JOIN backup_storages st ON st.id = p.storage_id
		WHERE p.user_id = ? AND p.id <> ?`, u.ID, id).Scan(&plans, &local) != nil {
		return "internal"
	}
	if plans >= clientMaxPlans {
		return "backup_too_many_plans"
	}
	if st.Type == "local" {
		// One plan, so that the number of copies means what it says.
		if local > 0 {
			return "backup_one_local"
		}
		p.Keep = min(p.Keep, set.Local)
	}
	p.Keep = min(p.Keep, clientMaxKeep)
	return ""
}

var errRestoreForeign = errors.New("the copy could not be put back: ask the administrator")

// restoreCheck: may this archive be put back where it came from? client is
// who asks, nil for an administrator. The code of the refusal and its
// detail, or the site's owner and folder.
func (s *Server) restoreCheck(b *Backup, it *BackupItem, client *User) (owner, dir, code, msg string) {
	theirs := func(id sql.NullInt64) bool { return client == nil || (id.Valid && id.Int64 == client.ID) }
	// What lay in a client's storage was in their hands; it goes into the
	// databases only as the very file this server made.
	if b.UserID != nil && it.SHA256 == "" {
		return "", "", "restore_unproven", ""
	}
	var uid sql.NullInt64
	switch it.Kind {
	case "site":
		var docRoot string
		err := s.db.QueryRow(`SELECT u.name, s.doc_root, u.panel_user_id FROM sites s JOIN sysusers u ON u.id = s.sysuser_id WHERE s.domain = ? AND s.status != 'deleting'`, it.Domain).
			Scan(&owner, &docRoot, &uid)
		if err != nil || !theirs(uid) {
			return "", "", "restore_site_missing", ""
		}
		// Another owner's files do not go over someone else's site.
		if it.Owner != "" && it.Owner != owner {
			return "", "", "restore_owner_changed", it.Owner
		}
		return owner, siteFolderOf(docRoot, it.Domain), "", ""
	case "mail":
		if s.db.QueryRow(`SELECT user_id FROM mail_domains WHERE name = ?`, it.Domain).Scan(&uid) != nil || !theirs(uid) {
			return "", "", "restore_mail_missing", ""
		}
	case "db":
		if s.db.QueryRow(`SELECT user_id FROM databases WHERE engine = ? AND name = ? AND trashed = 0`, it.Engine, it.DB).Scan(&uid) != nil || !theirs(uid) {
			return "", "", "restore_db_missing", ""
		}
		// PostgreSQL runs the owner's functions while a dump is loaded, in
		// a superuser's session: the administrator decides on that.
		if client != nil && it.Engine == "pgsql" {
			return "", "", "restore_pg_admin", ""
		}
	case "docker":
		// Put back even when the app was deleted. Clients have the copies
		// beside their apps and do not see these.
		if client != nil || !agent.ValidDockerApp(it.App) || it.SHA256 == "" {
			return "", "", "restore_unproven", ""
		}
		// One client's data does not come to another, whoever has the name now.
		// Whether the app there is the same one, the agent looks itself.
		if id := s.dockerOwner(it.App); id != 0 && s.userGenOf(id) != it.OwnerGen {
			return "", "", "restore_app_changed", ""
		}
	default:
		return "", "", "restore_pulled", ""
	}
	return "", "", "", ""
}

// backupKind is the task's kind: clients' have a lane of their own, so a
// slow storage of theirs never holds up the server's own backups.
func backupKind(u *int64, what string) string {
	if u != nil {
		return "cbackup." + what
	}
	return "backup." + what
}

// backupTasks are the targets of u's backup tasks under way.
func (s *Server) backupTasks(u *User) []string {
	list := []string{}
	q, args := `SELECT target FROM tasks WHERE kind LIKE 'backup.%' AND status IN ('queued','running')`, []any{}
	if !u.IsAdmin() {
		q, args = `SELECT target FROM tasks WHERE kind LIKE 'cbackup.%' AND user_id = ? AND status IN ('queued','running')`, []any{u.ID}
	}
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return list
	}
	defer rows.Close()
	for rows.Next() {
		var t string
		if rows.Scan(&t) == nil {
			list = append(list, t)
		}
	}
	return list
}

func fileParams(b *Backup, it *BackupItem, t agent.BackupTarget) agent.BackupFileParams {
	return agent.BackupFileParams{Run: b.Run, File: it.File, Target: t, Password: b.password, Size: it.Size, SHA256: it.SHA256, Repo: b.repo, Snap: it.Snap}
}

// label names a run to whoever works with it: a client is not told the
// name of the administrators' plan.
func (b *Backup) label() string {
	if b.ByAdmin {
		day, _, _ := strings.Cut(b.Run, "-")
		return day
	}
	return b.Run
}
