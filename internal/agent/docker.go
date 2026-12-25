package agent

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Docker for the paid module "docker": apps, each a Compose project of its
// own, and what else runs on the server's Docker. The panel checks who asks
// and the license; what a compose file may hold is checked here
// (dockercheck.go), because Docker's socket is as good as root.
//
// An app lives in DockerRoot/NAME:
//
//	now/    compose.yaml as written, run.json as started, env.json, app.json
//	next/   the same, saved but not started yet
//	prev/   what worked before now, until now has been seen to work
//	files/  folders the app's containers may mount (./data in the file)
const (
	dockerKeep    = 5 // copies of one app
	dockerPortLow = 20000
	dockerPortTop = 20999
	dockerList    = "/etc/apt/sources.list.d/docker.list"
	dockerKeyring = "/usr/share/keyrings/docker.gpg"
	dockerKeyID   = "9DC858229FC7DD38854AE2D88D81803C0EBFCD88"
)

var ( // not constants for the tests
	DockerRoot    = "/var/lib/sova-docker"
	DockerBackups = "/var/backups/sova-docker"
	dockerPoll    = 2 * time.Second
)

// dockerMu keeps two apps from taking one port.
var dockerMu sync.Mutex

var dockerBusy sync.Map // name -> *sync.Mutex

// lockDocker keeps work on one app apart: after a restart of the panel a task
// is sent again while the agent may still be at it.
func lockDocker(name string) func() {
	m, _ := dockerBusy.LoadOrStore(name, &sync.Mutex{})
	m.(*sync.Mutex).Lock()
	return m.(*sync.Mutex).Unlock
}

// DockerApp is app.json: what the panel keeps beside the compose file.
type DockerApp struct {
	// ID tells this installation from another one that had the same name. A
	// copy brings it back.
	ID     string                 `json:"id,omitempty"`
	App    string                 `json:"app,omitempty"` // the catalogue's name for it
	Public bool                   `json:"public,omitempty"`
	Limits map[string]DockerLimit `json:"limits,omitempty"`
	// Pins hold a restored app at the images of its copy until it is updated.
	Pins  map[string]string `json:"pins,omitempty"`
	Ports []DockerPort      `json:"ports"`
	// SitePort is where a domain leads, 0 when the file leaves it open.
	SitePort int `json:"site_port"`
}

func dockerDir(name string) string { return filepath.Join(DockerRoot, name) }

func readJSONFile(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func writeJSONFile(path string, v any) error {
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}

// dockerRun runs docker with nothing of the agent's surroundings but env.
func dockerRun(ctx context.Context, timeout time.Duration, env map[string]string, args ...string) (stdout []byte, err error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C.UTF-8", "HOME=/root"}
	if _, err := os.Stat(dockerLogins + "/config.json"); err == nil {
		cmd.Env = append(cmd.Env, "DOCKER_CONFIG="+dockerLogins)
	}
	if in, ok := ctx.Value(dockerStdin{}).(string); ok {
		cmd.Stdin = strings.NewReader(in)
	}
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return out.Bytes(), fmt.Errorf("docker %s: %w", args[0], ctx.Err())
		}
		// Compose says some things twice.
		lines := slices.Compact(strings.Split(strings.TrimSpace(errs.String()), "\n"))
		return out.Bytes(), errors.New(tailText(strings.Join(lines, "\n"), 1500))
	}
	return out.Bytes(), nil
}

func tailText(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		s = "…" + strings.ToValidUTF8(s[len(s)-n:], "")
	}
	return s
}

// jsonLines reads what `docker … --format json` prints: an object a line.
func jsonLines[T any](b []byte) []T {
	out := []T{}
	for line := range bytes.Lines(b) {
		var v T
		if json.Unmarshal(line, &v) == nil {
			out = append(out, v)
		}
	}
	return out
}

// compose runs docker compose on one of the app's versions ("now" or "next").
func compose(ctx context.Context, timeout time.Duration, name, version string, args ...string) ([]byte, error) {
	dir := dockerDir(name)
	var env map[string]string
	if err := readJSONFile(filepath.Join(dir, version, "env.json"), &env); err != nil {
		return nil, err
	}
	full := []string{
		"compose", "-p", dockerProject(name), "-f", filepath.Join(dir, version, "run.json"),
		"--project-directory", filepath.Join(dir, "files"), "--env-file", "/dev/null", "--progress", "quiet",
	}
	return dockerRun(ctx, timeout, env, append(full, args...)...)
}

// ---- state ----

type DockerContainer struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Image   string `json:"image"`
	State   string `json:"state"`
	Status  string `json:"status"`
	Ports   string `json:"ports"`
	Project string `json:"project"`
	Service string `json:"service"`
	App     string `json:"app"` // of which app of ours, if any
}

type DockerCopy struct {
	ID   string `json:"id"` // when it was made: 20261214-153000
	Size int64  `json:"size"`
	Why  string `json:"why"` // manual, update, remove
	// MemoryMB is what the app in it may use, all parts together; -1: not known.
	MemoryMB int `json:"memory_mb"`
}

