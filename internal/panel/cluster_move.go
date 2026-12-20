package panel

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"sova/internal/auth"
)

// A node never hands its main API credential or a full migration key
// to a peer. Temporary grants die with the originating token or site.
func (s *Server) clusterExport(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Domain string `json:"domain"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	raw, _ := auth.NewToken()
	key := "sc." + raw
	u := userFrom(r)
	_, _ = s.db.Exec("DELETE FROM cluster_exports WHERE expires_at<=unixepoch()")
	res, err := s.db.Exec(`INSERT INTO cluster_exports(hash,token_id,site_id,domain,expires_at)
        SELECT ?,?,id,domain,unixepoch()+86400 FROM sites WHERE domain=? AND status='active' AND trashed=0 AND staging_of IS NULL`,
		auth.HashToken(key), u.ClusterID, in.Domain)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	if n, _ := res.RowsAffected(); n != 1 {
		apiError(w, 409, "cluster_site")
		return
	}
	s.audit(r, u, "cluster.export", in.Domain, true, "24h")
	writeJSON(w, 201, map[string]string{"key": key})
}

func (s *Server) serveClusterExport(w http.ResponseWriter, r *http.Request, token string) {
	var domain string
	var site int64
	err := s.db.QueryRow(`SELECT e.site_id,e.domain FROM cluster_exports e
        JOIN api_tokens t ON t.id=e.token_id AND t.cluster=1 JOIN users u ON u.id=t.user_id
        JOIN sites s ON s.id=e.site_id AND s.domain=e.domain
        WHERE e.hash=? AND e.expires_at>unixepoch() AND u.status='active' AND u.role='admin'
          AND s.trashed=0 AND s.status='active'`, auth.HashToken(token)).Scan(&site, &domain)
	if err != nil || s.cfg.InsecureHTTP {
		s.exportLimit.Fail(limitKey(clientIP(r)))
		apiError(w, 401, "unauthorized")
		return
	}
	q := r.URL.Query()
	switch r.PathValue("kind") {
	case "":
		m, err := s.manifestFor(r.Context(), domain)
		if err != nil {
			apiError(w, 500, "cluster_site")
			return
		}
		s.audit(r, nil, "cluster.manifest", domain, true, "")
		writeJSON(w, 200, m)
		return
	case "site":
		if q.Get("domain") == domain {
			s.handleExportItem(w, r)
			return
		}
	case "db":
		var n int
		if s.db.QueryRow("SELECT 1 FROM databases WHERE site_id=? AND engine=? AND name=? AND trashed=0", site, q.Get("engine"), q.Get("name")).Scan(&n) == nil {
			s.handleExportItem(w, r)
			return
		}
	}
	apiError(w, 403, "forbidden")
}

func clusterManifest(m *Manifest, domain string) *Manifest {
	out := &Manifest{Version: m.Version, Hostname: m.Hostname, IP4: m.IP4, IP6: m.IP6}
	for _, x := range m.Sites {
		if x.Domain == domain {
			out.Sites = []MigSite{x}
			for _, o := range m.Owners {
				if o.Name == x.Owner {
					out.Owners = []MigOwner{o}
					for _, u := range m.Users {
						if u.Login == o.PanelUser {
							out.Users = []MigUser{u}
						}
					}
				}
			}
		}
	}
	if len(out.Owners) != 1 {
		return nil
	}
	// Administrator logins never travel with a site.
	if len(out.Users) == 0 {
		out.Owners[0].PanelUser = ""
	}
	for _, d := range m.Databases {
		if d.Site == domain {
			if d.PanelUser != out.Owners[0].PanelUser {
				d.PanelUser = ""
			}
			out.Databases = append(out.Databases, d)
		}
	}
	return out
}

func (s *Server) clusterImport(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Source string `json:"source"`
		Pin    string `json:"pin"`
		Key    string `json:"key"`
		Domain string `json:"domain"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	src, err := url.Parse(in.Source)
	if err != nil || src.Hostname() == "" || in.Source != "https://"+src.Host || len(in.Pin) != 64 || !strings.HasPrefix(in.Key, "sc.") || in.Domain == "" {
		apiError(w, 400, "bad_request")
		return
	}
	m := Migration{Source: in.Source, fp: in.Pin, token: in.Key}
	resp, err := m.get(r.Context(), "/api/migrate/source/manifest")
	if err != nil {
		apiError(w, 502, "migrate_connect")
		return
	}
	defer resp.Body.Close()
	var man Manifest
	if json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&man) != nil {
		apiError(w, 502, "migrate_connect")
		return
	}
	data := clusterManifest(&man, in.Domain)
	if data == nil {
		apiError(w, 409, "cluster_site")
		return
	}
	x := data.Sites[0]
	for _, name := range append([]string{x.Domain}, x.Aliases...) {
		if s.nameTaken(name, 0) {
			apiError(w, 409, "cluster_conflict")
			return
		}
	}
	items := []MigItem{{Kind: "site", Key: x.Domain, Status: "pending"}}
	for _, db := range data.Databases {
		if s.dbNamesFree(db.Engine, db.Name, "") != "" {
			apiError(w, 409, "cluster_conflict")
			return
		}
		for _, user := range db.Users {
			if s.dbNamesFree(db.Engine, "", user.Name) != "" {
				apiError(w, 409, "cluster_conflict")
				return
			}
		}
		items = append(items, MigItem{Kind: "db", Key: db.Engine + ":" + db.Name, Status: "pending"})
	}
	body, _ := json.Marshal(data)
	list, _ := json.Marshal(items)
	u := userFrom(r)
	var task, id int64
	err = s.inTx(func(tx *sql.Tx) error {
		// Never silently attach imported data to an unrelated local login.
		var taken bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sysusers WHERE name=?) OR EXISTS(SELECT 1 FROM users WHERE login=?) OR
            EXISTS(SELECT 1 FROM migrations WHERE status='running' AND json_extract(items,'$[0].key')=?)`, x.Owner, data.Owners[0].PanelUser, x.Domain).Scan(&taken); err != nil {
			return err
		}
		if taken {
			return errChanged
		}
		res, err := tx.Exec(`INSERT INTO migrations(source,token,fingerprint,manifest,status,items) VALUES(?,?,?,?,'running',?)`, in.Source, in.Key, in.Pin, string(body), string(list))
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		if err != nil {
			return err
		}
		task, err = enqueueTx(tx, "migrate.run", nil, u, m.Source, map[string]int64{"migration_id": id, "user_id": u.ID})
		return err
	})
	if errors.Is(err, errChanged) {
		apiError(w, 409, "cluster_conflict")
		return
	}
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.wakeFor("migrate.run")
	s.audit(r, u, "cluster.import", in.Domain, true, in.Source)
	writeJSON(w, 202, map[string]int64{"task_id": task, "id": id})
}
