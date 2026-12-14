package panel

import (
	"context"
	"database/sql"
	"net/http"
	"time"

	"sova/internal/agent"
)

// webpWake asks for a round of WebP copies now and not within the hour.
var webpWake = make(chan struct{}, 1)

func (s *Server) wakeWebP() {
	select {
	case webpWake <- struct{}{}:
	default:
	}
}

// webpJob is the site whose images are being converted now.
type webpJob struct {
	site  int64
	since time.Time
}

type webpState struct {
	Files   int    `json:"files"`
	Saved   int64  `json:"saved"`
	Waiting int    `json:"waiting"`
	Error   string `json:"error"` // "missing": the WebP add-on is not installed
	At      int64  `json:"at"`    // 0 before the first run
}

func (s *Server) webpState(x *Site) webpState {
	var w webpState
	_ = s.db.QueryRow("SELECT files,saved,waiting,error,at FROM site_webp WHERE site_id=?", x.ID).Scan(&w.Files, &w.Saved, &w.Waiting, &w.Error, &w.At)
	return w
}

// handleWebPNow: new images now, without waiting for the hourly round.
func (s *Server) handleWebPNow(w http.ResponseWriter, r *http.Request) {
	x := s.speedSite(w, r)
	if x == nil {
		return
	}
	if !x.SpeedWebP {
		apiError(w, 400, "bad_request")
		return
	}
	s.wakeWebP()
	writeJSON(w, 202, map[string]bool{"queued": true})
}

// handleWebPList shows which images have a lighter copy. The address of an
// image stays the same: there is no other link to the copy.
func (s *Server) handleWebPList(w http.ResponseWriter, r *http.Request) {
	x := s.speedSite(w, r)
	if x == nil {
		return
	}
	list := []agent.WebPCopy{}
	if x.SpeedWebP {
		if err := s.agent.CallTimeout(r.Context(), time.Minute, "site.webp_list", agent.WebPParams{ID: x.ID, User: x.Owner, DocRoot: x.DocRoot}, &list); err != nil {
			apiError(w, 502, "agent_error", err.Error())
			return
		}
	}
	writeJSON(w, 200, map[string]any{"list": list, "state": s.webpState(x)})
}

// webpLoop keeps the copies in step with the images once an hour.
func (s *Server) webpLoop(ctx context.Context) {
	t := time.NewTimer(6 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-webpWake:
		case <-t.C:
		}
		next := time.Hour
		if s.webpRound(ctx) {
			next = time.Minute
		}
		t.Reset(next)
	}
}

// webpRound goes over the sites once and reports whether images are left.
func (s *Server) webpRound(ctx context.Context) bool {
	type job struct {
		agent.WebPParams
		mode string
	}
	rows, err := s.db.Query(`SELECT s.id, u.name, s.doc_root, s.speed_webp = 0, s.mode FROM sites s JOIN sysusers u ON u.id = s.sysuser_id
		WHERE s.status != 'deleting' AND (s.speed_webp = 1 OR s.id IN (SELECT site_id FROM site_webp)) ORDER BY s.id`)
	if err != nil {
		return false
	}
	var jobs []job
	for rows.Next() {
		var j job
		if rows.Scan(&j.ID, &j.User, &j.DocRoot, &j.Remove, &j.mode) == nil {
			jobs = append(jobs, j)
		}
	}
	rows.Close()
	more := false
	for _, j := range jobs {
		if ctx.Err() != nil {
			return false
		}
		if j.mode != "static" && j.mode != "php_fpm" && j.mode != "apache" {
			continue
		}
		var res agent.WebPResult
		s.webpNow.Store(&webpJob{site: j.ID, since: time.Now()})
		err := s.agent.CallTimeout(ctx, 45*time.Minute, "site.webp", j.WebPParams, &res)
		s.webpNow.Store(nil)
		if j.Remove {
			if err == nil {
				_, _ = s.db.Exec("DELETE FROM site_webp WHERE site_id=?", j.ID)
			}
			continue
		}
		text := ""
		if err != nil {
			text = err.Error()
			s.log.Warn("WebP copies", "site", j.ID, "err", err)
		} else if res.Missing {
			text = "missing"
		}
		more = more || res.Waiting > 0
		_, _ = s.db.Exec(`INSERT INTO site_webp(site_id,files,saved,waiting,error,at) SELECT id,@f,@s,@w,@e,unixepoch() FROM sites WHERE id=@id
			ON CONFLICT(site_id) DO UPDATE SET files=excluded.files,saved=excluded.saved,waiting=excluded.waiting,error=excluded.error,at=excluded.at`,
			sql.Named("f", res.Files), sql.Named("s", res.Saved), sql.Named("w", res.Waiting), sql.Named("e", text), sql.Named("id", j.ID))
	}
	return more
}
