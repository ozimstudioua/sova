package panel

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"

	"sova/internal/agent"
	"sova/internal/auth"
)

// Docker apps of clients. A client chooses from the module's catalogue and
// nothing more: the compose file, its limits and its secrets are put together
// here, and what the browser sends is a name and the app's few open settings.

// dockerCard is an app of the catalogue, as the module gives it.
type dockerCard struct {
	ID      string            `json:"id"`
	Memory  map[string]int    `json:"memory"` // MB, by service
	Env     map[string]string `json:"env"`    // open settings and their defaults
	Secret  []string          `json:"secret"`
	Hex     []string          `json:"hex"`    // secrets of 64 hexadecimal digits
	Login   []string          `json:"login"`  // a name, and the variable with the password
	Domain  bool              `json:"domain"` // cannot be installed without one
	Admin   bool              `json:"admin"`  // of no use without access to the server
	Compose []string          `json:"compose"`
}

// dockerCatalogue asks the module; tests give their own.
var dockerCatalogue = func(s *Server, ctx context.Context) ([]dockerCard, error) {
	b, err := s.moduleReport(ctx, nil, "docker", "/apps", nil)
	if err != nil {
		return nil, err
	}
	var list []dockerCard
	return list, json.Unmarshal(b, &list)
}

// dockerClientMu: a client's apps are counted and added to in one go.
var dockerClientMu sync.Mutex

// dockerPrefix sets the names of a client's apps apart from everybody else's.
func dockerPrefix(user int64) string { return fmt.Sprintf("u%d-", user) }

// dockerOwner is the client an app belongs to, 0 for the administrators'.
func (s *Server) dockerOwner(name string) int64 {
	var id int64
	_ = s.db.QueryRow(`SELECT user_id FROM docker_apps WHERE name = ? AND user_id IS NOT NULL`, name).Scan(&id)
	return id
}

// dockerOwners are the logins of clients by app.
func (s *Server) dockerOwners() map[string]string {
	out := map[string]string{}
	rows, err := s.db.Query(`SELECT d.name, u.login FROM docker_apps d JOIN users u ON u.id = d.user_id`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var name, login string
		if rows.Scan(&name, &login) == nil {
			out[name] = login
		}
	}
	return out
}

// dockerOf leaves in st what is the client's.
func (s *Server) dockerOf(u *User, st *agent.DockerStatus) {
	mine, _ := s.column(`SELECT name FROM docker_apps WHERE user_id = ?`, u.ID)
	st.Apps = slices.DeleteFunc(st.Apps, func(a agent.DockerAppInfo) bool { return !slices.Contains(mine, a.Name) })
	st.Containers = slices.DeleteFunc(st.Containers, func(c agent.DockerContainer) bool { return !slices.Contains(mine, c.App) })
	st.MemMB, st.DiskFreeMB, st.Version = 0, 0, "" // the server's own business
}

func hasContainer(st agent.DockerStatus, id string) bool {
	return slices.ContainsFunc(st.Containers, func(c agent.DockerContainer) bool { return c.ID == id })
}

// dockerMemory is what the apps in st may use together, in MB.
func dockerMemory(st agent.DockerStatus) int {
	sum := 0
	for _, a := range st.Apps {
		if !a.Removed {
			sum += agent.DockerMemory(a.Limits)
		}
	}
	return sum
}

