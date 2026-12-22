package panel

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"sova/internal/agent"
	"sova/internal/fsop"
)

// The trash. A deleted site, database, user, owner account or file stops
// working at once but stays on the server for some time, from where it can
// be put back as it was. With no time set it goes for good right away, the
// same way: through the trash, purged at once.
//
// The rows of sites, databases, users and owner accounts stay in their
// tables with trashed = 1, so their names stay taken and everything that
// refers to them is there when they come back. What touches the server is
// done by the tasks trash.close, trash.open and trash.purge; each looks at
// the item's state first, and trashLoop repeats what failed.

const (
	trashKey      = "trash_hours"
	trashDefault  = 24
	trashMaxHours = 90 * 24
	trashRetry    = 30 * 60 // seconds between tries of what failed
)

// trashHours is how long deleted things are kept; 0: not at all.
func (s *Server) trashHours() int {
	h := trashDefault
	s.getSetting(trashKey, &h)
	return min(max(h, 0), trashMaxHours)
}

// trashTables: where the rows of a kind are.
var trashTables = map[string]string{"site": "sites", "db": "databases", "user": "users", "owner": "sysusers"}

// trashRank orders a purge: nothing goes before what depends on it.
var trashRank = map[string]int{"files": 0, "db": 1, "site": 2, "owner": 3, "user": 4}

type trashData struct {
	ManagedLog bool     `json:"managed_log,omitempty"`
	Files      bool     `json:"files,omitempty"`  // site: with its files; owner: with the home folder
	Zone       bool     `json:"zone,omitempty"`   // site: with the DNS zone of its name, when it goes for good
	Mail       bool     `json:"mail,omitempty"`   // site: with the mail domain of its name and its mailboxes, the same
	Status     string   `json:"status,omitempty"` // user: what it was
	Engine     string   `json:"engine,omitempty"` // db
	Owner      string   `json:"owner,omitempty"`  // files: whose
	Token      string   `json:"token,omitempty"`  // files: the folder in .trash
	Paths      []string `json:"paths,omitempty"`  // files: where they were
}

type trashItem struct {
	ID        int64     `json:"id"`
	Kind      string    `json:"kind"`
	Name      string    `json:"name"`
	Parent    *int64    `json:"parent"`
	State     string    `json:"state"`
	Error     string    `json:"error"`
	Login     string    `json:"login"`
	CreatedAt int64     `json:"created_at"`
	PurgeAt   int64     `json:"purge_at"`
	Data      trashData `json:"data"`
	ref       int64
	by        sql.NullInt64
}

const trashCols = `id, kind, ref, name, parent, data, state, error, login, deleted_by, created_at, purge_at FROM trash `

func scanTrash(row interface{ Scan(...any) error }) (*trashItem, error) {
	var x trashItem
	var parent sql.NullInt64
	var data string
	if err := row.Scan(&x.ID, &x.Kind, &x.ref, &x.Name, &parent, &data, &x.State, &x.Error, &x.Login, &x.by, &x.CreatedAt, &x.PurgeAt); err != nil {
		return nil, err
	}
	if parent.Valid {
		x.Parent = &parent.Int64
	}
	return &x, json.Unmarshal([]byte(data), &x.Data)
}

func (s *Server) trashItem(id int64) (*trashItem, error) {
	return scanTrash(s.db.QueryRow(`SELECT `+trashCols+`WHERE id = ?`, id))
}

func (s *Server) trashItems(where string, args ...any) ([]*trashItem, error) {
	rows, err := s.db.Query(`SELECT `+trashCols+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []*trashItem{}
	for rows.Next() {
		x, err := scanTrash(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, x)
	}
	return list, rows.Err()
}

// inTrash tells whether the row of that name is in the trash. where is
// column names of ours, never input.
func (s *Server) inTrash(table, where, name string) bool {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE trashed = 1 AND `+where+` = ?`, name).Scan(&n)
	return n > 0
}

// takenCode: why a host name that is taken cannot be used.
func (s *Server) takenCode(name string) string {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM sites s WHERE s.trashed = 1 AND (s.domain = ?1 OR (s.www <> 'none' AND 'www.' || s.domain = ?1)
		OR EXISTS (SELECT 1 FROM site_aliases a WHERE a.site_id = s.id AND a.name = ?1))`, name).Scan(&n)
	if n > 0 {
		return "name_in_trash"
	}
	return "name_taken"
}

// ---- putting in ----

// thrown is one thing to put in the trash.
type thrown struct {
	kind string
	ref  int64
	name string
	data trashData
}