type DockerAppInfo struct {
	Name    string `json:"name"`
	Removed bool   `json:"removed"` // only its copies are left
	DockerApp
	Pinned   bool         `json:"pinned"`
	Started  bool         `json:"started"` // it has a version that was started: there is something to copy
	Waiting  bool         `json:"waiting"` // saved, not started yet
	Services []string     `json:"services"`
	Copies   []DockerCopy `json:"copies"`
}

type DockerStatus struct {
	Installed  bool              `json:"installed"`
	Compose    bool              `json:"compose"`
	Running    bool              `json:"running"`
	Version    string            `json:"version"`
	MemMB      int               `json:"mem_mb"`
	DiskFreeMB int               `json:"disk_free_mb"`
	Apps       []DockerAppInfo   `json:"apps"`
	Containers []DockerContainer `json:"containers"`
}

func dockerApps() []string {
	var out []string
	dirs, _ := os.ReadDir(DockerRoot)
	for _, d := range dirs {
		if d.IsDir() && ValidDockerApp(d.Name()) {
			out = append(out, d.Name())
		}
	}
	return out
}

// dockerAppInfo reads an app's folder; next counts until it has been started.
func dockerAppInfo(name string) DockerAppInfo {
	x := DockerAppInfo{Name: name, Copies: dockerCopies(name), Services: []string{}}
	dir := filepath.Join(dockerDir(name), "now")
	if _, err := os.Stat(filepath.Join(dockerDir(name), "next")); err == nil {
		x.Waiting = true
		if _, err := os.Stat(dir); err != nil {
			dir = filepath.Join(dockerDir(name), "next")
		}
	}
	if readJSONFile(filepath.Join(dir, "app.json"), &x.DockerApp) != nil {
		x.Removed = !x.Waiting
	}
	_, err := os.Stat(filepath.Join(dockerDir(name), "now", "app.json"))
	x.Started = err == nil
	x.Pinned = len(x.Pins) > 0
	var run struct {
		Services map[string]any `json:"services"`
	}
	if readJSONFile(filepath.Join(dir, "run.json"), &run) == nil {
		x.Services = slices.Sorted(maps.Keys(run.Services))
	}
	if x.Ports == nil {
		x.Ports = []DockerPort{}
	}
	return x
}

func dockerContainers(ctx context.Context) ([]DockerContainer, error) {
	out, err := dockerRun(ctx, 30*time.Second, nil, "ps", "-a", "--no-trunc", "--format", "json")
	if err != nil {
		return nil, err
	}
	list := []DockerContainer{}
	for _, c := range jsonLines[struct{ ID, Names, Image, State, Status, Ports, Labels string }](out) {
		x := DockerContainer{ID: c.ID, Name: c.Names, Image: c.Image, State: c.State, Status: c.Status, Ports: c.Ports}
		for _, l := range strings.Split(c.Labels, ",") {
			if v, ok := strings.CutPrefix(l, "com.docker.compose.project="); ok {
				x.Project = v
			}
			if v, ok := strings.CutPrefix(l, "com.docker.compose.service="); ok {
				x.Service = v
			}
		}
		if app, ok := strings.CutPrefix(x.Project, "sova-"); ok {
			if _, err := os.Stat(dockerDir(app)); err == nil && ValidDockerApp(app) {
				x.App = app
			}
		}
		list = append(list, x)
	}
	return list, nil
}

func handleDockerStatus(ctx context.Context, _ json.RawMessage) (any, error) {
	st := DockerStatus{Apps: []DockerAppInfo{}, Containers: []DockerContainer{}, MemMB: MemTotalMB(), DiskFreeMB: diskFreeMB("/")}
	if _, err := exec.LookPath("docker"); err != nil {
		return st, nil
	}
	st.Installed = true
	if _, err := dockerRun(ctx, 20*time.Second, nil, "compose", "version"); err == nil {
		st.Compose = true
	}
	if out, err := dockerRun(ctx, 20*time.Second, nil, "version", "--format", "{{.Server.Version}}"); err == nil {
		st.Running, st.Version = true, strings.TrimSpace(string(out))
	}
	seen := map[string]bool{}
	for _, name := range dockerApps() {
		seen[name] = true
		if x := dockerAppInfo(name); !x.Removed || len(x.Copies) > 0 {
			st.Apps = append(st.Apps, x)
		}
	}
	dirs, _ := os.ReadDir(DockerBackups)
	for _, d := range dirs {
		if name := d.Name(); ValidDockerApp(name) && !seen[name] {
			if c := dockerCopies(name); len(c) > 0 {
				st.Apps = append(st.Apps, DockerAppInfo{Name: name, Removed: true, Copies: c, Services: []string{}, DockerApp: DockerApp{Ports: []DockerPort{}}})
			}
		}
	}
	if st.Running {
		list, err := dockerContainers(ctx)
		if err != nil {
			return nil, err
		}
		st.Containers = list
	}
	return st, nil
}

