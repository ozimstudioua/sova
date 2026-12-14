package panel

import (
	"context"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"sova/internal/agent"
	"sova/internal/buildinfo"
	"sova/internal/update"
)

// Panel updates (administrators only): check GitHub releases, install one
// through the agent, optionally install new releases by themselves at night.

type UpdateSettings struct {
	Auto bool `json:"auto"`
	// Modules: update them at night too. Not chosen yet means as the panel.
	Modules *bool `json:"modules"`
}

func (st UpdateSettings) modules() bool {
	if st.Modules == nil {
		return st.Auto
	}
	return *st.Modules
}

var updCache struct {
	sync.Mutex
	latest  string
	err     string
	checked time.Time
}

func updateRepo() string {
	if r := os.Getenv("SOVA_REPO"); r != "" {
		return r
	}
	return buildinfo.Repo
}

// latestRelease returns the newest version, asking GitHub at most once per maxAge.
func latestRelease(ctx context.Context, maxAge time.Duration) (string, string, time.Time) {
	updCache.Lock()
	defer updCache.Unlock()
	if time.Since(updCache.checked) > maxAge {
		v, err := update.Latest(ctx, updateRepo())
		updCache.checked = time.Now()
		updCache.err = ""
		if err != nil {
			updCache.err = err.Error()
		} else {
			updCache.latest = v
		}
	}
	return updCache.latest, updCache.err, updCache.checked
}

// availableUpdate is the newer release already known, without asking GitHub.
func availableUpdate() string {
	updCache.Lock()
	defer updCache.Unlock()
	if update.Newer(updCache.latest, buildinfo.Version) {
		return updCache.latest
	}
	return ""
}

func (s *Server) updateSettings() UpdateSettings {
	var st UpdateSettings
	s.getSetting("update", &st)
	return st
}

func (s *Server) busyTasks() int {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM tasks WHERE status IN ('queued', 'running')`).Scan(&n)
	return n
}

func (s *Server) handleUpdate(w http.ResponseWriter, r *http.Request) {
	maxAge := time.Hour
	if r.URL.Query().Get("refresh") == "1" {
		maxAge = 0
	}
	latest, cerr, checked := latestRelease(r.Context(), maxAge)
	var st agent.UpdateStatus
	_ = s.agent.Call(r.Context(), "update.status", nil, &st)
	writeJSON(w, 200, map[string]any{
		"current":    buildinfo.Version,
		"latest":     latest,
		"available":  update.Newer(latest, buildinfo.Version),
		"check_err":  cerr,
		"checked_at": checked.Unix(),
		"repo":       updateRepo(),
		"settings":   s.updateSettings(),
		"status":     st,
		"busy_tasks": s.busyTasks(),
	})
}

func (s *Server) handleUpdateStart(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	latest, cerr, _ := latestRelease(r.Context(), 0)
	// A failed fresh check keeps the old number: never install from that.
	if latest == "" || cerr != "" {
		apiError(w, 502, "update_check_failed", cerr)
		return
	}
	if !update.Newer(latest, buildinfo.Version) {
		apiError(w, 409, "update_none")
		return
	}
	err := s.agent.Call(r.Context(), "update.start", agent.UpdateStartParams{Version: latest}, nil)
	s.audit(r, u, "panel.update", latest, err == nil, buildinfo.Version+" → "+latest)
	if err != nil {
		apiError(w, 502, "agent_error", err.Error())
		return
	}
	writeJSON(w, 200, map[string]string{"version": latest})
}

func (s *Server) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Auto    *bool `json:"auto"` // left out: as it was
		Modules *bool `json:"modules"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	// From the first choice on the two no longer follow each other.
	st := s.updateSettings()
	modules := st.modules()
	st.Modules = &modules
	onOff := map[bool]string{true: "on", false: "off"}
	var note []string
	if in.Auto != nil {
		st.Auto = *in.Auto
		note = append(note, "auto "+onOff[st.Auto])
	}
	if in.Modules != nil {
		st.Modules = in.Modules
		note = append(note, "modules "+onOff[*in.Modules])
	}
	if err := s.setSetting("update", st); err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, userFrom(r), "panel.update_settings", "", true, strings.Join(note, ", "))
	writeJSON(w, 200, st)
}

// updater checks for releases every hour and, with automatic updates on,
// installs a new one between 03:00 and 06:00 server time when no task is running.
func (s *Server) updater(ctx context.Context) {
	t := time.NewTimer(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		t.Reset(time.Hour)
		latest, _, _ := latestRelease(ctx, 50*time.Minute)
		if !s.updateSettings().Auto || !update.ValidVersion(buildinfo.Version) || !update.Newer(latest, buildinfo.Version) {
			continue
		}
		if h := nowLocal().Hour(); h < 3 || h >= 6 || s.busyTasks() > 0 {
			continue
		}
		err := s.agent.Call(ctx, "update.start", agent.UpdateStartParams{Version: latest}, nil)
		errText := ""
		if err != nil {
			errText = ": " + err.Error()
		}
		_, _ = s.db.Exec(`INSERT INTO audit (login, ip, action, target, ok, details) VALUES ('system', '', 'panel.update', ?, ?, ?)`,
			latest, err == nil, "auto "+buildinfo.Version+" → "+latest+errText)
	}
}
