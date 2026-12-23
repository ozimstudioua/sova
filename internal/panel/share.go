package panel

import (
	"database/sql"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"sova/internal/agent"
	"sova/internal/auth"
	"sova/internal/fsop"
)

// Sharing one site: its owner makes a link, the person who opens it gets an
// account of their own (or uses the one they have) and may do with this site
// what was allowed, until it is taken back.
//
// siteFor, dbFor and ownerFor know only what is the user's own. A handler
// serves shared sites only if it asks for that by name (siteShared, dbShared,
// filesFor), so a new one is closed until somebody opens it. Accounts made by
// an invitation are held by guestGate besides: they may call the listed
// routes and nothing else.

type siteRights struct {
	Files     bool `json:"files"` // and Git deploys
	Databases bool `json:"databases"`
}

const (
	inviteDays = 7
	maxShares  = 20
)

// guestRoutes are all a guest may call.
var guestRoutes = map[string]bool{}

func init() {
	for _, p := range strings.Split(strings.TrimSpace(`
POST /api/auth/impersonate/end
PATCH /api/profile
POST /api/profile/password
POST /api/profile/totp/setup
POST /api/profile/totp/enable
POST /api/profile/totp/disable
GET /api/profile/sessions
DELETE /api/profile/sessions/{id}
GET /api/profile/devices
DELETE /api/profile/devices/{id}
GET /api/audit
GET /api/tasks
GET /api/now
GET /api/sites
GET /api/sites/{id}
GET /api/sites/{id}/traffic
GET /api/sites/{id}/log
GET /api/sites/{id}/git
POST /api/sites/{id}/git/deploy
GET /api/databases
GET /api/databases/{id}/export
GET /api/databases/{id}/import
POST /api/databases/{id}/import
DELETE /api/databases/{id}/import
POST /api/databases/{id}/import/upload
GET /api/databases/{id}/import/upload/{token}
PUT /api/databases/{id}/import/upload/{token}
GET /api/files
GET /api/files/{owner}/list
GET /api/files/{owner}/read
PUT /api/files/{owner}/write
POST /api/files/{owner}/op
PUT /api/files/{owner}/upload
GET /api/files/{owner}/download`), "\n") {
		guestRoutes[p] = true
	}
}

func guestGate(pattern string, next http.HandlerFunc) http.HandlerFunc {
	if guestRoutes[pattern] {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if userFrom(r).Guest {
			apiError(w, http.StatusForbidden, "forbidden")
			return
		}
		next(w, r)
	}
}

