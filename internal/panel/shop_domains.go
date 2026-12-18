package panel

import (
	"database/sql"
	"golang.org/x/net/publicsuffix"
	"net/http"
	"sova/internal/agent"
	"strings"
)

// The exception is for one billing host only. No rights on the parent
// zone, arbitrary aliases, existing mail hosts or other tenants' names.
func storefrontFree(tx *sql.Tx, u *User, name string) bool {
	if _, err := publicsuffix.EffectiveTLDPlusOne(name); err != nil {
		return false
	}
	var conflicts int
	if tx.QueryRow(domainOwnersSQL, name, u.ID).Scan(&conflicts) != nil {
		return false
	}
	if conflicts == 0 {
		return true
	}
	label, parent, _ := strings.Cut(name, ".")
	var base string
	var shared bool
	if tx.QueryRow(`SELECT name,shop IS NULL FROM billing_domains WHERE (name=? AND shop IS NULL) OR (name=? AND shop=(SELECT id FROM billing_shops WHERE reseller=?)) ORDER BY length(name) DESC LIMIT 1`, parent, name, u.ID).Scan(&base, &shared) != nil {
		return false
	}
	if shared {
		switch label {
		case "www", "mail", "smtp", "imap", "pop", "webmail", "ns", "ns1", "ns2", "autodiscover", "autoconfig", "ftp", "admin", "panel":
			return false
		}
		if tx.QueryRow(`SELECT count(*) FROM dns_records r JOIN dns_zones z ON z.id=r.zone_id WHERE z.name=? AND (r.name=? OR r.name LIKE '%.'||?)`, parent, label, label).Scan(&conflicts) != nil || conflicts != 0 {
			return false
		}
	}
	// Allow admin-held ancestors, plus an explicitly assigned exact DNS zone.
	return tx.QueryRow(domainResources+"SELECT count(*) FROM names WHERE "+relatedDomain+`
 AND (owner IS NULL OR owner<>?2)
 AND NOT ((owner IS NULL OR owner IN(SELECT id FROM users WHERE role='admin')) AND
 ((kind='Billing Pro' AND name=?3) OR (kind!='Billing Pro' AND length(name)<length(?1)) OR (kind='DNS' AND name=?1 AND ?4=0)))`, name, u.ID, base, shared).Scan(&conflicts) == nil && conflicts == 0
}

func (s *Server) shopDomain(w http.ResponseWriter, r *http.Request, id int64) {
	var in struct {
		Domain  string
		Release string
		Shop    int64
	}
	if !readJSON(w, r, &in) {
		return
	}
	name := strings.ToLower(strings.TrimSpace(in.Domain))
	var res sql.Result
	var err error
	if id > 0 {
		res, err = s.db.Exec("DELETE FROM billing_domains WHERE id=? AND name=?", id, name)
	} else {
		if _, e := publicsuffix.EffectiveTLDPlusOne(name); e != nil || !agent.ValidDomain(name) {
			apiError(w, 400, "invalid_domain")
			return
		}
		conflicts := s.shopRows(domainResources+`SELECT name,kind,coalesce((SELECT login FROM users WHERE id=owner),'admin') AS login FROM names WHERE `+relatedDomain+`
  AND (kind='Billing Pro' OR (owner IS NOT NULL AND owner NOT IN(SELECT id FROM users WHERE role='admin'))
   OR (?2>0 AND length(name)>=length(?1) AND NOT (kind='DNS' AND name=?1))) LIMIT 6`, name, in.Shop)
		if conflicts == nil {
			apiError(w, 500, "internal")
			return
		}
		if len(conflicts) == 1 && conflicts[0]["kind"] == "DNS" && conflicts[0]["name"] == name {
			previous := conflicts[0]["login"].(string)
			if in.Release != previous {
				apiError(w, 409, "shop_zone_owner", previous)
				return
			}
		} else if len(conflicts) > 0 {
			var list []string
			for _, c := range conflicts {
				list = append(list, c["kind"].(string)+" "+c["name"].(string)+" ("+c["login"].(string)+")")
			}
			apiError(w, 409, "name_taken", strings.Join(list, ", "))
			return
		}
		err = s.inTx(func(tx *sql.Tx) error {
			if in.Release != "" {
				result, e := tx.Exec(`UPDATE dns_zones SET user_id=NULL WHERE name=? AND status!='deleting' AND user_id=(SELECT id FROM users WHERE login=? AND role='user')`, name, in.Release)
				if e != nil {
					return e
				}
				if n, _ := result.RowsAffected(); n != 1 {
					return errChanged
				}
			}
			res, err = tx.Exec(`INSERT INTO billing_domains(name,shop) SELECT ?,nullif(?,0) WHERE ?=0 OR EXISTS(SELECT 1 FROM billing_shops WHERE id=? AND removed=0 AND reseller IS NOT NULL)`, name, in.Shop, in.Shop, in.Shop)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n != 1 {
				return errChanged
			}
			return nil
		})
	}
	if err != nil {
		apiError(w, 409, "name_taken", name)
		return
	}
	if n, _ := res.RowsAffected(); n != 1 {
		apiError(w, 409, "changed")
		return
	}
	s.audit(r, userFrom(r), "billing.domain", name, true, r.PathValue("id")+" "+in.Release)
	writeJSON(w, 200, map[string]bool{"ok": true})
}
