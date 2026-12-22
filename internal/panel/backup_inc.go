package panel

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"sova/internal/agent"
)

// Incremental copies. A plan's copies lie together in one repository at its
// storage; each is whole to restore from, and shares with the others what did
// not change. So a damaged file there may be a part of many copies, and the
// panel looks after them: it reads the storage back piece by piece every week
// and once a month restores the newest copy aside.

const (
	incParts      = 5 // the whole storage is read in so many checks
	incCheckEvery = 7 * 24 * time.Hour
	incTryEvery   = 30 * 24 * time.Hour
	incPruneEvery = 24 * time.Hour
)

func newIncRepo() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "inc-" + hex.EncodeToString(b[:])
}

// checkIncPlan: the code of the refusal, or "".
func checkIncPlan(u *User, p *Plan, st *Storage) string {
	switch {
	case !u.IsAdmin():
		return "backup_inc_admin"
	case p.Docker != "none":
		return "backup_inc_docker"
	case st.Type != "local" && st.Type != "sftp" && st.Type != "s3":
		return "backup_inc_storage"
	case !p.Encrypt:
		return "backup_inc_password"
	}
	return ""
}

func (b *Backup) incRepo(t agent.BackupTarget) agent.IncRepo {
	return agent.IncRepo{Repo: b.repo, Target: t, Password: b.password}
}

// deleteInc takes a run's copies out of the repository, or removes the
// repository when nothing else is or will be in it.
func (s *Server) deleteInc(ctx context.Context, b *Backup, t agent.BackupTarget) error {
	var others int
	if err := s.db.QueryRow(`SELECT (SELECT COUNT(*) FROM backups WHERE repo = ?1 AND target = ?2 AND id <> ?3) + (SELECT COUNT(*) FROM backup_plans WHERE repo = ?1)`,
		b.repo, b.target, b.ID).Scan(&others); err != nil {
		return err
	}
	if others == 0 {
		return s.agent.CallTimeout(ctx, 12*time.Hour, "backup.inc_drop", b.incRepo(t), nil)
	}
	snaps := []string{}
	for _, it := range b.Items {
		if it.Snap != "" {
			snaps = append(snaps, it.Snap)
		}
	}
	if len(snaps) == 0 {
		return nil
	}
	return s.agent.CallTimeout(ctx, 12*time.Hour, "backup.inc_forget", agent.IncForgetParams{IncRepo: b.incRepo(t), Snaps: snaps}, nil)
}

// pruneInc gives back the space of removed copies, once a day at most: in a
// remote storage this reads and writes a good deal.
func (s *Server) pruneInc(ctx context.Context, p *Plan) error {
	res, err := s.db.Exec(`UPDATE backup_plans SET pruned_at = unixepoch() WHERE id = ? AND gen = ? AND pruned_at < unixepoch() - ?`, p.ID, p.gen, int64(incPruneEvery/time.Second))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return nil
	}
	st, err := s.storage(p.StorageID)
	if err != nil {
		return err
	}
	return s.agent.CallTimeout(ctx, 12*time.Hour, "backup.inc_forget", agent.IncForgetParams{IncRepo: agent.IncRepo{Repo: p.repo, Target: st.Config, Password: p.password}, Prune: true}, nil)
}

// freeRepo gives back the space of a copy someone deleted: they did it for
// that. With more of the same repository to be
// deleted, the last one does it for all.
func (s *Server) freeRepo(ctx context.Context, b *Backup) {
	var more, left int
	if b.repo == "" || s.db.QueryRow(`SELECT (SELECT COUNT(*) FROM tasks t JOIN backups q ON q.id = json_extract(t.params, '$.backup_id') AND q.gen = json_extract(t.params, '$.gen') WHERE t.kind = 'backup.delete' AND t.status = 'queued' AND q.repo = ?1), (SELECT COUNT(*) FROM backups WHERE repo = ?1) + (SELECT COUNT(*) FROM backup_plans WHERE repo = ?1)`, b.repo).Scan(&more, &left) != nil || more > 0 || left == 0 {
		return
	}
	st, err := s.backupStorage(b)
	if err == nil {
		err = s.agent.CallTimeout(ctx, 12*time.Hour, "backup.inc_forget", agent.IncForgetParams{IncRepo: b.incRepo(st.Config), Prune: true}, nil)
	}
	if err != nil {
		s.log.Warn("giving back the space of a deleted copy", "repo", b.repo, "err", err)
	}
}

