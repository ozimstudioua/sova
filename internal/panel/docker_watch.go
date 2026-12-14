package panel

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"sova/internal/agent"
)

// ---- is every app well ----

// An app that fails all the time is not seen failing all the time: between two
// restarts its container runs. It is ill once it has been seen so for a while,
// and well when it has not been seen so for longer. Once is not a while: an app
// seen failing one time and then well is no news.
const (
	dockerIllAfter  = 2 * time.Minute
	dockerWellAfter = 4 * time.Minute
)

type dockerIllness struct{ since, seen time.Time }

type dockerHealth struct {
	mu   sync.Mutex
	at   time.Time
	ill  map[string]dockerIllness
	why  map[string]string
	list []Issue
}

// look takes in what is wrong now and says what to report.
func (h *dockerHealth) look(sick []agent.DockerSick, now time.Time) []Issue {
	if h.ill == nil {
		h.ill, h.why = map[string]dockerIllness{}, map[string]string{}
	}
	for _, x := range sick {
		i := h.ill[x.Name]
		if i.since.IsZero() {
			i.since = now
		}
		i.seen = now
		h.ill[x.Name], h.why[x.Name] = i, x.Why
	}
	h.list = []Issue{}
	for name, i := range h.ill {
		if now.Sub(i.seen) >= dockerWellAfter {
			delete(h.ill, name)
			delete(h.why, name)
		} else if i.seen.Sub(i.since) >= dockerIllAfter {
			h.list = append(h.list, Issue{"critical", "docker_down", name, h.why[name]})
		}
	}
	return h.list
}

func (s *Server) dockerIssues(ctx context.Context) []Issue {
	if _, ok := installedModules()["docker"]; !ok {
		return nil
	}
	h := &s.dockerHealth
	h.mu.Lock()
	defer h.mu.Unlock()
	if time.Since(h.at) < 30*time.Second {
		return h.list
	}
	var sick []agent.DockerSick
	if err := s.agent.CallTimeout(ctx, 20*time.Second, "docker.sick", nil, &sick); err != nil {
		return h.list // not known: as it was
	}
	h.at = time.Now()
	return h.look(sick, h.at)
}

// ---- newer versions ----

// dockerLoop asks the registries once a day which apps have newer images, and
// forgets clients' apps of which nothing is left.
func (s *Server) dockerLoop(ctx context.Context) {
	t := time.NewTimer(7 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		t.Reset(time.Hour)
		if !s.moduleAllowed(&User{Role: "admin"}, "docker") {
			continue
		}
		s.tidyDockerApps(ctx)
		var last int64
		s.getSetting("docker_newer_at", &last)
		if time.Now().Unix()-last < 23*3600 {
			continue
		}
		var list []agent.DockerNewer
		if err := s.agent.CallTimeout(ctx, 30*time.Minute, "docker.newer", nil, &list); err != nil {
			continue // Docker does not run: in an hour again
		}
		_ = s.setSetting("docker_newer_at", time.Now().Unix())
		s.dockerNewer(list)
	}
}

// dockerNewer keeps what the registries said and tells of it, once for each
// new version.
func (s *Server) dockerNewer(list []agent.DockerNewer) {
	var all []string
	clients := map[int64][]string{}
	for _, x := range list {
		_, err := s.db.Exec(`INSERT INTO docker_newer (name, digest) VALUES (?, ?)
			ON CONFLICT (name) DO UPDATE SET told = told AND digest = excluded.digest, digest = excluded.digest`, x.Name, x.Digest)
		if err != nil || x.Digest == "" {
			continue
		}
		if res, err := s.db.Exec(`UPDATE docker_newer SET told = 1 WHERE name = ? AND told = 0`, x.Name); err != nil {
			continue
		} else if n, _ := res.RowsAffected(); n == 0 {
			continue
		}
		if id := s.dockerOwner(x.Name); id != 0 {
			clients[id] = append(clients[id], x.Name)
		} else {
			all = append(all, x.Name)
		}
	}
	tell := func(n notice, names []string) {
		n.Cat, n.Silent = "updates", true
		n.Text = func(l string) string { return "🆕 " + esc(tr(l, "docker.newer", strings.Join(names, ", "))) }
		s.notify(n)
	}
	if len(all) > 0 {
		tell(notice{Admins: true}, all)
	}
	for id, names := range clients {
		tell(notice{Users: []int64{id}}, names)
	}
}

func (s *Server) tidyDockerApps(ctx context.Context) {
	dockerClientMu.Lock()
	defer dockerClientMu.Unlock()
	var st agent.DockerStatus
	if s.agent.CallTimeout(ctx, 3*time.Minute, "docker.status", nil, &st) != nil {
		return
	}
	there := map[string]bool{}
	for _, n := range appNames(st) {
		there[n] = true
	}
	for _, table := range []string{"docker_apps", "docker_newer"} {
		names, _ := s.column(`SELECT name FROM ` + table)
		for _, n := range names {
			if !there[n] && !s.dockerWorking(n) {
				_, _ = s.db.Exec(`DELETE FROM `+table+` WHERE name = ?`, n)
			}
		}
	}
}

// ---- console and registries ----

func (s *Server) handleDockerExec(w http.ResponseWriter, r *http.Request) {
	var p agent.DockerExecParams
	if !readJSON(w, r, &p) {
		return
	}
	p.ID = r.PathValue("id")
	var res agent.DockerExecResult
	if s.askDocker(w, r, "exec", p, &res) {
		// The command itself may have a password in it.
		s.audit(r, userFrom(r), "docker.exec", p.ID[:min(12, len(p.ID))], true, "")
		writeJSON(w, 200, res)
	}
}

func (s *Server) handleDockerLogins(w http.ResponseWriter, r *http.Request) {
	out := []agent.DockerLogin{}
	if s.askDocker(w, r, "logins", nil, &out) {
		writeJSON(w, 200, out)
	}
}

// handleDockerLogin signs in to a registry, or out of it with no user.
func (s *Server) handleDockerLogin(w http.ResponseWriter, r *http.Request) {
	var p agent.DockerLogin
	if !readJSON(w, r, &p) {
		return
	}
	p.Registry = strings.ToLower(strings.Trim(strings.TrimPrefix(strings.TrimSpace(p.Registry), "https://"), "/"))
	if s.askDocker(w, r, "login", p, nil) {
		s.audit(r, userFrom(r), "docker.login", p.Registry, true, p.User)
		writeJSON(w, 200, map[string]bool{"ok": true})
	}
}
