package panel

import (
	"context"
	"time"

	"sova/internal/agent"
)

// repairs names the set of one-time repairs of what earlier versions left.
const repairs = "2026-12-cron-pgsql"

// repairOnce goes over an existing server once after an update:
//   - crontabs with "\%" in a command, which cron cut short there;
//   - PostgreSQL databases whose owner cannot read what other users made.
//
// What fails is tried again at the next start.
func (s *Server) repairOnce(ctx context.Context) {
	var done string
	s.getSetting("repairs", &done)
	if done == repairs {
		return
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(20 * time.Second): // the agent restarts along with the panel
	}
	if err := s.repair(ctx); err != nil {
		s.log.Warn("repairs after an update", "err", err)
		return
	}
	_ = s.setSetting("repairs", repairs)
}

func (s *Server) repair(ctx context.Context) error {
	owners, err := s.strings(`SELECT DISTINCT su.name FROM cron_jobs c JOIN sysusers su ON su.id = c.sysuser_id WHERE instr(c.command, '\') > 0`)
	if err != nil {
		return err
	}
	var failed error
	for _, o := range owners {
		cronEditMu.Lock()
		err := s.applyCronCtx(ctx, o)
		cronEditMu.Unlock()
		if err != nil {
			failed = err
		}
	}
	rows, err := s.db.Query(`SELECT d.name, u.name FROM databases d JOIN db_users u ON u.database_id = d.id WHERE d.engine = 'pgsql' AND d.trashed = 0 ORDER BY d.id, u.id`)
	if err != nil {
		return err
	}
	var list []agent.DBGrantsParams
	for rows.Next() {
		var db, user string
		if err := rows.Scan(&db, &user); err != nil {
			rows.Close()
			return err
		}
		if n := len(list); n > 0 && list[n-1].Name == db {
			list[n-1].Users = append(list[n-1].Users, user)
		} else {
			list = append(list, agent.DBGrantsParams{Name: db, Owner: user})
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, p := range list {
		if err := s.agent.CallTimeout(ctx, 2*time.Minute, "db.grants", p, nil); err != nil {
			failed = err
		}
	}
	return failed
}

func (s *Server) strings(query string) ([]string, error) {
	rows, err := s.db.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
