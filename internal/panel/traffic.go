package panel

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"time"

	"sova/internal/agent"
)

// trafficLoop adds up the sites' traffic every ten minutes.
func (s *Server) trafficLoop(ctx context.Context) {
	t := time.NewTimer(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		s.countTraffic(ctx)
		s.tellTraffic(time.Now())
		t.Reset(10 * time.Minute)
	}
}

func (s *Server) countTraffic(ctx context.Context) {
	s.trafficMu.Lock()
	defer s.trafficMu.Unlock()
	if err := s.readTraffic(ctx, 0); err != nil {
		s.log.Warn("traffic", "err", err)
		return
	}
	cut := time.Now().AddDate(-2, 0, 0).Format(time.DateOnly)
	_, _ = s.db.Exec(`DELETE FROM traffic_usage WHERE day < ?`, cut)
	_, _ = s.db.Exec(`DELETE FROM traffic WHERE day < ?`, cut)
	_, _ = s.db.Exec(`DELETE FROM traffic_pos WHERE site_id NOT IN (SELECT id FROM sites)`)
}

// readTraffic runs under trafficMu. An owner change drains just that owner's logs.
func (s *Server) readTraffic(ctx context.Context, owner int64) error {
	rows, err := s.db.Query(`SELECT s.id, COALESCE(p.inode, 0), COALESCE(p.pos, 0) FROM sites s LEFT JOIN traffic_pos p ON p.site_id = s.id WHERE s.status <> 'deleting' AND (? = 0 OR s.sysuser_id = ?)`, owner, owner)
	if err != nil {
		return err
	}
	var ask []agent.TrafficPos
	for rows.Next() {
		var p agent.TrafficPos
		var inode int64
		if err := rows.Scan(&p.ID, &inode, &p.Pos); err != nil {
			rows.Close()
			return err
		}
		p.Inode = uint64(inode)
		ask = append(ask, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	// In parts: an answer has a limit, and one failure should not lose all.
	for len(ask) > 0 {
		n := min(len(ask), 100)
		var got []agent.SiteTraffic
		if err := s.agent.CallTimeout(ctx, 10*time.Minute, "traffic.read", ask[:n], &got); err != nil {
			return err
		}
		ask = ask[n:]
		for _, x := range got {
			if err := s.addTraffic(x); err != nil {
				if owner != 0 {
					return err
				}
				s.log.Warn("traffic", "site", x.ID, "err", err)
			}
		}
	}
	return ctx.Err()
}

// addTraffic keeps the sums together with how far they were read.
func (s *Server) addTraffic(x agent.SiteTraffic) error {
	return s.inTx(func(tx *sql.Tx) error {
		var user sql.NullInt64
		if err := tx.QueryRow(`SELECT o.panel_user_id FROM sites s JOIN sysusers o ON o.id=s.sysuser_id WHERE s.id=?`, x.ID).Scan(&user); err != nil {
			return err
		}
		for day, d := range x.Days {
			if _, err := tx.Exec(`INSERT INTO traffic (site_id, day, bytes_out, bytes_in, hits)
				VALUES (?, ?, ?, ?, ?)
				ON CONFLICT(site_id, day) DO UPDATE SET bytes_out = bytes_out + excluded.bytes_out, bytes_in = bytes_in + excluded.bytes_in,
					hits = hits + excluded.hits`, x.ID, day, d.Out, d.In, d.Hits); err != nil {
				return err
			}
			if user.Valid {
				if _, err := tx.Exec(`INSERT INTO traffic_usage(user_id,day,bytes_out) VALUES(?,?,?)
					ON CONFLICT(user_id,day) DO UPDATE SET bytes_out=bytes_out+excluded.bytes_out`, user.Int64, day, d.Out); err != nil {
					return err
				}
			}
		}
		_, err := tx.Exec(`INSERT INTO traffic_pos (site_id, inode, pos) VALUES (?,?,?) ON CONFLICT(site_id) DO UPDATE SET inode = excluded.inode, pos = excluded.pos`,
			x.ID, int64(x.Inode), x.Pos)
		return err
	})
}

// tellTraffic tells clients, and for the second time administrators as well,
// that the month's traffic of the plan is nearly or fully used. Sites go on.
func (s *Server) tellTraffic(now time.Time) {
	month := now.Format("2006-01")
	rows, err := s.db.Query(`SELECT u.id, u.login, u.traffic_told, p.traffic_gb,
		(SELECT COALESCE(SUM(bytes_out), 0) FROM traffic_usage WHERE user_id = u.id AND day >= ?1 || '-01' AND day <= ?1 || '-31')
		FROM users u JOIN hosting_plans p ON p.id = u.plan_id WHERE p.traffic_gb > 0 AND u.role = 'user' AND u.status = 'active' AND u.trashed = 0`, month)
	if err != nil {
		s.log.Warn("traffic limits", "err", err)
		return
	}
	type row struct {
		id, gb, used int64
		login, told  string
	}
	var list []row
	for rows.Next() {
		var x row
		if rows.Scan(&x.id, &x.login, &x.told, &x.gb, &x.used) == nil {
			list = append(list, x)
		}
	}
	rows.Close()
	for _, x := range list {
		limit := x.gb << 30
		level := ""
		switch {
		case x.used >= limit:
			level = "100"
		case x.used >= limit/10*8:
			level = "80"
		}
		told, at, _ := strings.Cut(x.told, ":")
		if level == "" || told == month && (at == level || at == "100") {
			continue
		}
		if _, err := s.db.Exec(`UPDATE users SET traffic_told = ? WHERE id = ?`, month+":"+level, x.id); err != nil {
			continue
		}
		s.notify(notice{Cat: "sites", Users: []int64{x.id}, Text: func(l string) string {
			return "📶 " + esc(tr(l, "traffic."+level, sizeText(l, x.used), sizeText(l, limit)))
		}})
		if level == "100" {
			s.notify(notice{Cat: "sites", Admins: true, Text: func(l string) string {
				return "📶 " + esc(tr(l, "traffic.client", x.login, sizeText(l, x.used), sizeText(l, limit)))
			}})
		}
	}
}

type trafficPart struct {
	Key  string `json:"key"` // a day or a month
	Out  int64  `json:"out"`
	In   int64  `json:"in"`
	Hits int64  `json:"hits"`
}

func (s *Server) trafficBy(site int64, cut int, since string) ([]trafficPart, error) {
	rows, err := s.db.Query(`SELECT substr(day, 1, ?) k, SUM(bytes_out), SUM(bytes_in), SUM(hits) FROM traffic WHERE site_id = ? AND day >= ? GROUP BY k ORDER BY k`, cut, site, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []trafficPart{}
	for rows.Next() {
		var p trafficPart
		if err := rows.Scan(&p.Key, &p.Out, &p.In, &p.Hits); err != nil {
			return nil, err
		}
		list = append(list, p)
	}
	return list, rows.Err()
}

// handleSiteTraffic: the last 31 days and 13 months of one site.
func (s *Server) handleSiteTraffic(w http.ResponseWriter, r *http.Request) {
	x, ok := s.siteShared(w, r, rightView)
	if !ok {
		return
	}
	now := time.Now()
	days, err := s.trafficBy(x.ID, 10, now.AddDate(0, 0, -30).Format(time.DateOnly))
	if err == nil {
		var months []trafficPart
		first := time.Date(now.Year(), now.Month()-12, 1, 0, 0, 0, 0, now.Location())
		if months, err = s.trafficBy(x.ID, 7, first.Format(time.DateOnly)); err == nil {
			writeJSON(w, 200, map[string]any{"today": now.Format(time.DateOnly), "days": days, "months": months})
			return
		}
	}
	apiError(w, 500, "internal")
}

// siteTraffic: what every site sent this month.
func (s *Server) siteTraffic() map[int64]int64 {
	m := map[int64]int64{}
	rows, err := s.db.Query(`SELECT site_id, SUM(bytes_out) FROM traffic WHERE day >= ? GROUP BY site_id`, time.Now().Format("2006-01")+"-01")
	if err != nil {
		return m
	}
	defer rows.Close()
	for rows.Next() {
		var id, n int64
		if rows.Scan(&id, &n) == nil {
			m[id] = n
		}
	}
	return m
}