type DockerUse struct {
	ID  string `json:"id"`
	CPU string `json:"cpu"`
	Mem string `json:"mem"`
}

func handleDockerStats(ctx context.Context, _ json.RawMessage) (any, error) {
	out, err := dockerRun(ctx, 30*time.Second, nil, "stats", "--no-stream", "--no-trunc", "--format", "json")
	if err != nil {
		return nil, err
	}
	list := []DockerUse{}
	for _, c := range jsonLines[struct{ ID, CPUPerc, MemUsage string }](out) {
		list = append(list, DockerUse{c.ID, c.CPUPerc, c.MemUsage})
	}
	return list, nil
}

// ---- installing Docker ----

// handleDockerInstall puts in Docker from its own repository: Debian's and
// Ubuntu's packages differ too much between versions, and some have no Compose.
func handleDockerInstall(ctx context.Context, _ json.RawMessage) (any, error) {
	configMu.Lock()
	defer configMu.Unlock()
	if _, err := exec.LookPath("docker"); err == nil {
		if _, err := dockerRun(ctx, time.Minute, nil, "compose", "version"); err != nil {
			pkg := ""
			for _, p := range []string{"docker-compose-plugin", "docker-compose-v2", "docker-compose"} {
				// The old docker-compose is a program of its own, without the command.
				if pkgAvailable(p) && (p != "docker-compose" || !strings.HasPrefix(pkgCandidate(p), "1.")) {
					pkg = p
					break
				}
			}
			if pkg == "" {
				return nil, errors.New("Docker is installed, but there is no package with Compose 2 for it")
			}
			if err := aptGet(ctx, "install", "-y", "--no-install-recommends", pkg); err != nil {
				return nil, err
			}
		}
	} else {
		for _, p := range []string{"containerd", "podman-docker"} {
			if installed(p) {
				return nil, fmt.Errorf("the package %s is in the way of Docker: remove it first if nothing uses it", p)
			}
		}
		if err := installDockerRepo(ctx); err != nil {
			return nil, err
		}
		// Logs of containers must not fill the disk. Somebody's file stays as it is.
		if _, err := os.Stat("/etc/docker/daemon.json"); errors.Is(err, os.ErrNotExist) {
			conf := "{\n  \"log-driver\": \"json-file\",\n  \"log-opts\": {\"max-size\": \"10m\", \"max-file\": \"3\"}\n}\n"
			if _, err := writeIfChanged("/etc/docker/daemon.json", []byte(conf), 0o644); err != nil {
				return nil, err
			}
		}
		if err := installQuietly(ctx, []string{"docker-ce", "docker-ce-cli", "containerd.io", "docker-compose-plugin"}); err != nil {
			return nil, err
		}
	}
	if _, err := run(ctx, 10*time.Second, "systemctl", "is-active", "--quiet", "docker.service"); err != nil {
		// The socket of a Docker removed before a restart of the server stays
		// loaded without its file: the new one starts only after it is let go.
		_, _ = run(ctx, 10*time.Second, "systemctl", "reset-failed", "docker.service", "docker.socket")
		_, _ = run(ctx, 30*time.Second, "systemctl", "restart", "docker.socket")
	}
	if out, err := run(ctx, 3*time.Minute, "systemctl", "enable", "--now", "docker.service"); err != nil {
		return nil, fmt.Errorf("start docker: %s", strings.TrimSpace(string(out)))
	}
	_, err := dockerRun(ctx, time.Minute, nil, "info", "--format", "{{.ServerVersion}}")
	return nil, err
}

func pkgCandidate(pkg string) string {
	out, _ := exec.Command("apt-cache", "policy", pkg).Output()
	for _, l := range strings.Split(string(out), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "Candidate: "); ok {
			return v
		}
	}
	return ""
}

func installDockerRepo(ctx context.Context) error {
	rel := osRelease()
	code := rel["VERSION_CODENAME"]
	if id := rel["ID"]; id != "ubuntu" && id != "debian" || !regexp.MustCompile(`^[a-z]+$`).MatchString(code) {
		return errors.New("Docker's repository has no packages for this system")
	}
	if err := installQuietly(ctx, []string{"ca-certificates", "curl", "gnupg"}); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "sova-docker-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	key, ring := tmp+"/docker.asc", tmp+"/docker.gpg"
	if out, err := run(ctx, 2*time.Minute, "curl", "-fsSL", "-o", key, "https://download.docker.com/linux/"+rel["ID"]+"/gpg"); err != nil {
		return fmt.Errorf("download key: %s", strings.TrimSpace(string(out)))
	}
	out, err := run(ctx, time.Minute, "gpg", "--homedir", tmp, "--batch", "--with-colons", "--show-keys", key)
	if err != nil {
		return fmt.Errorf("gpg: %s", strings.TrimSpace(string(out)))
	}
	primary := 0
	for _, l := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(l, "pub:") {
			primary++
		}
	}
	if primary != 1 || !strings.Contains(string(out), ":"+dockerKeyID+":") {
		return errors.New("the key of Docker's repository is not the one expected")
	}
	if out, err := run(ctx, time.Minute, "gpg", "--homedir", tmp, "--batch", "--yes", "--dearmor", "-o", ring, key); err != nil {
		return fmt.Errorf("gpg: %s", strings.TrimSpace(string(out)))
	}
	b, err := os.ReadFile(ring)
	if err != nil {
		return err
	}
	if _, err := writeIfChanged(dockerKeyring, b, 0o644); err != nil {
		return err
	}
	arch, err := exec.CommandContext(ctx, "dpkg", "--print-architecture").Output()
	if err != nil {
		return err
	}
	src := fmt.Sprintf("deb [arch=%s signed-by=%s] https://download.docker.com/linux/%s %s stable\n", strings.TrimSpace(string(arch)), dockerKeyring, rel["ID"], code)
	if _, err := writeIfChanged(dockerList, []byte(src), 0o644); err != nil {
		return err
	}
	if err := aptGet(ctx, "update"); err != nil {
		// A repository that does not answer must not break the system's updates.
		_ = os.Remove(dockerList)
		return err
	}
	return nil
}