// throwAway puts things in the trash together: the first is what was asked
// for, the rest belong to it. It answers when they go for good, 0: now.
// errChanged: one of them is there already.
func (s *Server) throwAway(u *User, list []thrown) (purgeAt int64, err error) {
	hours := s.trashHours()
	at := time.Now().Unix() + int64(hours)*3600
	state, task := "closing", "trash.close"
	if hours == 0 {
		state, task = "purging", "trash.purge"
	}
	type made struct {
		id int64
		t  thrown
	}
	err = s.inTx(func(tx *sql.Tx) error {
		var ids []made
		var parent any
		for i, t := range list {
			set := `trashed = 1`
			switch t.kind {
			case "site":
				set += `, status = 'deleting'`
			case "user":
				if !u.IsAdmin() {
					var ok bool
					if tx.QueryRow("SELECT shop=(SELECT id FROM billing_shops WHERE reseller=? AND enabled=1) AND guest=0 AND role='user' FROM users WHERE id=?", u.ID, t.ref).Scan(&ok) != nil || !ok {
						return errChanged
					}
				}
				if err := canRemoveReseller(tx, t.ref); err != nil {
					return err
				}
				set += `, status = 'disabled'`
			}
			if table := trashTables[t.kind]; table != "" {
				res, err := tx.Exec(`UPDATE `+table+` SET `+set+` WHERE id = ? AND trashed = 0`, t.ref)
				if err != nil {
					return err
				}
				n, _ := res.RowsAffected()
				if n != 1 {
					return errChanged
				}
				// One that is still being put back has its item yet.
				if err := tx.QueryRow(`SELECT COUNT(*) FROM trash WHERE kind = ? AND ref = ?`, t.kind, t.ref).Scan(&n); err != nil {
					return err
				} else if n > 0 {
					return errChanged
				}
			}
			if t.kind == "user" {
				if _, err := tx.Exec(`DELETE FROM sessions WHERE user_id = ?`, t.ref); err != nil {
					return err
				}
			}
			data, _ := json.Marshal(t.data)
			res, err := tx.Exec(`INSERT INTO trash (kind, ref, name, parent, data, state, deleted_by, login, purge_at) VALUES (?,?,?,?,?,?,?,?,?)`,
				t.kind, t.ref, t.name, parent, string(data), state, u.ID, u.Login, at)
			if err != nil {
				return err
			}
			id, _ := res.LastInsertId()
			if i == 0 {
				parent = id
			}
			ids = append(ids, made{id, t})
		}
		sort.SliceStable(ids, func(i, j int) bool { return trashRank[ids[i].t.kind] < trashRank[ids[j].t.kind] })
		for _, x := range ids {
			if _, err := enqueueTx(tx, task, nil, u, x.t.name, trashTask{x.id}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	s.wakeFor(task)
	if hours == 0 {
		at = 0
	}
	return at, nil
}

type trashTask struct {
	ID int64 `json:"id"`
}

func (s *Server) throwError(w http.ResponseWriter, err error) {
	if errors.Is(err, errTransferRequired) {
		apiError(w, 409, "reseller_transfer_required")
		return
	}
	if errors.Is(err, errChanged) {
		apiError(w, 404, "not_found")
		return
	}
	apiError(w, 500, "internal")
}

func (s *Server) handleSiteDelete(w http.ResponseWriter, r *http.Request) {
	x, ok := s.siteFor(w, r)
	if !ok {
		return
	}
	if x.Status == "deleting" {
		apiError(w, 409, "site_busy")
		return
	}
	q := r.URL.Query()
	files := q.Get("files") == "1"
	if files {
		// Removing the folder would take another site's files with it.
		if other := s.docRootShared(x.OwnerID, x.ID, x.DocRoot); other != "" {
			apiError(w, 409, "doc_root_shared", other)
			return
		}
	}
	u := userFrom(r)
	// The DNS zone and the mail domain of the site's name: they would keep
	// the name taken. They go when the site leaves the trash for good.
	zone, mail := q.Get("zone") == "1", q.Get("mail") == "1"
	if zone && !s.ownsName(u, "dns_zones", x.Domain) || mail && !s.ownsName(u, "mail_domains", x.Domain) {
		apiError(w, 404, "not_found")
		return
	}
	list := []thrown{{kind: "site", ref: x.ID, name: x.Domain, data: trashData{Files: files, Zone: zone, Mail: mail}}}
	// db: ids of the site's databases to go with it.
	var names []string
	for _, v := range strings.FieldsFunc(q.Get("db"), func(c rune) bool { return c == ',' }) {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			apiError(w, 400, "bad_request")
			return
		}
		d, err := scanDB(s.db.QueryRow(`SELECT `+dbCols+`WHERE d.id = ? AND d.site_id = ? AND d.trashed = 0`, id, x.ID))
		if err != nil || !u.IsAdmin() && (d.UserID == nil || *d.UserID != u.ID) {
			apiError(w, 404, "not_found")
			return
		}
		list = append(list, thrown{kind: "db", ref: d.ID, name: d.Name, data: trashData{Engine: d.Engine}})
		names = append(names, d.Name)
	}
	at, err := s.throwAway(u, list)
	if err != nil {
		s.throwError(w, err)
		return
	}
	details := map[bool]string{true: "with files", false: "files kept"}[files]
	if zone {
		details += ", DNS zone"
	}
	if mail {
		details += ", mail"
	}
	if len(names) > 0 {
		details += ", databases: " + strings.Join(names, ", ")
	}
	s.audit(r, u, "site.delete", x.Domain, true, details)
	writeJSON(w, 202, map[string]any{"ok": true, "purge_at": at})
}

func (s *Server) handleDBDelete(w http.ResponseWriter, r *http.Request) {
	d, ok := s.dbFor(w, r)
	if !ok {
		return
	}
	if s.importingDBs()[d.ID] {
		apiError(w, 409, "db_importing")
		return
	}
	u := userFrom(r)
	at, err := s.throwAway(u, []thrown{{kind: "db", ref: d.ID, name: d.Name, data: trashData{Engine: d.Engine}}})
	if err != nil {
		s.throwError(w, err)
		return
	}
	s.audit(r, u, "db.delete", d.Engine+":"+d.Name, true, "")
	writeJSON(w, 200, map[string]any{"ok": true, "purge_at": at})
}

func (s *Server) handleSysUserDelete(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var name string
	var sites int
	if err := s.db.QueryRow(`SELECT name, (SELECT COUNT(*) FROM sites WHERE sysuser_id = sysusers.id AND trashed = 0) FROM sysusers WHERE id = ? AND trashed = 0`, id).Scan(&name, &sites); err != nil {
		apiError(w, 404, "not_found")
		return
	}
	if sites > 0 {
		apiError(w, 400, "owner_has_sites")
		return
	}
	u := userFrom(r)
	home := r.URL.Query().Get("home") == "1"
	at, err := s.throwAway(u, []thrown{{kind: "owner", ref: id, name: name, data: trashData{Files: home}}})
	if err != nil {
		s.throwError(w, err)
		return
	}
	s.audit(r, u, "sysuser.delete", name, true, map[bool]string{true: "with files", false: ""}[home])
	writeJSON(w, 202, map[string]any{"ok": true, "purge_at": at})
}

// handleUserDelete deletes a user and, when asked, what is theirs: ?sites=1,
// with files=1 also the files and the owner accounts, ?db=1 the databases.
// The rest stays and becomes the administrators' once the user is gone.
func (s *Server) handleUserDelete(w http.ResponseWriter, r *http.Request) {
	t, ok := s.targetUser(w, r)
	if !ok {
		return
	}
	me := userFrom(r)
	if t.ID == me.ID {
		apiError(w, 400, "cannot_delete_self")
		return
	}
	if me.ViaToken && t.IsAdmin() {
		apiError(w, 403, "token_forbidden")
		return
	}
	if t.IsAdmin() {
		var n int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM users WHERE role = 'admin' AND status = 'active' AND id <> ?`, t.ID).Scan(&n); err != nil {
			apiError(w, 500, "internal")
			return
		}
		if n == 0 {
			apiError(w, 400, "last_admin")
			return
		}
	}
	q := r.URL.Query()
	list := []thrown{{kind: "user", ref: t.ID, name: t.Login, data: trashData{Status: t.Status}}}
	add := func(kind, query string, data func(string) trashData) error {
		rows, err := s.db.Query(query, t.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			x := thrown{kind: kind}
			var extra string
			if err := rows.Scan(&x.ref, &x.name, &extra); err != nil {
				return err
			}
			if kind == "owner" && agent.KeptOwner(x.name) {
				continue // an account from before the panel is not its to delete
			}
			x.data = data(extra)
			list = append(list, x)
		}
		return rows.Err()
	}
	var err error
	var details []string
	if q.Get("db") == "1" {
		err = add("db", `SELECT id, name, engine FROM databases WHERE user_id = ? AND trashed = 0 ORDER BY name`, func(e string) trashData { return trashData{Engine: e} })
		details = append(details, "databases")
	}
	files := q.Get("files") == "1"
	if err == nil && q.Get("sites") == "1" {
		data := func(string) trashData { return trashData{Files: files} }
		// What is being removed already goes its own way.
		err = add("site", `SELECT s.id, s.domain, '' FROM sites s JOIN sysusers o ON o.id = s.sysuser_id WHERE o.panel_user_id = ? AND s.trashed = 0 AND s.status <> 'deleting' ORDER BY s.domain`, data)
		details = append(details, "sites")
		if err == nil && files {
			err = add("owner", `SELECT id, name, '' FROM sysusers WHERE panel_user_id = ? AND trashed = 0 ORDER BY name`, data)
			details = append(details, "files")
		}
	}
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	at, err := s.throwAway(me, list)
	if err != nil {
		s.throwError(w, err)
		return
	}
	if len(details) > 0 {
		details[0] = "with " + details[0]
	}
	s.audit(r, me, "user.delete", t.Login, true, strings.Join(details, ", "))
	writeJSON(w, 200, map[string]any{"ok": true, "purge_at": at})
}

// trashFiles moves files to the trash instead of deleting them. It reports
// false when they are to be deleted at once: no trash, or asked for.
func (s *Server) trashFiles(w http.ResponseWriter, r *http.Request, owner string, op fsop.Op) bool {
	hours := s.trashHours()
	if hours == 0 || op.Forever || len(op.Paths) == 0 {
		return false
	}
	paths := make([]string, 0, len(op.Paths))
	for _, p := range op.Paths {
		c, err := fsop.Clean(p)
		if err != nil || c == "." || fsop.InTrash(c) {
			apiError(w, 400, "invalid_path")
			return true
		}
		paths = append(paths, c)
	}
	u := userFrom(r)
	target := owner + ":" + cutRunes(strings.Join(paths, ", "), 300)
	x, err := s.throwFiles(r.Context(), u, owner, paths, hours)
	if err != nil {
		s.audit(r, u, "file.delete", target, false, err.Error())
		fsAPIError(w, err)
		return true
	}
	s.audit(r, u, "file.delete", target, true, "to the trash")
	writeJSON(w, 200, map[string]any{"ok": true, "purge_at": x.PurgeAt})
	return true
}

// throwFiles moves clean paths under the owner's data/ to the trash.
func (s *Server) throwFiles(ctx context.Context, u *User, owner string, paths []string, hours int) (*trashItem, error) {
	raw := make([]byte, 12)
	_, _ = rand.Read(raw)
	token := hex.EncodeToString(raw)
	name := paths[0]
	if len(paths) > 1 {
		name += fmt.Sprintf(" +%d", len(paths)-1)
	}
	// Recorded first: files in the trash that the panel does not know of
	// would never leave it.
	item := trashData{Owner: owner, Token: token, Paths: paths}
	item.ManagedLog = u.IsAdmin() && len(paths) == 1 && strings.HasPrefix(paths[0], "logs/") && !agent.KeptOwner(owner)
	data, _ := json.Marshal(item)
	at := time.Now().Unix() + int64(hours)*3600
	res, err := s.db.Exec(`INSERT INTO trash (kind, name, data, state, deleted_by, login, purge_at) VALUES ('files',?,?,'in',?,?,?)`, name, string(data), u.ID, u.Login, at)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	if item.ManagedLog {
		err = s.callLogTrash(context.WithoutCancel(ctx), item, "trash")
	} else {
		err = s.agent.CallTimeout(context.WithoutCancel(ctx), 30*time.Minute, "fs", agent.FSParams{Owner: owner, Op: fsop.Op{Op: "trash", Paths: paths, To: token}}, nil)
	}
	if err != nil {
		// An answer that was lost may hide a move that was made: only a
		// refusal by the file system takes the record back.
		if !errors.Is(err, agent.ErrUnavailable) {
			_, _ = s.db.Exec(`DELETE FROM trash WHERE id = ?`, id)
		}
		return nil, err
	}
	return s.trashItem(id)
}

func (s *Server) callLogTrash(ctx context.Context, data trashData, action string) error {
	if len(data.Paths) != 1 {
		return errors.New("invalid log path")
	}
	return s.agent.CallTimeout(ctx, 30*time.Minute, "logs.trash", agent.LogTrashParams{Owner: data.Owner, Token: data.Token, Path: data.Paths[0], Action: action}, nil)
}

// untrashFiles puts files back. replace: what has taken their place goes to
// the trash itself instead of being in the way.
func (s *Server) untrashFiles(ctx context.Context, u *User, x *trashItem, replace bool) error {
	ctx = context.WithoutCancel(ctx) // half of it is no good to anyone
	if x.Data.ManagedLog {
		if !u.IsAdmin() {
			return errors.New("permission denied")
		}
		if err := s.callLogTrash(ctx, x.Data, "restore"); err != nil {
			return err
		}
		_, err := s.db.Exec(`DELETE FROM trash WHERE id = ?`, x.ID)
		return err
	}
	call := func(op fsop.Op) error {
		return s.agent.CallTimeout(ctx, 30*time.Minute, "fs", agent.FSParams{Owner: x.Data.Owner, Op: op}, nil)
	}
	back := func(y *trashItem) error {
		// Old files in their old place are not news for the file watch.
		for _, p := range y.Data.Paths {
			q := s.panelWriting(x.Data.Owner, p, "files:"+u.Login)
			defer s.panelWrote(x.Data.Owner, q, true)
		}
		if err := call(fsop.Op{Op: "untrash", Paths: y.Data.Paths, To: y.Data.Token}); err != nil {
			return err
		}
		_, err := s.db.Exec(`DELETE FROM trash WHERE id = ?`, y.ID)
		return err
	}
	err := back(x)
	if err == nil || !replace || err.Error() != fsop.ErrExists.Error() {
		return err
	}
	var there []string
	for _, p := range x.Data.Paths {
		err := call(fsop.Op{Op: "stat", Path: p})
		if err == nil {
			there = append(there, p)
		} else if !strings.Contains(err.Error(), "no such file") {
			return err
		}
	}
	if len(there) == 0 {
		return back(x)
	}
	hours := s.trashHours()
	if hours == 0 {
		hours = 24 // the trash is off by now, but this was not asked to be lost
	}
	now, err := s.throwFiles(ctx, u, x.Data.Owner, there, hours)
	if err != nil {
		return err
	}
	if err := back(x); err != nil {
		if undo := back(now); undo != nil {
			s.log.Warn("files replaced from the trash stay in it", "owner", x.Data.Owner, "id", now.ID, "err", undo)
		}
		return err
	}
	return nil
}

// filesInTrash: were the files of this folder, or a folder around it, put in
// the trash during the life of the site?
func (s *Server) filesInTrash(site int64, owner, dir string) bool {
	items, err := s.trashItems(`WHERE kind = 'files' AND state = 'in' AND created_at >= (SELECT created_at FROM sites WHERE id = ?)`, site)
	if err != nil {
		return false
	}
	for _, x := range items {
		if x.Data.Owner == owner && slices.ContainsFunc(x.Data.Paths, func(p string) bool { return p == dir || strings.HasPrefix(dir, p+"/") }) {
			return true
		}
	}
	return false
}

// ---- the work on the server ----

// trashStep runs one step of an item and records how it went. The item is
// left alone unless it is still in the state the step is for.
func (s *Server) trashStep(ctx context.Context, params, state string, step func(*trashItem) error) error {
	var p trashTask
	if err := json.Unmarshal([]byte(params), &p); err != nil {
		return err
	}
	x, err := s.trashItem(p.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // put back, or gone
	}
	if err != nil {
		return err
	}
	if x.State != state {
		return nil
	}
	// The row it is about, and no other that got its id.
	if table := trashTables[x.Kind]; table != "" && state != "opening" {
		var n int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE id = ? AND trashed = 1`, x.ref).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			_, err := s.db.Exec(`DELETE FROM trash WHERE id = ?`, x.ID)
			return err
		}
	}
	if err := step(x); err != nil {
		if ctx.Err() == nil {
			_, _ = s.db.Exec(`UPDATE trash SET error = ?, tried_at = unixepoch() WHERE id = ? AND state = ?`, cutRunes(err.Error(), 500), x.ID, state)
		}
		return err
	}
	return nil
}

// taskTrashClose makes what is in the trash stop working.
func (s *Server) taskTrashClose(ctx context.Context, params string, logf func(string, ...any)) error {
	return s.trashStep(ctx, params, "closing", func(x *trashItem) error {
		var err error
		switch x.Kind {
		case "site":
			var p agent.SiteRemoveParams
			if p, err = s.siteRemoveParams(x.ref); err == nil {
				p.Keep = true
				err = s.agent.CallTimeout(ctx, 10*time.Minute, "site.remove", p, nil)
			}
		case "db":
			err = s.agent.CallTimeout(ctx, 5*time.Minute, "db.close", agent.DBCloseParams{Engine: x.Data.Engine, Name: x.Name}, nil)
			_, _ = s.syncRemote(ctx, false)
		case "owner":
			s.accessChanged(ctx)
			if !agent.KeptOwner(x.Name) {
				err = s.applyCronCtx(ctx, x.Name)
			}
		case "user":
			s.accessChanged(ctx)
		}
		if err != nil {
			return err
		}
		logf("%s is in the trash", x.Name)
		_, err = s.db.Exec(`UPDATE trash SET state = 'in', error = '' WHERE id = ? AND state = 'closing'`, x.ID)
		return err
	})
}

// taskTrashOpen finishes putting back what needs the server's part first.
func (s *Server) taskTrashOpen(ctx context.Context, params string, logf func(string, ...any)) error {
	return s.trashStep(ctx, params, "opening", func(x *trashItem) error {
		switch x.Kind {
		case "db":
			if err := s.agent.CallTimeout(ctx, 5*time.Minute, "db.open", agent.DBCloseParams{Engine: x.Data.Engine, Name: x.Name}, nil); err != nil {
				return err
			}
			if err := s.untrash(x, `trashed = 0`); err != nil {
				return err
			}
			_, _ = s.syncRemote(ctx, false)
		case "owner":
			// The crontab and the ways in are made from the record.
			if _, err := s.db.Exec(`UPDATE sysusers SET trashed = 0 WHERE id = ?`, x.ref); err != nil {
				return err
			}
			s.accessChanged(ctx)
			if !agent.KeptOwner(x.Name) {
				if err := s.applyCronCtx(ctx, x.Name); err != nil {
					return err
				}
			}
			if err := s.untrash(x, `trashed = 0`); err != nil {
				return err
			}
		}
		logf("%s is back", x.Name)
		return nil
	})
}

// untrash takes an item out of the list as its row comes back.
func (s *Server) untrash(x *trashItem, set string, args ...any) error {
	return s.inTx(func(tx *sql.Tx) error { return untrashTx(tx, x, set, args...) })
}

func untrashTx(tx *sql.Tx, x *trashItem, set string, args ...any) error {
	res, err := tx.Exec(`DELETE FROM trash WHERE id = ? AND state = ?`, x.ID, x.State)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errChanged
	}
	_, err = tx.Exec(`UPDATE `+trashTables[x.Kind]+` SET `+set+` WHERE id = ?`, append(args, x.ref)...)
	return err
}

