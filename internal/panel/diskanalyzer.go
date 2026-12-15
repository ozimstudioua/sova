package panel

import (
	"encoding/json"
	"net/http"
	"time"

	"sova/internal/fsop"
)

type diskOwner struct {
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	Trashed bool   `json:"trashed"`
}

type diskAccount struct {
	Login  string      `json:"login"`
	Owners []diskOwner `json:"owners"`
	Mail   int64       `json:"mail"`
	DB     int64       `json:"db"`
	Copies int64       `json:"copies"`
	Apps   int64       `json:"apps"`
}

// Use the same periodic measurements as the quota page. Opening the
// overview should not launch a separate recursive scan for every owner.
func (s *Server) diskAccounts() ([]*diskAccount, error) {
	rows, err := s.db.Query(`SELECT u.id,u.login,
 COALESCE(m.bytes,0), COALESCE(d.bytes,0), COALESCE(b.bytes,0), COALESCE(a.bytes,0)
 FROM users u
 LEFT JOIN (SELECT user_id,SUM(disk_bytes) bytes FROM mail_domains GROUP BY user_id) m ON m.user_id=u.id
 LEFT JOIN (SELECT user_id,SUM(disk_bytes) bytes FROM databases GROUP BY user_id) d ON d.user_id=u.id
 LEFT JOIN (SELECT b.user_id,SUM(b.size) bytes FROM backups b JOIN backup_storages st ON st.id=b.storage_id WHERE st.type='local' GROUP BY b.user_id) b ON b.user_id=u.id
 LEFT JOIN (SELECT user_id,SUM(disk_bytes) bytes FROM docker_apps GROUP BY user_id) a ON a.user_id=u.id
 WHERE u.trashed=0 AND u.guest=0 ORDER BY u.login`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byID := map[int64]*diskAccount{}
	accounts := []*diskAccount{}
	for rows.Next() {
		var id int64
		a := &diskAccount{Owners: []diskOwner{}}
		if err := rows.Scan(&id, &a.Login, &a.Mail, &a.DB, &a.Copies, &a.Apps); err != nil {
			return nil, err
		}
		accounts = append(accounts, a)
		byID[id] = a
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	owners, err := s.db.Query(`SELECT COALESCE(panel_user_id,0),name,disk_bytes,trashed FROM sysusers ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer owners.Close()
	var other *diskAccount
	for owners.Next() {
		var id int64
		var o diskOwner
		if err := owners.Scan(&id, &o.Name, &o.Size, &o.Trashed); err != nil {
			return nil, err
		}
		a := byID[id]
		if a == nil {
			if other == nil {
				other = &diskAccount{}
				accounts = append(accounts, other)
			}
			a = other
		}
		a.Owners = append(a.Owners, o)
	}
	return accounts, owners.Err()
}

func (s *Server) handleDiskAnalyzer(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	if !s.moduleAllowed(u, "diskanalyzer") {
		apiError(w, 403, "forbidden")
		return
	}
	if !u.IsAdmin() {
		writeJSON(w, 200, map[string]bool{"admin": false})
		return
	}
	accounts, err := s.diskAccounts()
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	writeJSON(w, 200, map[string]any{"admin": true, "accounts": accounts})
}

func (s *Server) handleServerUsage(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	if !u.IsAdmin() || !s.moduleAllowed(u, "diskanalyzer") {
		apiError(w, 403, "forbidden")
		return
	}
	p, err := fsop.Clean(r.URL.Query().Get("path"))
	if err != nil {
		apiError(w, 400, "invalid_path")
		return
	}
	longTransfer(w)
	var report json.RawMessage
	if err := s.agent.CallTimeout(r.Context(), 30*time.Minute, "disk.server", p, &report); err != nil {
		fsAPIError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"usage": report})
}