// ---- saving an app ----

type DockerSaveParams struct {
	Name    string                 `json:"name"`
	New     bool                   `json:"new"`
	App     string                 `json:"app"`
	Compose string                 `json:"compose"`
	Env     map[string]string      `json:"env"`
	Limits  map[string]DockerLimit `json:"limits"`
	Public  bool                   `json:"public"` // ports may be open to everyone
	// Port asks for a free port of the server in the variable SOVA_PORT.
	Port bool `json:"port"`
	// Taken are ports that sites of the panel already lead to, Clients those
	// of them where the site is a client's.
	Taken   []int `json:"taken"`
	Clients []int `json:"clients"`
	// Site: a domain is to lead to the app, so it must be clear to which port.
	Site bool `json:"site"`
}

type DockerSaved struct {
	Problem *DockerProblem `json:"problem,omitempty"`
	Port    int            `json:"port"`
	Ports   []DockerPort   `json:"ports"`
}

// handleDockerSave checks an app's file and keeps it as the next version; the
// docker.deploy that follows starts it.
func handleDockerSave(ctx context.Context, raw json.RawMessage) (any, error) {
	var p DockerSaveParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if !ValidDockerApp(p.Name) {
		return nil, errors.New("bad app name")
	}
	if p.App != "" && !ValidDockerApp(p.App) {
		return nil, errors.New("bad catalogue name")
	}
	dockerMu.Lock()
	defer dockerMu.Unlock()
	res, err := saveDocker(ctx, p)
	var problem *DockerProblem
	if errors.As(err, &problem) {
		return DockerSaved{Problem: problem}, nil
	}
	return res, err
}

func saveDocker(ctx context.Context, p DockerSaveParams) (*DockerSaved, error) {
	dir := dockerDir(p.Name)
	if _, err := os.Stat(dir); p.New && err == nil {
		return nil, &DockerProblem{Code: "exists", Value: p.Name}
	} else if !p.New && err != nil {
		return nil, &DockerProblem{Code: "gone", Value: p.Name}
	}
	if p.Env == nil {
		p.Env = map[string]string{}
	}
	if err := validDockerEnv(p.Env); err != nil {
		return nil, err
	}
	tree, err := composeTree(p.Compose)
	if err != nil {
		return nil, err
	}
	pins := keptPins(p.Name, tree)
	if err := fitTree(tree, p.Limits, pins); err != nil {
		return nil, err
	}
	if p.Port && p.Env["SOVA_PORT"] == "" {
		n := freeDockerPort(p.Taken)
		if n == 0 {
			return nil, errors.New("no free port")
		}
		p.Env["SOVA_PORT"] = strconv.Itoa(n)
	}
	if err := os.MkdirAll(DockerRoot, 0o700); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(dir, "files"), 0o700); err != nil {
		return nil, err
	}
	fail := func(err error) (*DockerSaved, error) {
		_ = os.RemoveAll(filepath.Join(dir, "new"))
		if p.New {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	// Written aside: what is saved and not started yet stays until this one is good.
	tmp := filepath.Join(dir, "new")
	_ = os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return fail(err)
	}
	app := DockerApp{ID: dockerID(p.Name), App: p.App, Public: p.Public, Limits: p.Limits, Pins: pins}
	err = errors.Join(
		os.WriteFile(filepath.Join(tmp, "compose.yaml"), []byte(p.Compose), 0o600),
		writeJSONFile(filepath.Join(tmp, "run.json"), tree),
		writeJSONFile(filepath.Join(tmp, "env.json"), p.Env))
	if err != nil {
		return fail(err)
	}
	if app.Ports, err = checkDocker(ctx, p.Name, "new", p.Public); err != nil {
		return fail(err)
	}
	if err := clientsPort(app.Ports, appPorts(p.Name), p.Clients); err != nil {
		return fail(err)
	}
	if app.SitePort = sitePort(app.Ports, p.Env["SOVA_PORT"]); app.SitePort == 0 && p.Site {
		return fail(&DockerProblem{Code: "site_port"})
	}
	if err := writeJSONFile(filepath.Join(tmp, "app.json"), app); err != nil {
		return fail(err)
	}
	next := filepath.Join(dir, "next")
	if err := errors.Join(os.RemoveAll(next), os.Rename(tmp, next)); err != nil {
		return fail(err)
	}
	return &DockerSaved{Port: app.SitePort, Ports: app.Ports}, nil
}

