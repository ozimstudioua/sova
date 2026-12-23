package panel

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
)

// The same scope applies to the directory and to updates. Billing Pro shops
// and their customers are administered separately by their owners.
const clusterClientSQL = `SELECT u.id,u.created_at,u.login,u.first_name,u.last_name,u.phone,u.email,u.lang,
	u.status,u.ssh,u.ai,u.wordpress,u.analytics,u.speed,u.diskanalyzer,u.cloudflare,u.replay,u.dbdoctor,u.siteaudit,u.antispam,
	coalesce(u.plan_id,0),coalesce(p.name,''),u.paid_until,u.billing_suspended
	FROM users u LEFT JOIN hosting_plans p ON p.id=u.plan_id
	WHERE u.trashed=0 AND u.guest=0 AND u.role='user' AND u.shop IS NULL
	AND NOT EXISTS(SELECT 1 FROM billing_shops b WHERE b.reseller=u.id AND b.removed=0)`

type clusterClient struct {
	ID           int64  `json:"id"`
	Created      int64  `json:"created_at"`
	Login        string `json:"login"`
	FirstName    string `json:"first_name"`
	LastName     string `json:"last_name"`
	Phone        string `json:"phone"`
	Email        string `json:"email"`
	Lang         string `json:"lang"`
	Status       string `json:"status"`
	SSH          string `json:"ssh"`
	AI           string `json:"ai"`
	WordPress    string `json:"wordpress"`
	Analytics    string `json:"analytics"`
	Speed        string `json:"speed"`
	DiskAnalyzer string `json:"diskanalyzer"`
	Cloudflare   string `json:"cloudflare"`
	Replay       string `json:"replay"`
	DBDoctor     string `json:"dbdoctor"`
	SiteAudit    string `json:"siteaudit"`
	Antispam     string `json:"antispam"`
	PlanID       int64  `json:"plan_id"`
	Plan         string `json:"plan"`
	PaidUntil    int64  `json:"paid_until"`
	Suspended    bool   `json:"suspended"`
	Revision     string `json:"revision,omitempty"`
}

func readClusterClient(row interface{ Scan(...any) error }) (clusterClient, error) {
	var c clusterClient
	err := row.Scan(&c.ID, &c.Created, &c.Login, &c.FirstName, &c.LastName, &c.Phone, &c.Email, &c.Lang,
		&c.Status, &c.SSH, &c.AI, &c.WordPress, &c.Analytics, &c.Speed, &c.DiskAnalyzer, &c.Cloudflare, &c.Replay, &c.DBDoctor, &c.SiteAudit, &c.Antispam,
		&c.PlanID, &c.Plan, &c.PaidUntil, &c.Suspended)
	if err == nil {
		data, _ := json.Marshal(c)
		sum := sha256.Sum256(data)
		c.Revision = hex.EncodeToString(sum[:])
	}
	return c, err
}

func (s *Server) clusterClients(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.QueryContext(r.Context(), clusterClientSQL+" ORDER BY u.login")
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	defer rows.Close()
	list := []clusterClient{}
	for rows.Next() {
		c, err := readClusterClient(rows)
		if err != nil {
			apiError(w, 500, "internal")
			return
		}
		list = append(list, c)
	}
	if rows.Err() != nil {
		apiError(w, 500, "internal")
		return
	}
	writeJSON(w, 200, map[string]any{"clients": list})
}
