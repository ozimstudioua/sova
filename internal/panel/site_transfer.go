package panel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"sova/internal/agent"
)

var errTransferBusy = errors.New("a site is busy")

// siteTransfer is what the task of one site needs.
type siteTransfer struct {
	From string `json:"from"`
	To   string `json:"to"`
	Dir  string `json:"dir"`
}

// handleSiteTransfer gives a site, and with it its subdomains, to another
// owner account: files, DNS zones, mail domains, databases, FTP accounts
// and cron jobs inside its folder. Mailboxes and certificates stay as they
// are. An owner account with no panel user is the administrator's.
func (s *Server) handleSiteTransfer(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var in struct {
		Owner       string `json:"owner"`
		OwnerUserID int64  `json:"owner_user_id"` // a new account: the panel user it is for; 0: the administrator
		Subdomains  bool   `json:"subdomains"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.Owner = strings.TrimSpace(in.Owner)
	if !agent.ValidSysUser(in.Owner) {
		apiError(w, 400, "invalid_owner")
		return
	}
	if s.inTrash("sysusers", "name", in.Owner) {
		apiError(w, 409, "name_in_trash", in.Owner)
		return
	}
	admin := userFrom(r)
	var domain, from string
	var fromID int64
	var fromUser sql.NullInt64
	err := s.db.QueryRow(`SELECT s.domain, su.name, su.id, su.panel_user_id FROM sites s JOIN sysusers su ON su.id=s.sysuser_id
 WHERE s.id=? AND s.trashed=0 AND s.status IN ('active','error') AND s.mode NOT IN ('panel','billing')`, id).Scan(&domain, &from, &fromID, &fromUser)
	if err != nil {
		apiError(w, 404, "not_found")
		return
	}
	if from == in.Owner || agent.KeptOwner(from) || agent.KeptOwner(in.Owner) {
		apiError(w, 400, "invalid_owner")
		return
	}
	var moved []string
	err = s.inTx(func(tx *sql.Tx) error {
		var to int64
		var toUser sql.NullInt64
		err := tx.QueryRow(`SELECT id, panel_user_id FROM sysusers WHERE name=? AND trashed=0`, in.Owner).Scan(&to, &toUser)
		if errors.Is(err, sql.ErrNoRows) {
			if !s.loginFreeForSystem(in.Owner) {
				return errInvalidOwner
			}
			if in.OwnerUserID > 0 {
				var ok bool
				if tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM users WHERE id=? AND role='user' AND guest=0 AND trashed=0)`, in.OwnerUserID).Scan(&ok); !ok {
					return errInvalidOwner
				}
				toUser = sql.NullInt64{Int64: in.OwnerUserID, Valid: true}
			}
			err = tx.QueryRow(`INSERT INTO sysusers (name, panel_user_id) VALUES (?,?) RETURNING id`, in.Owner, toUser).Scan(&to)
		}
		if err != nil {
			return err
		}
		// The site, and its subdomains of the same owner.
		rows, err := tx.Query(`SELECT id, domain, doc_root FROM sites WHERE sysuser_id=? AND trashed=0
 AND (id=? OR (? AND domain LIKE '%.'||?)) AND mode NOT IN ('panel','billing')`, fromID, id, in.Subdomains, domain)
		if err != nil {
			return err
		}
		type one struct {
			id          int64
			domain, dir string
		}
		var list []one
		dirs := map[string]bool{}
		for rows.Next() {
			var x one
			var root string
			if err := rows.Scan(&x.id, &x.domain, &root); err != nil {
				rows.Close()
				return err
			}
			x.dir, _, _ = strings.Cut(root, "/")
			dirs[x.dir] = true
			list = append(list, x)
		}
		rows.Close()
		// A folder goes whole: no site that stays may live in it, and no
		// site may be in the middle of a task.
		var busy bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM tasks t JOIN sites s ON s.id=t.site_id WHERE s.sysuser_id=? AND t.status IN ('queued','running'))`, fromID).Scan(&busy); err != nil {
			return err
		}
		if busy {
			return errTransferBusy
		}
		ids := map[int64]bool{}
		for _, x := range list {
			ids[x.id] = true
		}
		others, err := tx.Query(`SELECT id, doc_root FROM sites WHERE sysuser_id=?`, fromID)
		if err != nil {
			return err
		}
		for others.Next() {
			var oid int64
			var root string
			if err := others.Scan(&oid, &root); err != nil {
				others.Close()
				return err
			}
			if d, _, _ := strings.Cut(root, "/"); !ids[oid] && dirs[d] {
				others.Close()
				return errTransferBusy
			}
		}
		others.Close()
		var names []any
		for _, x := range list {
			names = append(names, x.domain)
			moved = append(moved, x.domain)
		}
		set := "(" + strings.TrimSuffix(strings.Repeat("?,", len(names)), ",") + ")"
		zoneArgs := append([]any{toUser, fromUser}, names...)
		// With the subdomains also the zones and mail domains of names under
		// the domain that have no site (any more).
		under := ""
		if in.Subdomains {
			under = " OR name LIKE '%.'||?"
			zoneArgs = append(zoneArgs, domain)
		}
		for _, q := range []string{
			`UPDATE dns_zones SET user_id=? WHERE user_id IS ? AND (name IN ` + set + under + `)`,
			`UPDATE mail_domains SET user_id=? WHERE user_id IS ? AND (name IN ` + set + under + `)`,
		} {
			if _, err := tx.Exec(q, zoneArgs...); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`UPDATE databases SET user_id=? WHERE user_id IS ? AND site_id IN (SELECT id FROM sites WHERE domain IN `+set+`)`, append([]any{toUser, fromUser}, names...)...); err != nil {
			return err
		}
		for d := range dirs {
			// Paths are compared exactly: in LIKE "_" is any character and
			// letters match in either case, which would take a folder next
			// to this one (my-site for my_site, shop for Shop) along.
			// What the file watch found there and nobody has looked at yet.
			if _, err := tx.Exec(`UPDATE file_events SET sysuser_id=?1 WHERE sysuser_id=?2 AND (path='www/'||?3 OR substr(path,1,length(?3)+5)='www/'||?3||'/')`, to, fromID, d); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE ftp_accounts SET sysuser_id=?1 WHERE sysuser_id=?2 AND (dir='www/'||?3 OR substr(dir,1,length(?3)+5)='www/'||?3||'/')`, to, fromID, d); err != nil {
				return err
			}
			old, now := agent.WWWRoot+"/"+from+"/data/www/"+d, agent.WWWRoot+"/"+in.Owner+"/data/www/"+d
			if _, err := tx.Exec(`UPDATE cron_jobs SET sysuser_id=?1, command=CASE WHEN substr(replace(command, ?2||'/', ?3||'/'), -length(?2)) = ?2
 THEN substr(replace(command, ?2||'/', ?3||'/'), 1, length(replace(command, ?2||'/', ?3||'/')) - length(?2)) || ?3
 ELSE replace(command, ?2||'/', ?3||'/') END
 WHERE sysuser_id=?4 AND (instr(command, ?2||'/') > 0 OR substr(command, -length(?2)) = ?2)`, to, old, now, fromID); err != nil {
				return err
			}
		}
		for _, x := range list {
			if _, err := tx.Exec(`UPDATE sites SET sysuser_id=?, status='pending', updated_at=unixepoch() WHERE id=?`, to, x.id); err != nil {
				return err
			}
			if _, err := enqueueTx(tx, "site.transfer", &x.id, admin, x.domain, siteTransfer{From: from, To: in.Owner, Dir: x.dir}); err != nil {
				return err
			}
		}
		return nil
	})
	switch {
	case errors.Is(err, errInvalidOwner):
		apiError(w, 409, "owner_taken")
	case errors.Is(err, errTransferBusy):
		apiError(w, 409, "site_transfer_busy")
	case err != nil:
		s.log.Warn("site transfer", "site", id, "err", err)
		apiError(w, 500, "internal")
	default:
		s.wakeFor("site.transfer")
		go s.planChanged(context.WithoutCancel(r.Context()))
		s.audit(r, admin, "site.transfer", domain, true, from+" → "+in.Owner+": "+strings.Join(moved, ", "))
		writeJSON(w, 200, map[string]any{"sites": moved})
	}
}