// dockerID is the installation's ID, a new one when it has none.
func dockerID(name string) string {
	if id := dockerAppInfo(name).ID; id != "" {
		return id
	}
	return rand.Text()
}

// DockerMemory is what limits allow together, in MB.
func DockerMemory(limits map[string]DockerLimit) int {
	n := 0
	for _, l := range limits {
		n += l.MemoryMB
	}
	return n
}

// sitePort is the port a domain of the app leads to: the one in SOVA_PORT if
// the app does publish it, else its only one. 0 when that is not clear.
func sitePort(ports []DockerPort, want string) int {
	var all []string
	for _, p := range ports {
		if p.IP == "::1" {
			continue // sites ask 127.0.0.1
		}
		if p.Host == want {
			all = []string{want}
			break
		}
		if !slices.Contains(all, p.Host) {
			all = append(all, p.Host)
		}
	}
	if len(all) != 1 {
		return 0
	}
	n, _ := strconv.Atoi(all[0])
	return n
}

// clientsPort refuses a new port of an app that a client's site leads to
// already: the app would answer under the client's domain.
func clientsPort(ports, had []DockerPort, clients []int) error {
	for _, p := range ports {
		n, _ := strconv.Atoi(p.Host)
		if slices.Contains(clients, n) && !slices.ContainsFunc(had, func(h DockerPort) bool { return h.Host == p.Host }) {
			return &DockerProblem{Code: "port_site", Service: p.Service, Value: p.Host}
		}
	}
	return nil
}

func appPorts(name string) []DockerPort {
	var app DockerApp
	_ = readJSONFile(filepath.Join(dockerDir(name), "now", "app.json"), &app)
	return app.Ports
}

// keptPins are the pinned images of services whose image the new file names as
// the old one did: other settings must not bring a restored app forward.
func keptPins(name string, tree map[string]any) map[string]string {
	now := filepath.Join(dockerDir(name), "now")
	var app DockerApp
	text, err := os.ReadFile(filepath.Join(now, "compose.yaml"))
	if err != nil || readJSONFile(filepath.Join(now, "app.json"), &app) != nil || len(app.Pins) == 0 {
		return nil
	}
	old, err := composeTree(string(text))
	if err != nil {
		return nil
	}
	image := func(t map[string]any, svc string) any {
		m, _ := t["services"].(map[string]any)[svc].(map[string]any)
		return m["image"]
	}
	pins := map[string]string{}
	for svc, ref := range app.Pins {
		if img := image(tree, svc); img != nil && img == image(old, svc) {
			pins[svc] = ref
		}
	}
	return pins
}

// checkDocker has Compose fill in the variables and checks what comes out.
func checkDocker(ctx context.Context, name, version string, public bool) ([]DockerPort, error) {
	b, err := compose(ctx, time.Minute, name, version, "config", "--format", "json")
	if err != nil {
		return nil, &DockerProblem{Code: "compose", Value: err.Error()}
	}
	var m composeModel
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("docker compose config: %w", err)
	}
	return checkModel(&m, dockerProject(name), filepath.Join(dockerDir(name), "files"), public)
}

// usedDockerPorts are the loopback ports the apps have or will have.
func usedDockerPorts() map[int]bool {
	used := map[int]bool{}
	add := func(ports []DockerPort) {
		for _, p := range ports {
			if n, _ := strconv.Atoi(p.Host); n > 0 {
				used[n] = true
			}
		}
	}
	for _, name := range dockerApps() {
		for _, v := range []string{"now", "next", "prev", "back"} {
			var env map[string]string
			if readJSONFile(filepath.Join(dockerDir(name), v, "env.json"), &env) == nil {
				if n, _ := strconv.Atoi(env["SOVA_PORT"]); n > 0 {
					used[n] = true
				}
			}
			var app DockerApp
			if readJSONFile(filepath.Join(dockerDir(name), v, "app.json"), &app) == nil {
				add(app.Ports)
			}
		}
	}
	// And those of the copies: an app brought back comes with its ports.
	metas, _ := filepath.Glob(DockerBackups + "/*/*/copy.json")
	for _, f := range metas {
		var m dockerCopyMeta
		if readJSONFile(f, &m) == nil {
			add(m.Ports)
		}
	}
	return used
}

func freeDockerPort(taken []int) int {
	used := usedDockerPorts()
	for n := dockerPortLow; n <= dockerPortTop; n++ {
		if used[n] || slices.Contains(taken, n) {
			continue
		}
		l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(n))
		if err != nil {
			continue
		}
		l.Close()
		return n
	}
	return 0
}