func (s *Server) siteRemoveParams(id int64) (agent.SiteRemoveParams, error) {
	x, err := scanSite(s.db.QueryRow(`SELECT `+siteCols+siteFrom+`WHERE s.id = ?`, id))
	if err != nil {
		return agent.SiteRemoveParams{}, err
	}
	return agent.SiteRemoveParams{ID: x.ID, Domain: x.Domain, User: x.Owner, DocRoot: x.DocRoot}, nil
}

// taskTrashPurge deletes an item for good.
func (s *Server) taskTrashPurge(ctx context.Context, params string, logf func(string, ...any)) error {
	return s.trashStep(ctx, params, "purging", func(x *trashItem) error {
		var err error
		switch x.Kind {
		case "site":
			err = s.purgeSite(ctx, x, logf)
		case "db":
			err = s.purgeDB(ctx, x)
		case "owner":
			err = s.purgeOwner(ctx, agent.SysUserRemoveParams{Name: x.Name, RemoveHome: x.Data.Files}, logf)
		case "user":
			err = s.purgeUser(ctx, x.ref)
		case "files":
			if x.Data.ManagedLog {
				err = s.callLogTrash(ctx, x.Data, "purge")
			} else {
				op := fsop.Op{Op: "delete", Paths: []string{fsop.TrashDir + "/" + x.Data.Token}}
				err = s.agent.CallTimeout(ctx, 30*time.Minute, "fs", agent.FSParams{Owner: x.Data.Owner, Op: op}, nil)
			}
			if err != nil && strings.Contains(err.Error(), "no such owner") {
				err = nil // gone with the account
			}
		default:
			err = fmt.Errorf("unknown kind %q", x.Kind)
		}
		if err != nil {
			return err
		}
		logf("%s deleted for good", x.Name)
		// The others went with their row (see migration 058).
		_, err = s.db.Exec(`DELETE FROM trash WHERE id = ?`, x.ID)
		return err
	})
}