// dropEmptyRepo removes what a deleted plan leaves when it has no copies:
// nothing refers to it any more.
func (s *Server) dropEmptyRepo(r agent.IncRepo) {
	var n int
	if s.db.QueryRow(`SELECT (SELECT COUNT(*) FROM backups WHERE repo = ?1) + (SELECT COUNT(*) FROM backup_plans WHERE repo = ?1)`, r.Repo).Scan(&n) != nil || n > 0 {
		return
	}
	if err := s.agent.CallTimeout(context.Background(), 12*time.Hour, "backup.inc_drop", r, nil); err != nil {
		s.log.Warn("removing an empty repository", "repo", r.Repo, "err", err)
	}
}

// shrunk: the newest copy of another server holds less than half of what one
// of the older ones does; both sizes, or zeros,
// and whether the one before was still in order. Whoever broke into that server
// and wiped it cannot remove the copies here, but new empty ones would push
// the good ones out. They stay until an administrator deletes them.
func (s *Server) shrunk(p *Plan) (was, now int64, first bool) {
	if !p.Incremental || p.SourceID == nil {
		return 0, 0, false
	}
	list, err := s.backupList(`WHERE b.plan_id = ? AND b.status IN ('done','partial') ORDER BY b.id DESC`, p.ID)
	if err != nil || len(list) == 0 {
		return 0, 0, false
	}
	var before int64
	for i, b := range list {
		var full int64
		for _, it := range b.Items {
			full += it.Full
		}
		switch i {
		case 0:
			now = full
		case 1:
			before = full
		}
		was = max(was, full)
	}
	if now*2 >= was {
		return 0, 0, false
	}
	return was, now, before*2 >= was
}

// newestInc is the plan's newest copy in its present repository.
func (s *Server) newestInc(p *Plan) (*Backup, error) {
	return scanBackup(s.db.QueryRow(`SELECT `+backupCols+`WHERE b.plan_id = ? AND b.repo = ? AND b.status IN ('done','partial') ORDER BY b.id DESC LIMIT 1`, p.ID, p.repo))
}

// incCheckDue: at night, a week after the last check; the day after a bad one.
func incCheckDue(p *Plan, now time.Time) bool {
	wait := incCheckEvery
	if p.CheckError != "" {
		wait = 20 * time.Hour
	}
	since := now.Sub(time.Unix(p.CheckedAt, 0))
	h := now.In(localZone()).Hour()
	return since > wait && (h >= 1 && h < 6 || p.CheckedAt > 0 && since > wait+48*time.Hour)
}

func (s *Server) queueIncCheck(p *Plan, now time.Time) {
	if !p.Enabled || p.userID != nil || !incCheckDue(p, now) || s.incCheckQueued(p.ID) {
		return
	}
	if _, err := s.newestInc(p); err != nil {
		return // nothing to check yet
	}
	_, _ = s.enqueue("backup.verify", nil, nil, p.Name, map[string]any{"plan_id": p.ID, "gen": p.gen})
}

