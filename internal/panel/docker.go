package panel

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"sova/internal/agent"
)

// The panel's side of SOVA Docker. Only administrators with the module get
// here; the agent checks what a compose file asks for. Secrets of an app go
// straight to the agent and never into a task's parameters.

type dockerTask struct {
	Name string `json:"name"`
	ID   string `json:"id,omitempty"` // of a copy
	Copy bool   `json:"copy,omitempty"`
	Act  string `json:"act,omitempty"`
}

// docker wraps a handler: administrators only (the route), module in place.
func (s *Server) docker(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.moduleAllowed(userFrom(r), "docker") {
			apiError(w, 403, "forbidden")
			return
		}
		h(w, r)
	}
}

// askDocker is a quick question to the agent; false when it has been answered
// with an error.
func (s *Server) askDocker(w http.ResponseWriter, r *http.Request, action string, p, out any) bool {
	if err := s.agent.CallTimeout(r.Context(), 3*time.Minute, "docker."+action, p, out); err != nil {
		apiError(w, 502, "agent_error", err.Error())
		return false
	}
	return true
}

type dockerSite struct {
	ID     int64  `json:"id"`
	Domain string `json:"domain"`
	Status string `json:"status"`
	HTTPS  bool   `json:"https"`
	Cert   string `json:"cert"` // the certificate's status, "" for none
}

type dockerLast struct {
	Kind   string `json:"kind"`
	Status string `json:"status"`
	Error  string `json:"error"`
	At     int64  `json:"at"`
}

func (s *Server) handleDocker(w http.ResponseWriter, r *http.Request) {
	var st agent.DockerStatus
	if !s.askDocker(w, r, "status", nil, &st) {
		return
	}
	sites := map[int]dockerSite{}
	rows, err := s.db.Query(`SELECT s.id, s.domain, s.status, s.proxy_port, COALESCE(c.status, ''), COALESCE(c.not_after, 0) > unixepoch()
		FROM sites s LEFT JOIN certificates c ON c.site_id = s.id WHERE s.mode = 'proxy' AND s.status <> 'deleting' ORDER BY s.id DESC`)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	defer rows.Close()
	for rows.Next() {
		var x dockerSite
		var port int
		if err := rows.Scan(&x.ID, &x.Domain, &x.Status, &port, &x.Cert, &x.HTTPS); err != nil {
			apiError(w, 500, "internal")
			return
		}
		sites[port] = x
	}
	tasks := map[string]dockerLast{} // by app; "" for Docker itself
	for _, name := range append([]string{""}, appNames(st)...) {
		var t dockerLast
		if s.db.QueryRow(`SELECT kind, status, error, COALESCE(finished_at, started_at, created_at) FROM tasks
			WHERE kind LIKE 'docker.%' AND target = ? ORDER BY id DESC LIMIT 1`, dockerTarget(name)).Scan(&t.Kind, &t.Status, &t.Error, &t.At) == nil {
			tasks[name] = t
		}
	}
	writeJSON(w, 200, map[string]any{"docker": st, "sites": sites, "tasks": tasks})
}

func appNames(st agent.DockerStatus) []string {
	var out []string
	for _, a := range st.Apps {
		out = append(out, a.Name)
	}
	return out
}

func dockerTarget(name string) string {
	if name == "" {
		return "Docker"
	}
	return name
}