func (s *Server) purgeSite(ctx context.Context, x *trashItem, logf func(string, ...any)) error {
	site, err := scanSite(s.db.QueryRow(`SELECT `+siteCols+siteFrom+`WHERE s.id = ?`, x.ref))
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	p := agent.SiteRemoveParams{ID: site.ID, Domain: site.Domain, User: site.Owner, DocRoot: site.DocRoot, RemoveFiles: x.Data.Files}
	if p.RemoveFiles {
		// Another site may have been given the folder since.
		other, err := s.docRootSharedErr(site.OwnerID, site.ID, site.DocRoot)
		if err != nil {
			return err
		}
		if other != "" {
			p.RemoveFiles = false
			logf("files kept: the folder is also used by %s", other)
		}
	}
	b, _ := json.Marshal(p)
	if err := s.runSiteDelete(ctx, site.ID, string(b), logf); err != nil {
		return err
	}
	// Each its own way: a zone through its task, mail with its mailboxes.
	if x.Data.Zone {
		var id int64
		if s.db.QueryRow(`SELECT id FROM dns_zones WHERE name = ? AND status != 'deleting'`, site.Domain).Scan(&id) == nil {
			if err := s.changeAndQueue("dns.remove", nil, nil, site.Domain, map[string]any{"zone_id": id, "name": site.Domain}, func(tx *sql.Tx) error {
				_, err := tx.Exec("UPDATE dns_zones SET status='deleting' WHERE id=?", id)
				return err
			}); err != nil {
				return err
			}
			logf("DNS zone %s removed", site.Domain)
		}
	}
	if x.Data.Mail {
		var id int64
		if s.db.QueryRow(`SELECT id FROM mail_domains WHERE name = ?`, site.Domain).Scan(&id) == nil {
			if _, err := s.mailExec(nil, &agent.MailPurgeParams{Domain: site.Domain}, "DELETE FROM mail_domains WHERE id=?", id); err != nil {
				return err
			}
			logf("mail domain %s removed with its mailboxes", site.Domain)
		}
	}
	return nil
}