// dockerRoom: may the client have an app of this name and this much memory?
// False when it has been answered with a refusal.
func (s *Server) dockerRoom(w http.ResponseWriter, r *http.Request, u *User, name string, memory int) bool {
	if s.overDisk(u) {
		limitError(w, errDiskFull)
		return false
	}
	plan, err := s.userPlanErr(u.ID)
	if err != nil || plan == nil {
		limitError(w, errLimitUnknown)
		return false
	}
	// A deleted app on its way back is not among the apps yet.
	var coming int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM tasks t JOIN docker_apps d ON d.name = t.target
		WHERE t.kind = 'docker.restore' AND t.status IN ('queued', 'running') AND d.user_id = ?`, u.ID).Scan(&coming); err != nil || coming > 0 {
		apiError(w, 409, "docker_busy")
		return false
	}
	var st agent.DockerStatus
	if !s.askDocker(w, r, "status", nil, &st) {
		return false
	}
	s.dockerOf(u, &st)
	// The app itself is replaced, not added.
	st.Apps = slices.DeleteFunc(st.Apps, func(a agent.DockerAppInfo) bool { return a.Name == name })
	have := 0
	for _, a := range st.Apps {
		if !a.Removed {
			have++
		}
	}
	if have >= *plan.DockerApps {
		apiError(w, 403, "plan_limit", "docker_apps")
		return false
	}
	if max := *plan.DockerMemoryMB; max > 0 && dockerMemory(st)+memory > max {
		apiError(w, 403, "plan_limit", "docker_memory")
		return false
	}
	return true
}

// dockerBack: may this app be put back from a copy? For a client, a deleted
// one counts against the plan again, and so does one that had more memory then.
func (s *Server) dockerBack(w http.ResponseWriter, r *http.Request, name, id string) bool {
	u := userFrom(r)
	if u.IsAdmin() {
		return true
	}
	dockerClientMu.Lock()
	defer dockerClientMu.Unlock()
	var st agent.DockerStatus
	if !s.askDocker(w, r, "status", nil, &st) {
		return false
	}
	i := slices.IndexFunc(st.Apps, func(a agent.DockerAppInfo) bool { return a.Name == name })
	if i < 0 {
		apiError(w, 404, "not_found")
		return false
	}
	a := st.Apps[i]
	j := slices.IndexFunc(a.Copies, func(c agent.DockerCopy) bool { return c.ID == id })
	if j < 0 {
		apiError(w, 404, "not_found")
		return false
	}
	memory := a.Copies[j].MemoryMB
	if memory < 0 {
		apiError(w, 400, "docker_invalid", "copy||")
		return false
	}
	if !a.Removed && memory <= agent.DockerMemory(a.Limits) {
		return true
	}
	return s.dockerRoom(w, r, u, name, memory)
}

type dockerClientSave struct {
	Name   string            `json:"name"`
	App    string            `json:"app"`
	Env    map[string]string `json:"env"`
	Domain string            `json:"domain"`
}

func (s *Server) handleDockerClientSave(w http.ResponseWriter, r *http.Request) {
	var in dockerClientSave
	if !readJSON(w, r, &in) {
		return
	}
	u := userFrom(r)
	in.Domain = normDomain(in.Domain)
	if in.Domain != "" && !agent.ValidDomain(in.Domain) {
		apiError(w, 400, "invalid_domain")
		return
	}
	cards, err := dockerCatalogue(s, r.Context())
	if err != nil {
		s.log.Warn("the catalogue of Docker apps", "err", err)
		apiError(w, 502, "module_down")
		return
	}
	card := func(id string) *dockerCard {
		if i := slices.IndexFunc(cards, func(c dockerCard) bool { return c.ID == id }); i >= 0 {
			return &cards[i]
		}
		return nil
	}
	dockerClientMu.Lock()
	defer dockerClientMu.Unlock()

	if r.Method != http.MethodPost {
		name := r.PathValue("name")
		if s.dockerWorking(name) {
			apiError(w, 409, "docker_busy")
			return
		}
		var x agent.DockerAppFile
		if !s.askDocker(w, r, "app", agent.DockerNameParams{Name: name}, &x) {
			return
		}
		if c := card(x.App); c != nil && !openSettings(c, in.Env, x.Env) {
			apiError(w, 400, "docker_invalid", "env||")
			return
		}
		if in.Domain != "" {
			x.Env["SOVA_DOMAIN"], x.Env["SOVA_URL"] = in.Domain, "https://"+in.Domain
		}
		s.saveDocker(w, r, agent.DockerSaveParams{Name: name, App: x.App, Compose: x.Compose, Env: x.Env, Limits: x.Limits, Public: x.Public, Port: true})
		return
	}

	c := card(in.App)
	if c == nil || c.Admin {
		apiError(w, 404, "not_found")
		return
	}
	if c.Domain && in.Domain == "" {
		apiError(w, 400, "invalid_domain")
		return
	}
	name := dockerPrefix(u.ID) + in.Name
	if in.Name == "" || strings.HasPrefix(in.Name, "-") || !agent.ValidDockerApp(name) {
		apiError(w, 400, "docker_invalid", "name")
		return
	}
	if s.dockerWorking(name) {
		apiError(w, 409, "docker_busy")
		return
	}
	plan := s.userPlan(u.ID)
	env := map[string]string{"SOVA_DOMAIN": "localhost", "SOVA_URL": "http://localhost"}
	if in.Domain != "" {
		env["SOVA_DOMAIN"], env["SOVA_URL"] = in.Domain, "https://"+in.Domain
	}
	for k, v := range c.Env {
		env[k] = v
	}
	if plan == nil || !openSettings(c, in.Env, env) {
		apiError(w, 400, "docker_invalid", "env||")
		return
	}
	for _, k := range c.Secret {
		env[k] = auth.RandomPassword(32)
	}
	for _, k := range c.Hex {
		var b [32]byte
		_, _ = rand.Read(b[:])
		env[k] = hex.EncodeToString(b[:])
	}
	limits := map[string]agent.DockerLimit{}
	for service, mb := range c.Memory {
		limits[service] = agent.DockerLimit{MemoryMB: mb, CPUs: float64(plan.CPUPercent) / 100}
	}
	// An administrators' app may have such a name too: it must not become theirs.
	var st agent.DockerStatus
	if !s.askDocker(w, r, "status", nil, &st) {
		return
	}
	// Their own deleted one, of which copies are left, gives its name away.
	was := s.dockerOwner(name) == u.ID
	if slices.ContainsFunc(st.Apps, func(a agent.DockerAppInfo) bool { return a.Name == name && (!was || !a.Removed) }) {
		apiError(w, 400, "docker_invalid", "exists||"+in.Name)
		return
	}
	if !s.dockerRoom(w, r, u, name, agent.DockerMemory(limits)) {
		return
	}
	res, err := s.db.Exec(`INSERT INTO docker_apps (name, user_id) VALUES (?, ?) ON CONFLICT (name) DO NOTHING`, name, u.ID)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 && !was {
		apiError(w, 400, "docker_invalid", "exists||"+in.Name)
		return
	}
	if !s.saveDocker(w, r, agent.DockerSaveParams{Name: name, New: true, App: c.ID, Compose: strings.Join(c.Compose, "\n"), Env: env, Limits: limits, Port: true, Site: in.Domain != ""}) && !was {
		_, _ = s.db.Exec(`DELETE FROM docker_apps WHERE name = ?`, name)
	}
}

// openSettings puts into env those of the sent values that the app leaves
// open. The rest are not the client's to set, and are passed over.
func openSettings(c *dockerCard, sent, env map[string]string) bool {
	for k := range c.Env {
		v, ok := sent[k]
		if !ok {
			continue
		}
		if len(v) > 1000 || strings.ContainsAny(v, "\r\n\x00") {
			return false
		}
		env[k] = v
	}
	return true
}

// dockerFileFor shows a client the settings they may change and the first
// password, without the file.
func (s *Server) dockerFileFor(ctx context.Context, w http.ResponseWriter, x agent.DockerAppFile) {
	env, open := map[string]string{}, []string{}
	if cards, err := dockerCatalogue(s, ctx); err == nil {
		for _, c := range cards {
			if c.ID != x.App {
				continue
			}
			for k := range c.Env {
				env[k] = x.Env[k]
				open = append(open, k)
			}
			if len(c.Login) == 2 {
				env[c.Login[1]] = x.Env[c.Login[1]]
			}
		}
	}
	slices.Sort(open)
	writeJSON(w, 200, map[string]any{"name": x.Name, "app": x.App, "env": env, "open": open, "addressed": strings.Contains(x.Compose, "SOVA_URL") || strings.Contains(x.Compose, "SOVA_DOMAIN")})
}

// ownDockerPort: does the port lead to an app of the client's own?
func (s *Server) ownDockerPort(ctx context.Context, u *User, port int) bool {
	if !s.moduleAllowed(u, "docker") {
		return false
	}
	var st agent.DockerStatus
	if s.agent.Call(ctx, "docker.status", nil, &st) != nil {
		return false
	}
	s.dockerOf(u, &st)
	return slices.ContainsFunc(st.Apps, func(a agent.DockerAppInfo) bool { return !a.Removed && a.SitePort == port })
}

// holdDockerApps stops a client's apps with their sites, or starts them again
// ("hold", "release").
func (s *Server) holdDockerApps(user int64, act string) {
	names, _ := s.column(`SELECT name FROM docker_apps WHERE user_id = ?`, user)
	for _, n := range names {
		_, _ = s.enqueue("docker.action", nil, nil, n, dockerTask{Name: n, Act: act})
	}
}

// column reads the one text column of a query.
func (s *Server) column(q string, args ...any) ([]string, error) {
	out := []string{}
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