var hostPortRe = regexp.MustCompile(`:(\d+)->`)

// handleDockerPorts lists the server's ports that lead to containers: a
// client's site must not be turned into a way to the administrator's apps.
func handleDockerPorts(ctx context.Context, _ json.RawMessage) (any, error) {
	used := usedDockerPorts()
	if _, err := exec.LookPath("docker"); err == nil {
		list, err := dockerContainers(ctx)
		if err != nil {
			return nil, err
		}
		for _, c := range list {
			for _, m := range hostPortRe.FindAllStringSubmatch(c.Ports, -1) {
				n, _ := strconv.Atoi(m[1])
				used[n] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(used)), nil
}

type DockerNameParams struct {
	Name string `json:"name"`
}

type DockerAppFile struct {
	DockerAppInfo
	Compose string            `json:"compose"`
	Env     map[string]string `json:"env"`
}

func handleDockerApp(_ context.Context, raw json.RawMessage) (any, error) {
	var p DockerNameParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if !ValidDockerApp(p.Name) {
		return nil, errors.New("bad app name")
	}
	x := DockerAppFile{DockerAppInfo: dockerAppInfo(p.Name)}
	dir := filepath.Join(dockerDir(p.Name), "next")
	if !x.Waiting {
		dir = filepath.Join(dockerDir(p.Name), "now")
	}
	b, err := os.ReadFile(filepath.Join(dir, "compose.yaml"))
	if err != nil {
		return nil, errors.New("no such app")
	}
	x.Compose = string(b)
	_ = readJSONFile(filepath.Join(dir, "app.json"), &x.DockerApp)
	return x, readJSONFile(filepath.Join(dir, "env.json"), &x.Env)
}

// ---- running an app ----

type DockerSteps struct {
	Steps []string `json:"steps"`
}

// handleDockerDeploy starts the saved version. The images are taken first, so
// a version that cannot be downloaded does not touch the one that runs; one
// that does not start is replaced by the one before.
func handleDockerDeploy(ctx context.Context, raw json.RawMessage) (any, error) {
	var p DockerNameParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if !ValidDockerApp(p.Name) {
		return nil, errors.New("bad app name")
	}
	defer lockDocker(p.Name)()
	dir := dockerDir(p.Name)
	next := filepath.Join(dir, "next")
	healDocker(p.Name)
	res := DockerSteps{}
	if _, err := os.Stat(next); err != nil {
		// Run again after the panel was restarted in the middle.
		if _, err := os.Stat(filepath.Join(dir, "now")); err != nil {
			return nil, errors.New("no such app")
		}
		return res, startOrBack(ctx, p.Name)
	}
	if err := pullDocker(ctx, p.Name, "next"); err != nil {
		return nil, fmt.Errorf("download of the images: %w", err)
	}
	res.Steps = append(res.Steps, "images downloaded")
	if err := swapDocker(p.Name, "next"); err != nil {
		return nil, err
	}
	if err := startOrBack(ctx, p.Name); err != nil {
		return nil, err
	}
	res.Steps = append(res.Steps, "containers running")
	return res, nil
}

// pullDocker downloads the images that are not here. Compose's own "missing"
// policy takes a newer "latest" every time, and that would be an update without
// a copy.
func pullDocker(ctx context.Context, name, version string) error {
	b, err := compose(ctx, time.Minute, name, version, "config", "--format", "json")
	if err != nil {
		return err
	}
	var m composeModel
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	var missing []string
	for svc, s := range m.Services {
		if _, err := dockerRun(ctx, time.Minute, nil, "image", "inspect", "--format", "{{.Id}}", s.Image); err != nil {
			missing = append(missing, svc)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	slices.Sort(missing)
	_, err = compose(ctx, 40*time.Minute, name, version, append([]string{"pull", "--quiet"}, missing...)...)
	return err
}

// The version that worked is in prev for as long as the one in now has not
// been seen to work. An agent stopped at any point leaves one of the two.

// swapDocker puts a version in place of now.
func swapDocker(name, version string) error {
	dir := dockerDir(name)
	now, prev := filepath.Join(dir, "now"), filepath.Join(dir, "prev")
	if _, err := os.Stat(prev); err == nil { // now has never worked
		if err := os.RemoveAll(now); err != nil {
			return err
		}
	} else if err := os.Rename(now, prev); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(filepath.Join(dir, version), now); err != nil {
		healDocker(name)
		return err
	}
	return nil
}

// healDocker: stopped between the two steps of swapDocker, or of the way back.
func healDocker(name string) {
	dir := dockerDir(name)
	if _, err := os.Stat(filepath.Join(dir, "now")); errors.Is(err, os.ErrNotExist) {
		_ = os.Rename(filepath.Join(dir, "prev"), filepath.Join(dir, "now"))
	}
}

// startOrBack starts what is in now; the version from before comes back when
// it does not work.
func startOrBack(ctx context.Context, name string) error {
	err := startDocker(ctx, name)
	if err == nil {
		return nil
	}
	dir := dockerDir(name)
	if _, serr := os.Stat(filepath.Join(dir, "prev")); serr != nil || ctx.Err() != nil {
		return err // nothing to go back to, or the agent is being stopped
	}
	back := os.RemoveAll(filepath.Join(dir, "now"))
	if back == nil {
		back = os.Rename(filepath.Join(dir, "prev"), filepath.Join(dir, "now"))
	}
	if back == nil {
		back = startDocker(ctx, name)
	}
	if back != nil {
		return fmt.Errorf("%w\nand the settings from before do not start either: %v", err, back)
	}
	return fmt.Errorf("the settings from before are back: %w", err)
}

// Marks in an app's folder: stopped on purpose, or with its owner's sites
// because they have not paid.
const (
	dockerStopped = "stopped"
	dockerHeld    = "held"
	dockerCopying = "copying" // dockercopy.go: the containers to start again
)

// dockerRuns takes the marks off: the app is meant to run.
func dockerRuns(name string) error {
	for _, m := range []string{dockerStopped, dockerHeld, dockerCopying} {
		if err := os.Remove(filepath.Join(dockerDir(name), m)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// holdDocker stops an app for as long as its owner owes. One stopped already
// is left alone, so that it does not start with the payment.
func holdDocker(ctx context.Context, name string) error {
	dir := dockerDir(name)
	if _, err := os.Stat(filepath.Join(dir, "now")); err != nil {
		return nil
	}
	if _, err := os.Stat(filepath.Join(dir, dockerStopped)); err == nil {
		return nil
	}
	if err := os.WriteFile(filepath.Join(dir, dockerHeld), nil, 0o600); err != nil {
		return err
	}
	_, err := compose(ctx, 5*time.Minute, name, "now", "stop")
	return err
}

// startDocker brings the app up and waits until it stays up.
func startDocker(ctx context.Context, name string) error {
	if err := dockerRuns(name); err != nil {
		return err
	}
	if _, err := compose(ctx, 15*time.Minute, name, "now", "up", "-d", "--remove-orphans", "--quiet-pull"); err != nil {
		return err
	}
	if err := waitDocker(ctx, name); err != nil {
		return err
	}
	return os.RemoveAll(filepath.Join(dockerDir(name), "prev")) // it works
}

type composePS struct {
	ID, Name, Service, State, Health string
	ExitCode                         int
}

func dockerPS(ctx context.Context, name string) ([]composePS, error) {
	out, err := compose(ctx, time.Minute, name, "now", "ps", "-a", "--format", "json")
	return jsonLines[composePS](out), err
}

// waitDocker: an app is up when nothing of it restarts or has ended with an
// error for a few seconds, and its health checks, if any, agree.
func waitDocker(ctx context.Context, name string) error {
	good := 0
	var last composePS
	for end := time.Now().Add(5 * time.Minute); time.Now().Before(end); {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(dockerPoll):
		}
		list, err := dockerPS(ctx, name)
		if err != nil {
			return err
		}
		ok := len(list) > 0
		for _, c := range list {
			if c.State == "exited" && c.ExitCode != 0 || c.State == "dead" {
				return dockerFailed(ctx, c)
			}
			if c.State != "running" && c.State != "exited" || c.Health == "starting" || c.Health == "unhealthy" {
				ok, last = false, c
			}
		}
		if good++; !ok {
			good = 0
		}
		if good == 4 {
			return nil
		}
	}
	return dockerFailed(ctx, last)
}

func dockerFailed(ctx context.Context, c composePS) error {
	state := c.State
	if c.Health != "" {
		state += ", " + c.Health
	}
	text := ""
	if containerRe.MatchString(c.ID) {
		out, _ := containerLogs(ctx, c.ID, 12)
		text = "\n" + tailText(string(out), 1500)
	}
	return fmt.Errorf("the container %s does not stay up (%s, code %d)%s", c.Service, state, c.ExitCode, text)
}

type DockerActionParams struct {
	Name   string `json:"name"`   // of an app
	ID     string `json:"id"`     // or of one container
	Action string `json:"action"` // start, stop, restart; remove for a container
}

var containerRe = regexp.MustCompile(`^[0-9a-f]{12,64}$`)

func handleDockerAction(ctx context.Context, raw json.RawMessage) (any, error) {
	var p DockerActionParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if p.Name != "" {
		if !ValidDockerApp(p.Name) {
			return nil, errors.New("bad app name")
		}
		defer lockDocker(p.Name)()
		switch p.Action {
		case "start":
			return nil, startOrBack(ctx, p.Name)
		case "stop":
			_, err := compose(ctx, 5*time.Minute, p.Name, "now", "stop")
			if err == nil {
				_ = os.Remove(filepath.Join(dockerDir(p.Name), dockerCopying))
				err = os.WriteFile(filepath.Join(dockerDir(p.Name), dockerStopped), nil, 0o600)
			}
			return nil, err
		case "hold":
			return nil, holdDocker(ctx, p.Name)
		case "release":
			if _, err := os.Stat(filepath.Join(dockerDir(p.Name), dockerHeld)); err != nil {
				return nil, nil
			}
			return nil, startOrBack(ctx, p.Name)
		case "restart":
			if _, err := compose(ctx, 5*time.Minute, p.Name, "now", "restart"); err != nil {
				return nil, err
			}
			return nil, errors.Join(dockerRuns(p.Name), waitDocker(ctx, p.Name))
		}
		return nil, errors.New("unknown action")
	}
	if !containerRe.MatchString(p.ID) {
		return nil, errors.New("bad container")
	}
	var err error
	switch p.Action {
	case "start", "stop", "restart":
		_, err = dockerRun(ctx, 2*time.Minute, nil, p.Action, p.ID)
	case "remove":
		_, err = dockerRun(ctx, 2*time.Minute, nil, "rm", p.ID) // not a running one
	default:
		err = errors.New("unknown action")
	}
	return nil, err
}

type DockerLogParams struct {
	ID    string `json:"id"`
	Lines int    `json:"lines"`
}

// containerLogs returns both of a container's outputs, in the order written.
func containerLogs(ctx context.Context, id string, lines int) ([]byte, error) {
	out, err := run(ctx, 30*time.Second, "docker", "logs", "--timestamps", "--tail", strconv.Itoa(lines), id)
	if len(out) > 512<<10 {
		out = out[len(out)-512<<10:]
	}
	return out, err
}

func handleDockerLogs(ctx context.Context, raw json.RawMessage) (any, error) {
	var p DockerLogParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if !containerRe.MatchString(p.ID) || p.Lines < 1 || p.Lines > 2000 {
		return nil, errors.New("bad container")
	}
	out, err := containerLogs(ctx, p.ID, p.Lines)
	if err != nil {
		return nil, errors.New(tailText(string(out), 500))
	}
	return strings.ToValidUTF8(string(out), "?"), nil
}

// ---- images, volumes, networks ----

type DockerThings struct {
	Images   []DockerImage  `json:"images"`
	Volumes  []DockerVolume `json:"volumes"`
	Networks []DockerNet    `json:"networks"`
}
type DockerImage struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Size string `json:"size"`
	Used bool   `json:"used"`
}
type DockerVolume struct {
	Name string `json:"name"`
	Size string `json:"size"`
	Used bool   `json:"used"`
}
type DockerNet struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Driver string `json:"driver"`
	Own    bool   `json:"own"` // Docker's own, cannot be removed
}

func handleDockerThings(ctx context.Context, _ json.RawMessage) (any, error) {
	res := DockerThings{Images: []DockerImage{}, Volumes: []DockerVolume{}, Networks: []DockerNet{}}
	out, err := dockerRun(ctx, 2*time.Minute, nil, "system", "df", "-v", "--format", "json")
	if err != nil {
		return nil, err
	}
	var df struct {
		Images  []struct{ ID, Repository, Tag, Size, Containers string }
		Volumes []struct{ Name, Size, Links string }
	}
	if err := json.Unmarshal(out, &df); err != nil {
		return nil, fmt.Errorf("docker system df: %w", err)
	}
	for _, i := range df.Images {
		name := i.Repository
		if i.Tag != "" && i.Tag != "<none>" {
			name += ":" + i.Tag
		}
		res.Images = append(res.Images, DockerImage{strings.TrimPrefix(i.ID, "sha256:"), name, i.Size, i.Containers != "0"})
	}
	for _, v := range df.Volumes {
		res.Volumes = append(res.Volumes, DockerVolume{v.Name, v.Size, v.Links != "0"})
	}
	if out, err = dockerRun(ctx, 30*time.Second, nil, "network", "ls", "--format", "json"); err != nil {
		return nil, err
	}
	for _, n := range jsonLines[struct{ ID, Name, Driver string }](out) {
		res.Networks = append(res.Networks, DockerNet{n.ID, n.Name, n.Driver, n.Name == "bridge" || n.Name == "host" || n.Name == "none"})
	}
	return res, nil
}

type DockerDropParams struct {
	Kind string `json:"kind"` // image, volume, network; images: every unused one
	ID   string `json:"id"`
}

var dockerThingRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,254}$`)

// handleDockerDrop removes what no container uses: Docker itself refuses the rest.
func handleDockerDrop(ctx context.Context, raw json.RawMessage) (any, error) {
	var p DockerDropParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if p.Kind == "images" {
		_, err := dockerRun(ctx, 10*time.Minute, nil, "image", "prune", "-a", "-f")
		return nil, err
	}
	if p.Kind != "image" && p.Kind != "volume" && p.Kind != "network" || !dockerThingRe.MatchString(p.ID) {
		return nil, errors.New("bad request")
	}
	_, err := dockerRun(ctx, 2*time.Minute, nil, p.Kind, "rm", p.ID)
	return nil, err
}