// sharedWith: the sites others let the user in to. Not those in the trash or
// of a client who is switched off.
func (s *Server) sharedWith(u *User) map[int64]siteRights {
	rows, err := s.db.Query(`SELECT a.site_id, a.files, a.databases FROM site_access a
		JOIN sites s ON s.id = a.site_id JOIN sysusers o ON o.id = s.sysuser_id LEFT JOIN users h ON h.id = o.panel_user_id
		WHERE a.user_id = ? AND s.trashed = 0 AND s.status <> 'deleting' AND o.trashed = 0 AND COALESCE(h.status, 'active') = 'active'`, u.ID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	m := map[int64]siteRights{}
	for rows.Next() {
		var id int64
		var g siteRights
		if rows.Scan(&id, &g.Files, &g.Databases) == nil {
			m[id] = g
		}
	}
	return m
}

const (
	rightView = iota
	rightFiles
	rightDatabases
)

func (g siteRights) has(right int) bool {
	return right == rightView || right == rightFiles && g.Files || right == rightDatabases && g.Databases
}

// siteShared is siteFor that also takes a site shared with that right.
func (s *Server) siteShared(w http.ResponseWriter, r *http.Request, right int) (*Site, bool) {
	u := userFrom(r)
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || s.canSeeSite(u, id) {
		return s.siteFor(w, r)
	}
	g, ok := s.sharedWith(u)[id]
	if !ok {
		apiError(w, 404, "not_found")
		return nil, false
	}
	if !g.has(right) {
		apiError(w, 403, "share_denied")
		return nil, false
	}
	x, err := scanSite(s.db.QueryRow(`SELECT `+siteCols+siteFrom+`WHERE s.id = ?`, id))
	if err != nil {
		apiError(w, 404, "not_found")
		return nil, false
	}
	s.loadAliases(x)
	x.Access = &g
	return x, true
}

// dbShared is dbFor that also takes the databases of shared sites. payer is
// whose plan the space comes from.
func (s *Server) dbShared(w http.ResponseWriter, r *http.Request) (d *Database, payer *User, ok bool) {
	u := userFrom(r)
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err == nil && !u.IsAdmin() {
		d, err := scanDB(s.db.QueryRow(`SELECT `+dbCols+`WHERE d.id = ? AND d.trashed = 0`, id))
		if err == nil && d.SiteID != nil && (d.UserID == nil || *d.UserID != u.ID) && s.sharedWith(u)[*d.SiteID].Databases {
			s.loadDBUsers(d)
			d.Shared = true
			payer := s.payerOf(d.UserID)
			if payer == nil {
				apiError(w, 500, "internal")
				return nil, nil, false
			}
			return d, payer, true
		}
	}
	d, ok = s.dbFor(w, r)
	return d, u, ok
}

// payerOf: the client with that id; administrators have no plan.
func (s *Server) payerOf(id *int64) *User {
	if id != nil {
		if h, err := scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE id = ?`, *id)); err == nil {
			return h
		}
		return nil
	}
	return &User{Role: "admin"}
}

// fileScope is where in an owner's data/ a request may work. Without roots:
// everywhere, the files are the user's own.
type fileScope struct {
	owner string
	roots []string
	payer *User
}

// at splits a path into the root it is under and the rest. The agent works
// inside that root, so a link in it leads nowhere else.
func (f fileScope) at(p string) (within, rel string, ok bool) {
	if f.roots == nil {
		return "", p, true
	}
	c, err := fsop.Clean(p)
	if err != nil {
		return "", "", false
	}
	for _, root := range f.roots {
		if c == root {
			return root, ".", true
		}
		if rest, under := strings.CutPrefix(c, root+"/"); under {
			return root, rest, true
		}
	}
	return "", "", false
}

// op turns an action on paths under data/ into one inside a shared root.
// Every path it needs must be there, under the same root and not the root.
func (f fileScope) op(op fsop.Op) (fsop.Op, string, bool) {
	if f.roots == nil {
		return op, "", true
	}
	within := ""
	move := func(p string, mayBeRoot bool) (string, bool) {
		w, rel, ok := f.at(p)
		if !ok || rel == "." && !mayBeRoot || within != "" && within != w {
			return "", false
		}
		within = w
		return rel, true
	}
	out := fsop.Op{Op: op.Op, Mode: op.Mode, Recursive: op.Recursive, Overwrite: op.Overwrite}
	var path, paths, to bool
	switch op.Op {
	case "mkdir", "du":
		path = true
	case "rename", "copy", "extract":
		path, to = true, true
	case "compress":
		paths, to = true, true
	case "delete", "chmod":
		paths = true
	default:
		return out, "", false
	}
	ok := true
	if path {
		out.Path, ok = move(op.Path, op.Op == "du")
	}
	if ok && to {
		out.To, ok = move(op.To, op.Op == "extract")
	}
	if paths {
		ok = ok && len(op.Paths) > 0
		for _, p := range op.Paths {
			var rel string
			if ok {
				rel, ok = move(p, false)
			}
			out.Paths = append(out.Paths, rel)
		}
	}
	return out, within, ok
}

// sharedRoots: the folders of shared sites, by owner.
func (s *Server) sharedRoots(u *User) map[string]*sharedOwner {
	m := map[string]*sharedOwner{}
	for id, g := range s.sharedWith(u) {
		if !g.Files {
			continue
		}
		var owner, domain, root string
		var client *int64
		if s.db.QueryRow(`SELECT o.name, s.domain, s.doc_root, o.panel_user_id FROM sites s JOIN sysusers o ON o.id = s.sysuser_id WHERE s.id = ?`, id).Scan(&owner, &domain, &root, &client) != nil {
			continue
		}
		dir := s.siteFolder(id, root)
		if dir == "" {
			continue
		}
		if m[owner] == nil {
			m[owner] = &sharedOwner{client: client}
		}
		m[owner].sites = append(m[owner].sites, domain)
		m[owner].roots = append(m[owner].roots, dir)
	}
	return m
}

type sharedOwner struct {
	client *int64
	sites  []string
	roots  []string
}

// siteFolder is the folder under data/ that is this site's alone: the first
// one of its path, or the whole path when the first holds other sites too.
func (s *Server) siteFolder(id int64, docRoot string) string {
	docRoot = strings.Trim(docRoot, "/")
	if !agent.ValidDataDir(docRoot) {
		return ""
	}
	first, _, _ := strings.Cut(docRoot, "/")
	rows, err := s.db.Query(`SELECT doc_root FROM sites WHERE id <> ?1 AND sysuser_id = (SELECT sysuser_id FROM sites WHERE id = ?1)`, id)
	if err != nil {
		return ""
	}
	defer rows.Close()
	for rows.Next() {
		var other string
		if rows.Scan(&other) != nil {
			return ""
		}
		if f, _, _ := strings.Cut(strings.Trim(other, "/"), "/"); f == first {
			return "www/" + docRoot
		}
	}
	return "www/" + first
}

// filesFor is ownerFor that also takes owners of shared sites.
func (s *Server) filesFor(w http.ResponseWriter, r *http.Request) (fileScope, bool) {
	u, name := userFrom(r), r.PathValue("owner")
	if !u.IsAdmin() {
		own := false
		for _, o := range s.visibleOwners(u) {
			own = own || o.Name == name
		}
		if x := s.sharedRoots(u)[name]; !own && x != nil {
			payer := s.payerOf(x.client)
			if payer == nil {
				apiError(w, 500, "internal")
				return fileScope{}, false
			}
			return fileScope{owner: name, roots: x.roots, payer: payer}, true
		}
	}
	name, ok := s.ownerFor(w, r)
	return fileScope{owner: name, payer: u}, ok
}

// ---- the owner's side ----

type siteShare struct {
	ID        int64  `json:"id"`
	Login     string `json:"login"` // "" until the invitation is used
	Note      string `json:"note"`
	CreatedAt int64  `json:"created_at"`
	ExpiresAt int64  `json:"expires_at"`
	SeenAt    int64  `json:"seen_at"`
	siteRights
}

func (s *Server) handleShares(w http.ResponseWriter, r *http.Request) {
	x, ok := s.siteFor(w, r)
	if !ok {
		return
	}
	rows, err := s.db.Query(`SELECT a.id, COALESCE(u.login, ''), a.note, a.files, a.databases, a.created_at, a.expires_at, COALESCE(u.last_login_at, 0)
		FROM site_access a LEFT JOIN users u ON u.id = a.user_id WHERE a.site_id = ? ORDER BY a.id`, x.ID)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	defer rows.Close()
	list := []siteShare{}
	for rows.Next() {
		var a siteShare
		if rows.Scan(&a.ID, &a.Login, &a.Note, &a.Files, &a.Databases, &a.CreatedAt, &a.ExpiresAt, &a.SeenAt) == nil {
			list = append(list, a)
		}
	}
	// PHP of all the owner's sites runs as one account: who may edit the
	// files of one can reach the others with code of their own.
	near, _ := s.column(`SELECT domain FROM sites WHERE sysuser_id = ? AND id <> ? AND trashed = 0 ORDER BY domain`, x.OwnerID, x.ID)
	if near == nil {
		near = []string{}
	}
	writeJSON(w, 200, map[string]any{"people": list, "neighbours": near})
}

func (s *Server) handleShareAdd(w http.ResponseWriter, r *http.Request) {
	x, ok := s.siteFor(w, r)
	if !ok {
		return
	}
	var in struct {
		Note string `json:"note"`
		siteRights
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Databases && !userFrom(r).tokenMay("databases") {
		apiError(w, 403, "token_forbidden", "databases")
		return
	}
	if x.Mode == "panel" || x.Mode == "billing" || agent.KeptOwner(x.Owner) {
		apiError(w, 409, "share_unsupported")
		return
	}
	var n int
	_, _ = s.db.Exec(`DELETE FROM site_access WHERE user_id IS NULL AND expires_at < unixepoch()`)
	if s.db.QueryRow(`SELECT COUNT(*) FROM site_access WHERE site_id = ?`, x.ID).Scan(&n) != nil || n >= maxShares {
		apiError(w, 409, "share_many")
		return
	}
	token, hash := auth.NewToken()
	note := cutRunes(strings.TrimSpace(in.Note), 80)
	if _, err := s.db.Exec(`INSERT INTO site_access (site_id, note, files, databases, token_hash, expires_at) VALUES (?,?,?,?,?,?)`,
		x.ID, note, in.Files, in.Databases, hash, time.Now().AddDate(0, 0, inviteDays).Unix()); err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, userFrom(r), "share.invite", x.Domain, true, note)
	writeJSON(w, 201, map[string]any{"token": token, "days": inviteDays})
}

// shareFor finds a person of the site for the one who owns it.
func (s *Server) shareFor(w http.ResponseWriter, r *http.Request) (x *Site, id int64, who string, ok bool) {
	if x, ok = s.siteFor(w, r); !ok {
		return
	}
	err := s.db.QueryRow(`SELECT a.id, COALESCE(u.login, a.note) FROM site_access a LEFT JOIN users u ON u.id = a.user_id WHERE a.id = ? AND a.site_id = ?`,
		r.PathValue("aid"), x.ID).Scan(&id, &who)
	if err != nil {
		apiError(w, 404, "not_found")
		return nil, 0, "", false
	}
	return x, id, who, true
}

func (s *Server) handleShareUpdate(w http.ResponseWriter, r *http.Request) {
	x, id, who, ok := s.shareFor(w, r)
	if !ok {
		return
	}
	var in siteRights
	if !readJSON(w, r, &in) {
		return
	}
	if in.Databases && !userFrom(r).tokenMay("databases") {
		apiError(w, 403, "token_forbidden", "databases")
		return
	}
	if _, err := s.db.Exec(`UPDATE site_access SET files = ?, databases = ? WHERE id = ?`, in.Files, in.Databases, id); err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, userFrom(r), "share.rights", x.Domain, true, who)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleShareDelete(w http.ResponseWriter, r *http.Request) {
	x, id, who, ok := s.shareFor(w, r)
	if !ok {
		return
	}
	if _, err := s.db.Exec(`DELETE FROM site_access WHERE id = ?`, id); err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, userFrom(r), "share.revoke", x.Domain, true, who)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// ---- the invited one's side: no session needed, the token is the key ----

type invite struct {
	ID     int64
	SiteID int64
	Domain string
	siteRights
}

var errInvite = errors.New("no such invitation")

func (s *Server) findInvite(w http.ResponseWriter, r *http.Request, token string) (*invite, bool) {
	ip := limitKey(clientIP(r))
	if blocked, _ := s.inviteLimit.Blocked(ip); blocked {
		apiError(w, http.StatusTooManyRequests, "too_many_attempts")
		return nil, false
	}
	var v invite
	err := s.db.QueryRow(`SELECT a.id, s.id, s.domain, a.files, a.databases FROM site_access a
		JOIN sites s ON s.id = a.site_id JOIN sysusers o ON o.id = s.sysuser_id LEFT JOIN users h ON h.id = o.panel_user_id
		WHERE a.token_hash = ? AND a.token_hash <> '' AND a.user_id IS NULL AND a.expires_at > unixepoch() AND s.trashed = 0 AND o.trashed = 0
		AND COALESCE(h.status, 'active') = 'active'`, auth.HashToken(token)).Scan(&v.ID, &v.SiteID, &v.Domain, &v.Files, &v.Databases)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			apiError(w, 500, "internal")
			return nil, false
		}
		s.inviteLimit.Fail(ip)
		apiError(w, 404, "invite_gone")
		return nil, false
	}
	return &v, true
}

func (s *Server) handleInvite(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token string `json:"token"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	v, ok := s.findInvite(w, r, in.Token)
	if !ok {
		return
	}
	me := ""
	if u, _, pending, err := s.lookupSession(r); err == nil && !pending {
		me = u.Login
	}
	writeJSON(w, 200, map[string]any{"domain": v.Domain, "files": v.Files, "databases": v.Databases, "login": me})
}

var inviteLogin = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,31}$`)

// takeInvite gives the invitation to the user, once.
func takeInvite(tx *sql.Tx, v *invite, user int64) error {
	// Someone invited anew has the new rights instead of the old ones.
	if _, err := tx.Exec(`DELETE FROM site_access WHERE site_id = ? AND user_id = ?`, v.SiteID, user); err != nil {
		return err
	}
	res, err := tx.Exec(`UPDATE site_access SET user_id = ?, token_hash = '', expires_at = 0 WHERE id = ? AND user_id IS NULL`, user, v.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errInvite
	}
	return nil
}

func (s *Server) handleInviteAccept(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token    string `json:"token"`
		Mine     bool   `json:"mine"` // with the account signed in here
		Login    string `json:"login"`
		Password string `json:"password"`
		Lang     string `json:"lang"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	v, ok := s.findInvite(w, r, in.Token)
	if !ok {
		return
	}
	if in.Mine {
		u, _, pending, err := s.lookupSession(r)
		if err != nil || pending {
			apiError(w, 401, "unauthorized")
			return
		}
		if u.Impersonator != "" {
			apiError(w, 403, "forbidden")
			return
		}
		if s.canSeeSite(u, v.SiteID) {
			apiError(w, 409, "invite_own")
			return
		}
		if !s.inviteTaken(w, s.inTx(func(tx *sql.Tx) error { return takeInvite(tx, v, u.ID) })) {
			return
		}
		s.audit(r, u, "share.join", v.Domain, true, "")
		writeJSON(w, 200, map[string]any{"user": s.publicUser(u)})
		return
	}
	in.Login = strings.ToLower(strings.TrimSpace(in.Login))
	if !inviteLogin.MatchString(in.Login) {
		apiError(w, 400, "invalid_login")
		return
	}
	// The name of a system account or of somebody's sites is not free.
	var n int
	if !s.loginFreeForSystem(in.Login) || s.db.QueryRow(`SELECT (SELECT COUNT(*) FROM users WHERE login = ?1) + (SELECT COUNT(*) FROM sysusers WHERE name = ?1)`, in.Login).Scan(&n) != nil || n > 0 {
		apiError(w, 409, "login_taken")
		return
	}
	if err := auth.ValidatePassword(in.Password); err != nil {
		apiError(w, 400, err.Error())
		return
	}
	hash, err := auth.HashPassword(in.Password)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	if in.Lang != "en" {
		in.Lang = "uk"
	}
	var id int64
	if !s.inviteTaken(w, s.inTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`INSERT INTO users (login, password_hash, role, lang, guest) VALUES (?,?,'user',?,1)`, in.Login, hash, in.Lang)
		if err != nil {
			return err
		}
		id, _ = res.LastInsertId()
		return takeInvite(tx, v, id)
	})) {
		return
	}
	if err := s.newSession(w, r, id, hash, false, ""); err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, &User{ID: id, Login: in.Login}, "share.join", v.Domain, true, "")
	s.finishLogin(w, r, id, in.Login)
}

func (s *Server) inviteTaken(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return true
	case errors.Is(err, errInvite):
		apiError(w, 404, "invite_gone")
	case strings.Contains(err.Error(), "UNIQUE"):
		apiError(w, 409, "login_taken")
	default:
		apiError(w, 500, "internal")
	}
	return false
}

func (s *Server) guestHasDatabases(u *User) bool {
	for _, g := range s.sharedWith(u) {
		if g.Databases {
			return true
		}
	}
	return false
}