var errInvalidOwner = errors.New("invalid owner")

// taskSiteTransfer moves the files, drops the old owner's configuration and
// applies the site as the new owner's.
func (s *Server) taskSiteTransfer(ctx context.Context, siteID int64, params string, logf func(string, ...any)) error {
	var p siteTransfer
	if err := json.Unmarshal([]byte(params), &p); err != nil {
		return err
	}
	var domain, root string
	if err := s.db.QueryRow(`SELECT domain, doc_root FROM sites WHERE id=?`, siteID).Scan(&domain, &root); err != nil {
		return err
	}
	var res struct{ Steps []string }
	// Every file gets a new owner, and with it a new time: not news.
	quiet := s.panelWriting(p.To, "www/"+p.Dir, "move")
	err := s.agent.CallTimeout(ctx, time.Hour, "site.move", agent.SiteMoveParams{ID: siteID, Domain: domain, From: p.From, To: p.To, Dir: p.Dir}, &res)
	s.panelWrote(p.To, quiet, true)
	if err != nil {
		_, _ = s.db.Exec(`UPDATE sites SET status='error', error=?, updated_at=unixepoch() WHERE id=?`, err.Error(), siteID)
		return err
	}
	for _, st := range res.Steps {
		logf("%s", st)
	}
	if err := s.agent.Call(ctx, "site.remove", agent.SiteRemoveParams{ID: siteID, Domain: domain, User: p.From, DocRoot: root, Keep: true}, nil); err != nil {
		logf("old configuration: %v", err)
	}
	return s.taskSiteApply(ctx, siteID, logf)
}
