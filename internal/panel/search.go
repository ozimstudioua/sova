package panel

import (
	"fmt"
	"net/http"
	"strings"
)

// The quick search (Ctrl+K) gets one list of everything the user can open;
// the browser filters it as they type.

type SearchItem struct {
	Type  string `json:"type"` // site | db | zone | maildomain | mailbox | ftp | cron | user | owner | plan | service
	Label string `json:"label"`
	Sub   string `json:"sub,omitempty"`
	Href  string `json:"href"`
	Keys  string `json:"keys,omitempty"` // more words that find it
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	admin := u.IsAdmin()
	items := []SearchItem{}
	add := func(q string, args []any, scan func(func(...any) error) (SearchItem, bool)) {
		rows, err := s.db.Query(q, args...)
		if err != nil {
			s.log.Warn("search", "err", err)
			return
		}
		defer rows.Close()
		for rows.Next() {
			if it, ok := scan(rows.Scan); ok {
				items = append(items, it)
			}
		}
	}
	// own restricts sysusers u to the user's own unless they are an administrator.
	own, ownArgs := "1=1", []any{}
	mine, mineArgs := "1=1", []any{}
	if !admin {
		own, ownArgs = "u.panel_user_id = ?", []any{u.ID}
		mine, mineArgs = "x.user_id = ?", []any{u.ID}
	}

	add(`SELECT s.id, s.domain, u.name, COALESCE((SELECT group_concat(name, ' ') FROM site_aliases WHERE site_id = s.id), '')`+siteFrom+`WHERE s.trashed = 0 AND `+own, ownArgs,
		func(scan func(...any) error) (SearchItem, bool) {
			var id int64
			var domain, owner, aliases string
			if scan(&id, &domain, &owner, &aliases) != nil {
				return SearchItem{}, false
			}
			return SearchItem{Type: "site", Label: domain, Sub: owner, Href: fmt.Sprintf("/sites/%d", id), Keys: aliases}, true
		})
	add(`SELECT x.id, x.name, x.engine, COALESCE(s.domain, ''), x.comment FROM databases x LEFT JOIN sites s ON s.id = x.site_id WHERE x.trashed = 0 AND `+mine, mineArgs,
		func(scan func(...any) error) (SearchItem, bool) {
			var id int64
			var name, engine, site, comment string
			if scan(&id, &name, &engine, &site, &comment) != nil {
				return SearchItem{}, false
			}
			sub := map[string]string{"mysql": "MySQL / MariaDB", "pgsql": "PostgreSQL"}[engine]
			if site != "" {
				sub += " · " + site
			}
			return SearchItem{Type: "db", Label: name, Sub: sub, Href: "/databases", Keys: comment}, true
		})
	add(`SELECT x.id, x.name FROM dns_zones x WHERE `+mine, mineArgs,
		func(scan func(...any) error) (SearchItem, bool) {
			var id int64
			var name string
			if scan(&id, &name) != nil {
				return SearchItem{}, false
			}
			return SearchItem{Type: "zone", Label: name, Href: fmt.Sprintf("/dns/%d", id)}, true
		})
	add(`SELECT x.id, x.name FROM mail_domains x WHERE `+mine, mineArgs,
		func(scan func(...any) error) (SearchItem, bool) {
			var id int64
			var name string
			if scan(&id, &name) != nil {
				return SearchItem{}, false
			}
			return SearchItem{Type: "maildomain", Label: name, Href: fmt.Sprintf("/mail/%d", id)}, true
		})
	add(`SELECT x.id, b.local || '@' || x.name, b.note FROM mail_boxes b JOIN mail_domains x ON x.id = b.domain_id WHERE `+mine, mineArgs,
		func(scan func(...any) error) (SearchItem, bool) {
			var id int64
			var addr, comment string
			if scan(&id, &addr, &comment) != nil {
				return SearchItem{}, false
			}
			return SearchItem{Type: "mailbox", Label: addr, Sub: comment, Href: fmt.Sprintf("/mail/%d", id)}, true
		})
	add(`SELECT f.login, f.comment, u.name FROM ftp_accounts f JOIN sysusers u ON u.id = f.sysuser_id WHERE `+own, ownArgs,
		func(scan func(...any) error) (SearchItem, bool) {
			var login, comment, owner string
			if scan(&login, &comment, &owner) != nil {
				return SearchItem{}, false
			}
			return SearchItem{Type: "ftp", Label: login, Sub: comment, Href: "/ftp", Keys: owner}, true
		})
	add(`SELECT c.schedule, c.command, c.comment FROM cron_jobs c JOIN sysusers u ON u.id = c.sysuser_id WHERE `+own, ownArgs,
		func(scan func(...any) error) (SearchItem, bool) {
			var sched, cmd, comment string
			if scan(&sched, &cmd, &comment) != nil {
				return SearchItem{}, false
			}
			label := comment
			if label == "" {
				label = clip(cmd, 60)
			}
			return SearchItem{Type: "cron", Label: label, Sub: sched, Href: "/cron", Keys: cmd}, true
		})
	add(`SELECT u.name FROM sysusers u WHERE u.trashed = 0 AND `+own, ownArgs,
		func(scan func(...any) error) (SearchItem, bool) {
			var name string
			if scan(&name) != nil {
				return SearchItem{}, false
			}
			return SearchItem{Type: "owner", Label: name, Href: "/files?owner=" + name + "&path=www"}, true
		})
	if admin {
		add(`SELECT login, email, CASE WHEN ? AND role='user' AND guest=0 AND EXISTS(SELECT 1 FROM billing_shops WHERE reseller=users.id AND enabled=1) THEN 'reseller реселер' ELSE role END, first_name, last_name, phone FROM users WHERE trashed = 0`, []any{s.proEnabled()}, func(scan func(...any) error) (SearchItem, bool) {
			var login, email, role, first, last, phone string
			if scan(&login, &email, &role, &first, &last, &phone) != nil {
				return SearchItem{}, false
			}
			return SearchItem{Type: "user", Label: login, Sub: strings.TrimSpace(fullName(first, last) + " " + email), Href: "/users", Keys: role + " " + phone}, true
		})
		add(`SELECT name FROM hosting_plans WHERE shop IS NULL AND reseller=0`, nil, func(scan func(...any) error) (SearchItem, bool) {
			var name string
			if scan(&name) != nil {
				return SearchItem{}, false
			}
			return SearchItem{Type: "plan", Label: name, Href: "/plans"}, true
		})
		add(`SELECT name FROM backup_plans WHERE user_id IS NULL`, nil, func(scan func(...any) error) (SearchItem, bool) {
			var name string
			if scan(&name) != nil {
				return SearchItem{}, false
			}
			return SearchItem{Type: "backup", Label: name, Href: "/backups"}, true
		})
		if list, err := s.services(r.Context(), false); err == nil {
			for _, sv := range list {
				items = append(items, SearchItem{Type: "service", Label: sv.Name, Sub: sv.Unit, Href: "/services"})
			}
		}
	}
	writeJSON(w, 200, items)
}
