package panel

import (
	"net/http"
	"time"

	"sova/internal/agent"
)

var doctorSlots = make(chan struct{}, 2)

func (s *Server) handleDBDoctor(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	if !s.moduleAllowed(u, "dbdoctor") {
		apiError(w, 403, "forbidden")
		return
	}
	d, ok := s.dbFor(w, r)
	if !ok {
		return
	}
	if s.importingDBs()[d.ID] {
		apiError(w, 409, "db_importing")
		return
	}
	select {
	case doctorSlots <- struct{}{}:
		defer func() { <-doctorSlots }()
	default:
		apiError(w, 409, "doctor_busy")
		return
	}
	var sample agent.DoctorSample
	if err := s.agent.CallTimeout(r.Context(), 15*time.Second, "db.doctor", agent.DoctorParams{Engine: d.Engine, Name: d.Name, Admin: u.IsAdmin()}, &sample); err != nil {
		apiError(w, 502, "doctor_failed")
		return
	}
	// Include only active databases managed by the panel. Aggregate by the
	// linked site, never guess from similar names or shared database users.
	sites := map[string]int{}
	if u.IsAdmin() && len(sample.Load) > 0 {
		rows, err := s.db.QueryContext(r.Context(), "SELECT d.name,s.domain FROM databases d JOIN sites s ON d.site_id=s.id WHERE d.trashed=0 AND d.engine=?", d.Engine)
		if err == nil {
			for rows.Next() {
				var name, domain string
				if rows.Scan(&name, &domain) == nil && sample.Load[name] > 0 {
					sites[domain] += sample.Load[name]
				}
			}
			rows.Close()
		}
	}
	result, err := s.moduleReport(r.Context(), u, "dbdoctor", "/report", map[string]any{
		"rows": sample.Rows, "history": sample.History, "engine": d.Engine, "sites": sites, "server": sample.Server, "slow": sample.Slow,
	})
	if err != nil {
		apiError(w, 502, "module_down")
		return
	}
	current, ok := s.dbFor(w, r)
	if !ok {
		return
	}
	if d.Gen != current.Gen || d.Name != current.Name || d.Engine != current.Engine {
		apiError(w, 404, "not_found")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, result)
}

// handleDBDoctorTune turns on what DB Doctor needs on the engine, or sizes
// its buffer. Administrators only: it changes the whole database server.
func (s *Server) handleDBDoctorTune(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	if !s.moduleAllowed(u, "dbdoctor") || !u.IsAdmin() {
		apiError(w, 403, "forbidden")
		return
	}
	d, ok := s.dbFor(w, r)
	if !ok {
		return
	}
	var in struct {
		Action  string
		Value   int64
		Restart bool
	}
	if !readJSON(w, r, &in) {
		return
	}
	switch in.Action {
	case "history", "slowlog", "buffer", "restart":
	default:
		apiError(w, 400, "bad_request")
		return
	}
	p := agent.DoctorTuneParams{Engine: d.Engine, Name: d.Name, Action: in.Action, Value: in.Value, Restart: in.Restart}
	err := s.agent.CallTimeout(r.Context(), 7*time.Minute, "db.doctor.tune", p, nil)
	detail := in.Action
	if in.Restart {
		detail += " restart"
	}
	s.audit(r, u, "db.doctor.tune", d.Engine+":"+d.Name, err == nil, detail)
	if err != nil {
		apiError(w, 502, "doctor_tune_failed", err.Error())
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}