func (s *Server) incCheckQueued(planID int64) bool {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM tasks WHERE kind = 'backup.verify' AND status IN ('queued','running') AND json_extract(params, '$.plan_id') = ?`, planID).Scan(&n)
	return n > 0
}

func (s *Server) handlePlanVerify(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	p, err := s.ownPlan(u, pathID(r, "id"))
	if err != nil || !p.Incremental {
		apiError(w, 404, "not_found")
		return
	}
	if s.incCheckQueued(p.ID) {
		apiError(w, 409, "backup_running")
		return
	}
	if _, err := s.newestInc(p); err != nil {
		apiError(w, 409, "backup_inc_none")
		return
	}
	tid, err := s.enqueue("backup.verify", nil, u, p.Name, map[string]any{"plan_id": p.ID, "gen": p.gen, "try": true})
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, u, "backup.verify", p.Name, true, "")
	writeJSON(w, 202, map[string]int64{"task_id": tid})
}

// taskBackupVerify reads a part of the storage back and, once a month or when
// asked, restores the newest copy aside.
func (s *Server) taskBackupVerify(ctx context.Context, params string, logf func(string, ...any)) error {
	var in struct {
		PlanID int64  `json:"plan_id"`
		Gen    string `json:"gen"`
		Try    bool   `json:"try"`
	}
	if err := json.Unmarshal([]byte(params), &in); err != nil {
		return err
	}
	p, err := s.planOf(in.PlanID, in.Gen)
	if err != nil {
		return errors.New("the plan no longer exists")
	}
	b, err := s.newestInc(p)
	if err != nil {
		return errors.New("there is no copy to check")
	}
	st, err := s.backupStorage(b)
	if err != nil {
		return err
	}
	var part int
	_ = s.db.QueryRow(`SELECT check_part FROM backup_plans WHERE id = ?`, p.ID).Scan(&part)
	part = part%incParts + 1
	var bad []string
	logf("reading back part %d of %d of the storage", part, incParts)
	if err := s.agent.CallTimeout(ctx, 12*time.Hour, "backup.inc_check", agent.IncCheckParams{IncRepo: b.incRepo(st.Config), Part: part, Parts: incParts}, nil); err != nil {
		logf("  failed: %v", err)
		bad = append(bad, err.Error())
	}
	try := in.Try || time.Since(time.Unix(p.TriedAt, 0)) > incTryEvery
	if try {
		for i := range b.Items {
			it := &b.Items[i]
			if it.Snap == "" {
				continue
			}
			name := it.Domain
			if it.Kind == "db" || it.Kind == "rdb" || it.Kind == "sdb" {
				name = it.DB
			}
			logf("restoring aside: %s %s", it.Kind, name)
			_, linked := linkedKind(it.Kind)
			var res agent.IncTryResult
			if err := s.agent.CallTimeout(ctx, 6*time.Hour, "backup.inc_try", agent.IncTryParams{BackupFileParams: fileParams(b, it, st.Config), Files: it.Files, Full: it.Full, Engine: it.Engine, Foreign: linked}, &res); err != nil {
				logf("  failed: %v", err)
				bad = append(bad, name+": "+err.Error())
				continue
			}
			switch {
			case it.Kind == "rdir":
				logf("  %d files, read whole", res.Files)
			case it.Kind == "rdb" || it.Kind == "sdb":
				logf("  read whole, not loaded: it is another server's")
			case res.ReadOnly:
				logf("  %d tables, read only: too little free space to load them", res.Tables)
			case it.Kind == "db":
				logf("  %d tables", res.Tables)
			default:
				logf("  %d files", res.Files)
			}
		}
	}
	if ctx.Err() != nil {
		return ctx.Err() // stopped: nothing was found out
	}
	msg := strings.Join(bad, "\n")
	tried := p.TriedAt
	if try && msg == "" {
		tried = time.Now().Unix()
	}
	if _, err := s.db.Exec(`UPDATE backup_plans SET checked_at = unixepoch(), check_part = ?, tried_at = ?, check_error = ? WHERE id = ? AND gen = ?`,
		part, tried, clip(msg, 2000), p.ID, p.gen); err != nil {
		return err
	}
	if msg == "" {
		logf("done")
		return nil
	}
	s.notify(notice{Cat: "backups", Admins: true, Text: func(l string) string {
		return "🔴 <b>" + esc(tr(l, "backup.check", p.Name)) + "</b>\n" + esc(clip(msg, 600))
	}})
	return fmt.Errorf("%d problems found: %s", len(bad), bad[0])
}
