package panel

import (
	"net/http"
	"strings"

	"golang.org/x/net/publicsuffix"
)

// Domain ownership. A user who is not an admin may only take a name (site,
// alias, DNS zone, mail domain) when no one else holds the same name, a
// parent of it or a name under it: otherwise a user could put a site, a
// certificate, a zone or mail on a subdomain of someone else's domain, or
// take the parent zone above someone else's site.

// domainOwnersSQL lists the panel users (NULL: admins) holding names equal
// to, above or below ?1.
const domainResources = `
WITH names(name, owner, kind) AS (
	SELECT s.domain, su.panel_user_id,'site' FROM sites s JOIN sysusers su ON su.id = s.sysuser_id
	UNION ALL SELECT a.name, su.panel_user_id,'alias' FROM site_aliases a JOIN sites s ON s.id = a.site_id JOIN sysusers su ON su.id = s.sysuser_id
	UNION ALL SELECT name, user_id,'DNS' FROM dns_zones
	UNION ALL SELECT name, user_id,'mail' FROM mail_domains
 UNION ALL SELECT name,NULL,'Billing Pro' FROM billing_domains
) `
const relatedDomain = `(
	name = ?1
	OR (length(?1) > length(name) AND substr(?1, length(?1) - length(name)) = '.' || name)
	OR (length(name) > length(?1) AND substr(name, length(name) - length(?1)) = '.' || ?1))`

const domainOwnersSQL = domainResources + "SELECT COUNT(*) FROM names WHERE (owner IS NULL OR owner <> ?2) AND " + relatedDomain

// domainFree says whether u may take name. Admins may take any name.
func (s *Server) domainFree(u *User, name string) bool {
	if u.IsAdmin() {
		return true
	}
	name = strings.TrimPrefix(strings.ToLower(strings.TrimSuffix(name, ".")), "*.")
	if name == "" {
		return false
	}
	// A public suffix (com.ua, pp.ua, github.io) is no one's: taking it
	// would block every user's domains under it.
	if _, err := publicsuffix.EffectiveTLDPlusOne(name); err != nil {
		return false
	}
	var n int
	if err := s.db.QueryRow(domainOwnersSQL, name, u.ID).Scan(&n); err != nil {
		return false
	}
	return n == 0
}

// domainsFree checks each name and writes the error for the first one taken.
func (s *Server) domainsFree(w http.ResponseWriter, u *User, names ...string) bool {
	for _, n := range names {
		if !s.domainFree(u, n) {
			apiError(w, 403, "domain_owned", n)
			return false
		}
	}
	return true
}