// ownsName: whether u may remove the row of that name in table (one of
// ours, never input).
func (s *Server) ownsName(u *User, table, name string) bool {
	var owner sql.NullInt64
	if s.db.QueryRow(`SELECT user_id FROM `+table+` WHERE name = ?`, name).Scan(&owner) != nil {
		return false
	}
	return u.IsAdmin() || owner.Valid && owner.Int64 == u.ID
}

func (s *Server) purgeDB(ctx context.Context, x *trashItem) error {
	d, err := scanDB(s.db.QueryRow(`SELECT `+dbCols+`WHERE d.id = ?`, x.ref))
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	// Read here, not with loadDBUsers: a list cut short by an error would
	// leave users behind.
	rows, err := s.db.Query(`SELECT name FROM db_users WHERE database_id = ? ORDER BY id`, d.ID)
	if err != nil {
		return err
	}
	var users []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return err
		}
		users = append(users, n)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	s.dbUsersMu.Lock()
	defer s.dbUsersMu.Unlock()
	p, err := s.dbDropParams(d.Engine, d.Name, d.ID, users)
	if err != nil {
		return err
	}
	// Closing takes the rights of users that stay, whether it was done
	// before or not.
	if err := s.agent.CallTimeout(ctx, 5*time.Minute, "db.close", agent.DBCloseParams{Engine: d.Engine, Name: d.Name}, nil); err != nil {
		return err
	}
	p.Revoke = nil
	if err := s.agent.CallTimeout(ctx, 10*time.Minute, "db.drop", p, nil); err != nil {
		return err
	}
	_, err = s.db.Exec(`DELETE FROM databases WHERE id = ?`, d.ID)
	go s.syncRemote(context.WithoutCancel(ctx), false)
	return err
}