func (s *Server) dockerWorking(name string) bool {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM tasks WHERE kind LIKE 'docker.%' AND target = ? AND status IN ('queued', 'running')`, dockerTarget(name)).Scan(&n)
	return err != nil || n > 0
}

// queueDocker puts work on an app in the queue, one at a time for each.
func (s *Server) queueDocker(w http.ResponseWriter, r *http.Request, kind string, t dockerTask, more map[string]any) {
	if s.dockerWorking(t.Name) {
		apiError(w, 409, "docker_busy")
		return
	}
	u := userFrom(r)
	id, err := s.enqueue(kind, nil, u, dockerTarget(t.Name), t)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, u, kind, dockerTarget(t.Name), true, strings.TrimSpace(t.Act+" "+t.ID))
	if more == nil {
		more = map[string]any{}
	}
	more["task_id"] = id
	writeJSON(w, 202, more)
}

func (s *Server) handleDockerInstall(w http.ResponseWriter, r *http.Request) {
	s.queueDocker(w, r, "docker.install", dockerTask{}, nil)
}

// sitePorts are the ports that proxy sites lead to, and those of them where
// the site is a client's.
func (s *Server) sitePorts() (all, clients []int, err error) {
	rows, err := s.db.Query(`SELECT s.proxy_port, COALESCE(u.role, '') = 'user' FROM sites s JOIN sysusers o ON o.id = s.sysuser_id
		LEFT JOIN users u ON u.id = o.panel_user_id WHERE s.mode = 'proxy'`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var n int
		var client bool
		if err := rows.Scan(&n, &client); err != nil {
			return nil, nil, err
		}
		all = append(all, n)
		if client {
			clients = append(clients, n)
		}
	}
	return all, clients, rows.Err()
}

// handleDockerSave adds an app (POST) or changes one (PUT).
func (s *Server) handleDockerSave(w http.ResponseWriter, r *http.Request) {
	var p agent.DockerSaveParams
	if !readJSON(w, r, &p) {
		return
	}
	p.New = r.Method == http.MethodPost
	if !p.New {
		p.Name = r.PathValue("name")
	}
	if !agent.ValidDockerApp(p.Name) {
		apiError(w, 400, "docker_invalid", "name")
		return
	}
	if s.dockerWorking(p.Name) {
		apiError(w, 409, "docker_busy")
		return
	}
	var err error
	if p.Taken, p.Clients, err = s.sitePorts(); err != nil {
		apiError(w, 500, "internal")
		return
	}
	var res agent.DockerSaved
	if !s.askDocker(w, r, "save", p, &res) {
		return
	}
	if res.Problem != nil {
		writeJSON(w, 400, map[string]any{"error": "docker_invalid", "message": res.Problem.Code + "|" + res.Problem.Service + "|" + res.Problem.Value})
		return
	}
	act := "change"
	if p.New {
		act = "new"
	}
	s.queueDocker(w, r, "docker.deploy", dockerTask{Name: p.Name, Act: act}, map[string]any{"ports": res.Ports, "port": res.Port})
}

func (s *Server) handleDockerApp(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !agent.ValidDockerApp(name) {
		apiError(w, 404, "not_found")
		return
	}
	var x agent.DockerAppFile
	if s.askDocker(w, r, "app", agent.DockerNameParams{Name: name}, &x) {
		writeJSON(w, 200, x)
	}
}

func (s *Server) handleDockerAppAction(w http.ResponseWriter, r *http.Request) {
	t := dockerTask{Name: r.PathValue("name")}
	act := r.PathValue("action")
	if !agent.ValidDockerApp(t.Name) {
		apiError(w, 404, "not_found")
		return
	}
	switch act {
	case "start", "stop", "restart":
		t.Act = act
		s.queueDocker(w, r, "docker.action", t, nil)
	case "deploy", "update", "copy":
		s.queueDocker(w, r, "docker."+act, t, nil)
	case "restore":
		var in struct {
			ID string `json:"id"`
		}
		if readJSON(w, r, &in) {
			t.ID = in.ID
			s.queueDocker(w, r, "docker.restore", t, nil)
		}
	default:
		apiError(w, 404, "not_found")
	}
}

func (s *Server) handleDockerRemove(w http.ResponseWriter, r *http.Request) {
	t := dockerTask{Name: r.PathValue("name"), Copy: r.URL.Query().Get("copy") != "0"}
	if !agent.ValidDockerApp(t.Name) {
		apiError(w, 404, "not_found")
		return
	}
	s.queueDocker(w, r, "docker.remove", t, nil)
}

func (s *Server) handleDockerCopyDrop(w http.ResponseWriter, r *http.Request) {
	p := agent.DockerCopyParams{Name: r.PathValue("name"), ID: r.PathValue("id")}
	if s.dockerWorking(p.Name) {
		apiError(w, 409, "docker_busy")
		return
	}
	if s.askDocker(w, r, "copy_drop", p, nil) {
		s.audit(r, userFrom(r), "docker.copy_drop", p.Name, true, p.ID)
		writeJSON(w, 200, map[string]bool{"ok": true})
	}
}

func (s *Server) handleDockerStats(w http.ResponseWriter, r *http.Request) {
	var out []agent.DockerUse
	if s.askDocker(w, r, "stats", nil, &out) {
		writeJSON(w, 200, out)
	}
}

func (s *Server) handleDockerLogs(w http.ResponseWriter, r *http.Request) {
	lines, _ := strconv.Atoi(r.URL.Query().Get("lines"))
	var text string
	if s.askDocker(w, r, "logs", agent.DockerLogParams{ID: r.PathValue("id"), Lines: min(max(lines, 50), 2000)}, &text) {
		writeJSON(w, 200, map[string]string{"log": text})
	}
}

// handleDockerContainer acts on one container at once, without a task.
func (s *Server) handleDockerContainer(w http.ResponseWriter, r *http.Request) {
	p := agent.DockerActionParams{ID: r.PathValue("id"), Action: r.PathValue("action")}
	if !slices.Contains([]string{"start", "stop", "restart", "remove"}, p.Action) {
		apiError(w, 404, "not_found")
		return
	}
	if s.askDocker(w, r, "action", p, nil) {
		s.audit(r, userFrom(r), "docker.container", p.ID[:min(12, len(p.ID))], true, p.Action)
		writeJSON(w, 200, map[string]bool{"ok": true})
	}
}

func (s *Server) handleDockerThings(w http.ResponseWriter, r *http.Request) {
	var out agent.DockerThings
	if s.askDocker(w, r, "things", nil, &out) {
		writeJSON(w, 200, out)
	}
}

func (s *Server) handleDockerDrop(w http.ResponseWriter, r *http.Request) {
	var p agent.DockerDropParams
	if !readJSON(w, r, &p) {
		return
	}
	if s.askDocker(w, r, "drop", p, nil) {
		s.audit(r, userFrom(r), "docker.drop", p.ID, true, p.Kind)
		writeJSON(w, 200, map[string]bool{"ok": true})
	}
}

func (s *Server) taskDocker(ctx context.Context, kind, params string, logf func(string, ...any)) error {
	var t dockerTask
	if err := json.Unmarshal([]byte(params), &t); err != nil {
		return err
	}
	var p any
	limit := time.Hour
	action := strings.TrimPrefix(kind, "docker.")
	switch action {
	case "install":
		logf("installing Docker")
	case "action":
		p = agent.DockerActionParams{Name: t.Name, Action: t.Act}
	case "deploy":
		p = agent.DockerNameParams{Name: t.Name}
	case "copy", "update":
		p, limit = agent.DockerNameParams{Name: t.Name}, 12*time.Hour
	case "restore":
		_, clients, err := s.sitePorts()
		if err != nil {
			return err
		}
		p, limit = agent.DockerCopyParams{Name: t.Name, ID: t.ID, Clients: clients}, 12*time.Hour
	case "remove":
		p, limit = agent.DockerRemoveParams{Name: t.Name, Copy: t.Copy}, 12*time.Hour
	}
	var res agent.DockerSteps
	if err := s.agent.CallTimeout(ctx, limit, kind, p, &res); err != nil {
		return err
	}
	for _, l := range res.Steps {
		logf("%s", l)
	}
	return nil
}

// dockerPort reports whether a port of the server leads to a container. Only
// an administrator may put a site on one.
func (s *Server) dockerPort(ctx context.Context, port int) (bool, error) {
	var ports []int
	err := s.agent.CallTimeout(ctx, time.Minute, "docker.ports", nil, &ports)
	return slices.Contains(ports, port), err
}
