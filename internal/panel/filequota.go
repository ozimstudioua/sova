package panel

import (
	"context"
	"net/http"
	"time"

	"sova/internal/agent"
)

// fileSlackMax caps what an operation of unknown size leaves to other writes.
const fileSlackMax = 32 << 20

// fileSlack is the part of room an operation of unknown size leaves free.
func fileSlack(room int64) int64 { return min(room/8, fileSlackMax) }

// reserveFileSpace shares the plan's remaining space across concurrent writes
// by the client and their guests. An unknown size (copy, zip, extract) gets
// the remaining budget less fileSlack, enforced while writing in fsop.
func (s *Server) reserveFileSpace(w http.ResponseWriter, f fileScope, size int64) (int64, func(bool), bool) {
	u := f.payer
	if u.IsAdmin() {
		return 0, func(bool) {}, true
	}
	s.fileSpaceMu.Lock()
	room, err := s.planRoom(u)
	if err == nil && room == 0 {
		s.fileSpaceMu.Unlock()
		return 0, func(bool) {}, true
	}
	// planRoom clamps an exhausted plan to one byte for DB imports.
	full := room == 1 && s.overDisk(u)
	room -= s.fileReserved[u.ID]
	if err != nil || room <= 0 || size > room || full {
		s.fileSpaceMu.Unlock()
		apiError(w, 403, "plan_limit", "disk")
		return 0, nil, false
	}
	held := size
	if size < 0 {
		// The rest of the budget, less a margin: while an archive unpacks
		// for minutes, the client still saves files and uploads small ones.
		held = room - fileSlack(room)
	}
	if s.fileReserved == nil {
		s.fileReserved = make(map[int64]int64)
	}
	s.fileReserved[u.ID] += held
	s.fileSpaceMu.Unlock()
	return held, func(success bool) {
		// A failed multi-file operation may already have written some files.
		// Reconcile it before releasing the reservation. For single-file writes
		// conservatively count the new bytes until the regular disk scan.
		charge := held
		if size < 0 {
			var usage agent.DiskUsage
			p := agent.DiskUsageParams{Owners: []string{f.owner}}
			if err := s.agent.CallTimeout(context.Background(), 30*time.Second, "disk.usage", p, &usage); err == nil {
				if n, ok := usage.Owners[f.owner]; ok {
					_, err = s.db.Exec("UPDATE sysusers SET disk_bytes=? WHERE name=? AND panel_user_id=?", n, f.owner, u.ID)
					if err == nil {
						charge = 0
					}
				}
			}
		}
		s.fileSpaceMu.Lock()
		defer s.fileSpaceMu.Unlock()
		if charge > 0 && (success || size < 0) {
			if _, err := s.db.Exec("UPDATE sysusers SET disk_bytes=disk_bytes+? WHERE name=? AND panel_user_id=?", charge, f.owner, u.ID); err != nil {
				s.log.Warn("file space accounting", "err", err)
			}
		}
		s.fileReserved[u.ID] -= held
		if s.fileReserved[u.ID] == 0 {
			delete(s.fileReserved, u.ID)
		}
	}, true
}