func (s *Server) purgeOwner(ctx context.Context, p agent.SysUserRemoveParams, logf func(string, ...any)) error {
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM sites s JOIN sysusers o ON o.id = s.sysuser_id WHERE o.name = ?`, p.Name).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return fmt.Errorf("the owner %s has sites: not removed", p.Name)
	}
	if !p.RemoveHome {
		// The home stays, what was deleted in it does not.
		logs, err := s.trashItems(`WHERE kind='files' AND json_extract(data,'$.managed_log')=1 AND json_extract(data,'$.owner')=?`, p.Name)
		if err != nil {
			return err
		}
		for _, log := range logs {
			if err := s.callLogTrash(ctx, log.Data, "purge"); err != nil && !strings.Contains(err.Error(), "no such owner") {
				return err
			}
		}
		op := fsop.Op{Op: "delete", Paths: []string{fsop.TrashDir}}
		if err := s.agent.CallTimeout(ctx, 30*time.Minute, "fs", agent.FSParams{Owner: p.Name, Op: op}, nil); err != nil {
			s.log.Warn("trash of an owner", "owner", p.Name, "err", err)
		}
	}
	if err := s.agent.CallTimeout(ctx, 5*time.Minute, "sysuser.remove", p, nil); err != nil {
		return err
	}
	if _, err := s.db.Exec(`DELETE FROM sysusers WHERE name = ?`, p.Name); err != nil {
		return err
	}
	logf("owner %s removed", p.Name)
	s.refreshFTP(ctx)
	return nil
}

func (s *Server) purgeUser(ctx context.Context, id int64) error {
	err := s.inTx(func(tx *sql.Tx) error {
		for _, q := range []string{
			`DELETE FROM users WHERE id = ? AND trashed = 1`,
			// Ids are reused: a later user must not inherit this one's history.
			`UPDATE tasks SET user_id = NULL WHERE user_id = ?`,
			`UPDATE audit SET user_id = NULL WHERE user_id = ?`,
		} {
			if _, err := tx.Exec(q, id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	// The sites may stay; the ways in to their files do not (a trigger has
	// marked them).
	s.accessChanged(ctx)
	s.forgetInModules(ctx)
	return nil
}

// ---- time ----

// trashLoop deletes for good what has been in the trash long enough, and
// tries again what failed.
func (s *Server) trashLoop(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		s.trashRound()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *Server) trashRound() {
	now := time.Now().Unix()
	due, err := s.trashItems(`WHERE purge_at <= ? AND state IN ('in', 'closing')`, now)
	if err != nil {
		s.log.Warn("trash", "err", err)
		return
	}
	if err := s.purge(nil, due); err != nil {
		s.log.Warn("trash", "err", err)
	}
	stuck, err := s.trashItems(`WHERE state <> 'in' AND tried_at < ? AND created_at < ? AND NOT EXISTS (SELECT 1 FROM tasks t
		WHERE t.kind LIKE 'trash.%' AND t.status IN ('queued', 'running') AND json_extract(t.params, '$.id') = trash.id)`, now-trashRetry, now-60)
	if err != nil {
		s.log.Warn("trash", "err", err)
		return
	}
	sortForPurge(stuck)
	for _, x := range stuck {
		kind := map[string]string{"closing": "trash.close", "opening": "trash.open", "purging": "trash.purge"}[x.State]
		_, _ = s.enqueue(kind, nil, nil, x.Name, trashTask{x.ID})
	}
}

func sortForPurge(list []*trashItem) {
	sort.SliceStable(list, func(i, j int) bool { return trashRank[list[i].Kind] < trashRank[list[j].Kind] })
}

// purge queues items to be deleted for good. Those on their way out or back
// already are left as they are.
func (s *Server) purge(u *User, list []*trashItem) error {
	if len(list) == 0 {
		return nil
	}
	sortForPurge(list)
	err := s.inTx(func(tx *sql.Tx) error {
		for _, x := range list {
			res, err := tx.Exec(`UPDATE trash SET state = 'purging', error = '', tried_at = 0 WHERE id = ? AND state IN ('in', 'closing')`, x.ID)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				continue
			}
			if _, err := enqueueTx(tx, "trash.purge", nil, u, x.Name, trashTask{x.ID}); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		s.wakeFor("trash.purge")
	}
	return err
}

// ---- API ----

// trashSeen: administrators see everything; a client sees what they deleted
// themselves and what is still theirs. What an administrator deleted is not
// the client's to bring back.
func (s *Server) trashSeen(u *User, x *trashItem) bool {
	if u.IsAdmin() {
		return true
	}
	if x.Data.ManagedLog || !x.by.Valid || x.by.Int64 != u.ID {
		return false
	}
	var n int
	switch x.Kind {
	case "site":
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM sites s JOIN sysusers o ON o.id = s.sysuser_id WHERE s.id = ? AND o.panel_user_id = ?`, x.ref, u.ID).Scan(&n)
	case "db":
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM databases WHERE id = ? AND user_id = ?`, x.ref, u.ID).Scan(&n)
	case "files":
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM sysusers WHERE name = ? AND panel_user_id = ?`, x.Data.Owner, u.ID).Scan(&n)
	}
	return n > 0
}

