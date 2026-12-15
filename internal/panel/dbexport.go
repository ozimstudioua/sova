package panel

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"time"

	"sova/internal/agent"
)

// handleDBExport sends a database as a gzipped SQL dump. ?check=1 only tells
// whether it can be made now: a browser shows nothing of a refused download.
func (s *Server) handleDBExport(w http.ResponseWriter, r *http.Request) {
	d, _, ok := s.dbShared(w, r)
	if !ok {
		return
	}
	if s.importingDBs()[d.ID] {
		apiError(w, 409, "db_importing")
		return
	}
	// One at a time of each database: a dump reads all of it.
	if _, busy := s.exporting.LoadOrStore(d.ID, true); busy {
		apiError(w, 409, "db_exporting")
		return
	}
	defer s.exporting.Delete(d.ID)
	if r.URL.Query().Get("check") == "1" {
		st := s.dbStatus(r.Context())
		if d.Engine == "mysql" && !st.MySQL.Active || d.Engine == "pgsql" && !st.PgSQL.Active {
			apiError(w, 409, "engine_stopped")
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	u := userFrom(r)
	target := d.Engine + ":" + d.Name
	rc, err := s.agent.Download(r.Context(), "db.export", agent.DBExportParams{Engine: d.Engine, Name: d.Name}, nil)
	if err != nil {
		s.audit(r, u, "db.export", target, false, err.Error())
		apiError(w, 500, "agent_error", err.Error())
		return
	}
	defer rc.Close()
	// However long it takes, as long as it moves.
	ctl := http.NewResponseController(w)
	_ = ctl.SetReadDeadline(time.Time{})
	h := w.Header()
	h.Set("Content-Type", "application/gzip")
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": d.Name + "-" + time.Now().Format("20060102-1504") + ".sql.gz"}))
	h.Set("Cache-Control", "no-store")
	// The headers go at once: a client that got nothing before the connection
	// broke would quietly ask again.
	_ = ctl.Flush()
	in, buf := &agent.FrameReader{R: rc}, make([]byte, 256<<10)
	for {
		n, rerr := in.Read(buf)
		if n > 0 {
			_ = ctl.SetWriteDeadline(time.Now().Add(15 * time.Minute))
			if _, err := w.Write(buf[:n]); err != nil {
				s.audit(r, u, "db.export", target, false, "broken off")
				return
			}
		}
		if errors.Is(rerr, io.EOF) {
			s.audit(r, u, "db.export", target, true, "")
			return
		}
		if rerr != nil {
			s.audit(r, u, "db.export", target, false, rerr.Error())
			// Breaking the connection is the only way left to tell the
			// browser that the file is not whole.
			panic(http.ErrAbortHandler)
		}
	}
}

// dbSizes asks the engines that work for the sizes of their databases; one
// that did not answer is not in the result.
func (s *Server) dbSizes(ctx context.Context, st agent.DBStatus) map[string]map[string]int64 {
	sizes := map[string]map[string]int64{}
	for _, e := range []string{"mysql", "pgsql"} {
		if engineInstalled(st, e) {
			m := map[string]int64{}
			if s.agent.CallTimeout(ctx, 30*time.Second, "db.sizes", agent.DBSizesParams{Engine: e}, &m) == nil {
				sizes[e] = m
			}
		}
	}
	return sizes
}

// measureDBs updates disk_bytes of every database. The sizes last known stay
// while an engine does not answer; one without tables has none.
func (s *Server) measureDBs(ctx context.Context) {
	var n int
	if s.db.QueryRow(`SELECT COUNT(*) FROM databases`).Scan(&n) != nil || n == 0 {
		return
	}
	sizes := s.dbSizes(ctx, s.dbStatus(ctx))
	type row struct {
		id, was      int64
		engine, name string
	}
	rows, err := s.db.Query(`SELECT id, disk_bytes, engine, name FROM databases`)
	if err != nil {
		return
	}
	var list []row
	for rows.Next() {
		var x row
		if rows.Scan(&x.id, &x.was, &x.engine, &x.name) == nil {
			list = append(list, x)
		}
	}
	rows.Close()
	for _, x := range list {
		if m, ok := sizes[x.engine]; ok && m[x.name] != x.was {
			_, _ = s.db.Exec(`UPDATE databases SET disk_bytes = ? WHERE id = ?`, m[x.name], x.id)
		}
	}
}
