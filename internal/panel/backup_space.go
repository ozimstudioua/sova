package panel

import (
	"context"
	"database/sql"
	"slices"
	"time"

	"sova/internal/agent"
)

// How much space copies take, how much there is in each storage, and how that
// changed from day to day. An incremental copy's own size says only what it
// added when it was made; what the whole repository takes is measured.

const spaceEvery = 3 * time.Hour

type StorageSpace struct {
	Total int64 `json:"total"` // 0: unknown
	Free  int64 `json:"free"`
	At    int64 `json:"at"`
	// Used is what the copies take, By whose they are, the biggest first.
	Used int64      `json:"used"`
	By   []SpaceUse `json:"by"`
	Days []SpaceDay `json:"days"`
}

type SpaceUse struct {
	Plan string `json:"plan,omitempty"`
	Kind string `json:"kind"` // plan | clients | old (of plans since deleted)
	Size int64  `json:"size"`
}

type SpaceDay struct {
	Day   int64 `json:"day"`
	Used  int64 `json:"used"`
	Total int64 `json:"total"`
	Free  int64 `json:"free"`
}

// spaceUsed counts what copies take in a storage.
func (s *Server) spaceUsed(storage int64) (int64, []SpaceUse, error) {
	by, total := []SpaceUse{}, int64(0)
	rows, err := s.db.Query(`SELECT COALESCE(p.name, ''), CASE WHEN b.user_id IS NOT NULL THEN 'clients' WHEN p.id IS NULL THEN 'old' ELSE 'plan' END AS kind,
			CASE WHEN b.repo = '' THEN SUM(b.size) ELSE COALESCE(MAX(r.size), SUM(b.size)) END
		FROM backups b LEFT JOIN backup_plans p ON p.id = b.plan_id LEFT JOIN backup_repos r ON r.repo = b.repo
		WHERE b.storage_id = ? AND (b.status <> 'failed' OR b.repo <> '')
		GROUP BY kind, CASE WHEN b.user_id IS NULL THEN p.id END, b.repo`, storage)
	err = eachRow(rows, err, func() error {
		var u SpaceUse
		if err := rows.Scan(&u.Plan, &u.Kind, &u.Size); err != nil {
			return err
		}
		if u.Kind != "plan" {
			u.Plan = ""
		}
		total += u.Size
		if i := slices.IndexFunc(by, func(x SpaceUse) bool { return x.Kind == u.Kind && x.Plan == u.Plan }); i >= 0 {
			by[i].Size += u.Size
		} else {
			by = append(by, u)
		}
		return nil
	})
	slices.SortStableFunc(by, func(a, b SpaceUse) int { return int(max(-1, min(1, b.Size-a.Size))) })
	return total, by, err
}

func (s *Server) storageSpace(storage int64) *StorageSpace {
	used, by, err := s.spaceUsed(storage)
	if err != nil {
		return nil
	}
	sp := &StorageSpace{Used: used, By: by, Days: []SpaceDay{}}
	rows, err := s.db.Query(`SELECT day, used, total, free, at FROM backup_space WHERE storage_id = ? AND day > unixepoch()/86400 - 90 ORDER BY day`, storage)
	if eachRow(rows, err, func() error {
		var d SpaceDay
		err := rows.Scan(&d.Day, &d.Used, &d.Total, &d.Free, &sp.At)
		sp.Days = append(sp.Days, d)
		sp.Total, sp.Free = d.Total, d.Free
		return err
	}) != nil {
		return nil
	}
	return sp
}

// measureStorage asks the storage how much there is. repos: also what each
// repository in it takes, which in a remote one means reading lists.
func (s *Server) measureStorage(ctx context.Context, id int64, repos bool) error {
	st, err := s.storage(id)
	if err != nil {
		return err
	}
	q := agent.BackupSpaceParams{Target: st.Config, Repos: []string{}}
	if repos {
		rows, err := s.db.Query(`SELECT DISTINCT repo FROM backups WHERE storage_id = ? AND repo <> ''`, id)
		if err := eachRow(rows, err, func() error {
			var r string
			err := rows.Scan(&r)
			q.Repos = append(q.Repos, r)
			return err
		}); err != nil {
			return err
		}
	}
	var sp agent.BackupSpace
	if err := s.agent.CallTimeout(ctx, 10*time.Minute, "backup.space", q, &sp); err != nil {
		return err
	}
	return s.inTx(func(tx *sql.Tx) error {
		for r, n := range sp.Repos {
			if _, err := tx.Exec(`INSERT INTO backup_repos (repo, size) VALUES (?,?) ON CONFLICT(repo) DO UPDATE SET size = excluded.size, at = unixepoch()`, r, n); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`INSERT INTO backup_space (storage_id, day, used, total, free) VALUES (?, unixepoch()/86400, 0, ?, ?)
			ON CONFLICT(storage_id, day) DO UPDATE SET total = excluded.total, free = excluded.free, at = unixepoch()`, id, sp.Total, sp.Free)
		return err
	})
}

// recordSpace measures a storage and writes the day's line down.
func (s *Server) recordSpace(ctx context.Context, id int64, repos bool) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	if err := s.measureStorage(ctx, id, repos); err != nil {
		s.log.Debug("backup space", "storage", id, "err", err)
		return
	}
	if used, _, err := s.spaceUsed(id); err == nil {
		_, _ = s.db.Exec(`UPDATE backup_space SET used = ? WHERE storage_id = ? AND day = unixepoch()/86400`, used, id)
	}
}

// freshLocal: this server's own disk is asked anew when the page is opened.
func (s *Server) freshLocal(ctx context.Context, id int64) {
	var n int
	if s.db.QueryRow(`SELECT COUNT(*) FROM backup_space WHERE storage_id = ? AND at > unixepoch() - 10`, id).Scan(&n) != nil || n > 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	s.recordSpace(ctx, id, false)
}

func (s *Server) spaceLoop(ctx context.Context) {
	wait := time.Minute
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = spaceEvery
		for _, st := range s.storages(nil) {
			s.recordSpace(ctx, st.ID, true)
		}
		_, _ = s.db.Exec(`DELETE FROM backup_space WHERE day < unixepoch()/86400 - 400`)
		_, _ = s.db.Exec(`DELETE FROM backup_repos WHERE repo NOT IN (SELECT repo FROM backups) AND repo NOT IN (SELECT repo FROM backup_plans)`)
	}
}