func (s *Server) seenTrash(u *User) ([]*trashItem, error) {
	all, err := s.trashItems(`ORDER BY created_at DESC, id`)
	if err != nil {
		return nil, err
	}
	list := []*trashItem{}
	for _, x := range all {
		if s.trashSeen(u, x) {
			list = append(list, x)
		}
	}
	return list, nil
}

func (s *Server) handleTrash(w http.ResponseWriter, r *http.Request) {
	list, err := s.seenTrash(userFrom(r))
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	writeJSON(w, 200, map[string]any{"items": list, "hours": s.trashHours()})
}

func (s *Server) handleTrashSettings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Hours *int `json:"hours"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Hours == nil || *in.Hours < 0 || *in.Hours > trashMaxHours {
		apiError(w, 400, "bad_request")
		return
	}
	if err := s.setSetting(trashKey, *in.Hours); err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, userFrom(r), "trash.settings", "", true, fmt.Sprintf("%d h", *in.Hours))
	writeJSON(w, 200, map[string]int{"hours": *in.Hours})
}

// trashFor loads the item asked for and what was deleted with it.
func (s *Server) trashFor(w http.ResponseWriter, r *http.Request) (*trashItem, []*trashItem, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err == nil {
		x, err := s.trashItem(id)
		if err == nil && s.trashSeen(userFrom(r), x) {
			kids, err := s.trashItems(`WHERE parent = ? ORDER BY id`, id)
			if err != nil {
				apiError(w, 500, "internal")
				return nil, nil, false
			}
			return x, kids, true
		}
	}
	apiError(w, 404, "not_found")
	return nil, nil, false
}

func (s *Server) handleTrashPurge(w http.ResponseWriter, r *http.Request) {
	x, kids, ok := s.trashFor(w, r)
	if !ok {
		return
	}
	u := userFrom(r)
	if err := s.purge(u, append(kids, x)); err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, u, "trash.purge", x.Name, true, x.Kind)
	writeJSON(w, 202, map[string]bool{"ok": true})
}

func (s *Server) handleTrashEmpty(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	list, err := s.seenTrash(u)
	if err == nil {
		err = s.purge(u, list)
	}
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, u, "trash.empty", "", true, fmt.Sprintf("%d", len(list)))
	writeJSON(w, 202, map[string]bool{"ok": true})
}

// handleTrashRestore puts an item back with all that was deleted with it.
func (s *Server) handleTrashRestore(w http.ResponseWriter, r *http.Request) {
	x, kids, ok := s.trashFor(w, r)
	if !ok {
		return
	}
	u := userFrom(r)
	q := r.URL.Query()
	var err error
	back := []*trashItem{x}
	if x.Kind == "files" {
		if x.State == "in" {
			err = s.untrashFiles(r.Context(), u, x, q.Get("replace") == "1")
		} else {
			err = errChanged
		}
	} else {
		list := []*trashItem{x}
		if q.Get("alone") != "1" {
			for _, k := range kids {
				if s.trashSeen(u, k) {
					list = append(list, k)
				}
			}
		}
		back, err = s.restoreTrash(r.Context(), u, x, list)
	}
	if err != nil {
		s.audit(r, u, "trash.restore", x.Name, false, err.Error())
		switch {
		case errors.Is(err, errChanged):
			apiError(w, 409, "trash_leaving")
		case errors.Is(err, errLimitUnknown), err.Error() == "sites", err.Error() == "databases":
			limitError(w, err)
		case x.Kind == "files":
			fsAPIError(w, err)
		default:
			apiError(w, 500, "internal")
		}
		return
	}
	for _, it := range back {
		s.audit(r, u, "trash.restore", it.Name, true, it.Kind)
	}
	writeJSON(w, 202, map[string]bool{"ok": true})
}

// restoreTrash puts back x and what was deleted with it: all of the list
// that is still to be had, or, on an error, nothing. errChanged: x is being
// deleted already. It tells what is coming back.
func (s *Server) restoreTrash(ctx context.Context, u *User, x *trashItem, list []*trashItem) (back []*trashItem, err error) {
	var plan *HostingPlan
	if !u.IsAdmin() {
		if plan, err = s.userPlanErr(u.ID); err != nil {
			return nil, errLimitUnknown
		}
	}
	sort.SliceStable(list, func(i, j int) bool { return trashRank[list[i].Kind] > trashRank[list[j].Kind] })
	tasks := map[string]bool{}
	err = s.inTx(func(tx *sql.Tx) error {
		open := func(it *trashItem) error {
			if _, err := tx.Exec(`UPDATE trash SET state = 'opening', error = '', tried_at = 0 WHERE id = ?`, it.ID); err != nil {
				return err
			}
			back, tasks["trash.open"] = append(back, it), true
			_, err := enqueueTx(tx, "trash.open", nil, u, it.Name, trashTask{it.ID})
			return err
		}
		used := map[string]string{}
		for _, it := range list {
			// The state as it is now: it may have moved on meanwhile.
			err := tx.QueryRow(`SELECT state FROM trash WHERE id = ?`, it.ID).Scan(&it.State)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if err == nil && it.State == "opening" {
				continue
			}
			gone := err != nil || it.State == "purging"
			var owner *trashItem
			if !gone && it.Kind == "site" {
				// A site needs its owner account.
				owner, err = scanTrash(tx.QueryRow(`SELECT `+trashCols+`WHERE kind = 'owner' AND state <> 'opening' AND ref = (SELECT sysuser_id FROM sites WHERE id = ?)`, it.ref))
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					return err
				}
				if err != nil {
					owner = nil
				}
				gone = owner != nil && owner.State == "purging"
			}
			if gone {
				if it == x {
					return errChanged
				}
				continue // sent away for good on its own
			}
			switch it.Kind {
			case "site":
				if owner != nil {
					if err := open(owner); err != nil {
						return err
					}
				}
				if err := untrashTx(tx, it, `trashed = 0, status = 'pending', error = '', updated_at = unixepoch()`); err != nil {
					return err
				}
				if _, err := enqueueTx(tx, "site.apply", &it.ref, u, it.Name, nil); err != nil {
					return err
				}
				back, tasks["site.apply"] = append(back, it), true
				used["sites"] = usedSites
			case "user":
				status := it.Data.Status
				if status != "disabled" {
					status = "active"
				}
				if err := untrashTx(tx, it, `trashed = 0, status = ?`, status); err != nil {
					return err
				}
				back = append(back, it)
			case "db", "owner":
				if err := open(it); err != nil {
					return err
				}
				if it.Kind == "db" {
					used["databases"] = usedDBs
				}
			default:
				return fmt.Errorf("unknown kind %q", it.Kind)
			}
		}
		// A client gets back no more than the plan allows now. Only the
		// number matters: the disk space is in use already.
		for _, kind := range []string{"sites", "databases"} {
			if plan == nil || used[kind] == "" || plan.limit(kind) <= 0 {
				continue
			}
			var n int
			if err := tx.QueryRow(used[kind], u.ID).Scan(&n); err != nil {
				return errLimitUnknown
			}
			if n > plan.limit(kind) {
				return errors.New(kind)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for kind := range tasks {
		s.wakeFor(kind)
	}
	if slices.ContainsFunc(back, func(it *trashItem) bool { return it.Kind == "user" }) {
		go s.accessChanged(context.WithoutCancel(ctx))
	}
	return back, nil
}
