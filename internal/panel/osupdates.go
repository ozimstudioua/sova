package panel

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"time"

	"sova/internal/agent"
)

// System package updates. The list is checked every six hours (apt-get
// update is slow and loads the mirrors) and kept in the settings, so the
// overview and the notifications can use it without asking apt.

const osUpdatesKey = "os_updates"

var pkgNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.+-]{0,99}$`)

func (s *Server) osUpdates() (agent.OSUpdates, bool) {
	var u agent.OSUpdates
	ok := s.getSetting(osUpdatesKey, &u) && u.CheckedAt > 0
	return u, ok
}

func (s *Server) refreshOSUpdates(ctx context.Context, apt bool) (agent.OSUpdates, error) {
	var u agent.OSUpdates
	err := s.agent.CallTimeout(ctx, 12*time.Minute, "os.updates", map[string]bool{"refresh": apt}, &u)
	if err == nil {
		_ = s.setSetting(osUpdatesKey, u)
	}
	return u, err
}

func (s *Server) osUpdateChecker(ctx context.Context) {
	t := time.NewTimer(3 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		t.Reset(30 * time.Minute)
		if u, ok := s.osUpdates(); ok && time.Since(time.Unix(u.CheckedAt, 0)) < 6*time.Hour {
			continue
		}
		if _, err := s.refreshOSUpdates(ctx, true); err != nil {
			s.log.Warn("checking system updates", "err", err)
		}
	}
}

func (s *Server) handleOSUpdates(w http.ResponseWriter, r *http.Request) {
	u, ok := s.osUpdates()
	if !ok || r.URL.Query().Get("refresh") == "1" {
		var err error
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(13 * time.Minute))
		if u, err = s.refreshOSUpdates(r.Context(), true); err != nil {
			apiError(w, 502, agentCode(err), err.Error())
			return
		}
	}
	var running int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM tasks WHERE kind = 'os.upgrade' AND status IN ('queued', 'running')`).Scan(&running)
	out := map[string]any{"updates": u, "running": running > 0}
	if running == 0 && len(u.Packages) > 0 {
		if f := s.osUpgradeFailure(); f != nil {
			out["failed"] = f
		}
	}
	writeJSON(w, 200, out)
}

type osUpgradeFailure struct {
	At    int64    `json:"at"`
	Error string   `json:"error"`
	Hosts []string `json:"hosts"` // package mirrors that did not answer
}

// osUpgradeFailure is why the last upgrade failed, or nil when it did not.
func (s *Server) osUpgradeFailure() *osUpgradeFailure {
	var status string
	var f osUpgradeFailure
	err := s.db.QueryRow(`SELECT status, error, COALESCE(finished_at, created_at) FROM tasks WHERE kind = 'os.upgrade' ORDER BY id DESC LIMIT 1`).Scan(&status, &f.Error, &f.At)
	if err != nil || status != "failed" {
		return nil
	}
	f.Hosts = deadMirrors(f.Error)
	return &f
}

var (
	// "E: Failed to fetch http://host/path  Unable to connect to host:http:"
	aptFetchRe = regexp.MustCompile(`Failed to fetch https?://([a-zA-Z0-9.-]+)\S*\s+(.*)`)
	aptDeadRe  = regexp.MustCompile(`(?i)connect|resolv|timed out|unreachable`)
)

// deadMirrors are the hosts apt could not reach. One that answered, if only
// with "404 Not Found", is not among them.
func deadMirrors(out string) []string {
	hosts := []string{}
	for _, m := range aptFetchRe.FindAllStringSubmatch(out, -1) {
		if aptDeadRe.MatchString(m[2]) && !slices.Contains(hosts, m[1]) {
			hosts = append(hosts, m[1])
		}
	}
	return hosts
}

func (s *Server) handleOSUpgrade(w http.ResponseWriter, r *http.Request) {
	var p agent.OSUpgradeParams
	if !readJSON(w, r, &p) {
		return
	}
	for _, n := range p.Packages {
		if !pkgNameRe.MatchString(n) {
			apiError(w, 400, "bad_request")
			return
		}
	}
	u := userFrom(r)
	id, err := s.enqueue("os.upgrade", nil, u, "system", p)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	what := "all"
	if p.SecurityOnly {
		what = "security"
	}
	s.audit(r, u, "os.upgrade", what, true, "")
	writeJSON(w, 202, map[string]int64{"task": id})
}

func (s *Server) handleOSAuto(w http.ResponseWriter, r *http.Request) {
	var p agent.OSAutoParams
	if !readJSON(w, r, &p) {
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(23 * time.Minute))
	err := s.agent.CallTimeout(r.Context(), 10*time.Minute, "os.auto", p, nil)
	s.audit(r, userFrom(r), "os.auto", map[bool]string{true: "on", false: "off"}[p.On], err == nil, errString(err))
	if err != nil {
		apiError(w, 502, agentCode(err), err.Error())
		return
	}
	u, err := s.refreshOSUpdates(r.Context(), false)
	if err != nil {
		apiError(w, 502, agentCode(err), err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"updates": u})
}

func (s *Server) taskOSUpgrade(ctx context.Context, params string, logf func(string, ...any)) error {
	var p agent.OSUpgradeParams
	if err := json.Unmarshal([]byte(params), &p); err != nil {
		return err
	}
	logf("installing system updates")
	var res struct {
		Upgraded       []string `json:"upgraded"`
		RebootRequired bool     `json:"reboot_required"`
	}
	err := s.agent.CallTimeout(ctx, 45*time.Minute, "os.upgrade", p, &res)
	for _, n := range res.Upgraded {
		logf("upgraded %s", n)
	}
	if res.RebootRequired {
		logf("a reboot is needed to finish (kernel or system libraries)")
	}
	_, _ = s.refreshOSUpdates(ctx, false)
	s.invalidateStack()
	return err
}
