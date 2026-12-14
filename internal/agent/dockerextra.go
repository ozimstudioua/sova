package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// ---- sign-in to registries, for private images ----

// dockerLogins is a Docker configuration of the panel's own: root's stays as
// it is.
var dockerLogins = "/etc/sova/docker"

type dockerStdin struct{} // context key: what a docker command reads

const dockerHub = "https://index.docker.io/v1/" // how Docker files its own registry

var registryRe = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z0-9-]{2,}(:[0-9]{1,5})?$`)

type DockerLogin struct {
	Registry string `json:"registry"`
	User     string `json:"user"`
	Password string `json:"password,omitempty"` // only received
}

func dockerAuths() map[string]DockerLogin {
	var conf struct {
		Auths map[string]struct {
			Auth string `json:"auth"`
		} `json:"auths"`
	}
	_ = readJSONFile(dockerLogins+"/config.json", &conf)
	out := map[string]DockerLogin{}
	for host, a := range conf.Auths {
		b, _ := base64.StdEncoding.DecodeString(a.Auth)
		user, pass, _ := strings.Cut(string(b), ":")
		if host == dockerHub {
			host = "docker.io"
		}
		out[host] = DockerLogin{host, user, pass}
	}
	return out
}

func handleDockerLogins(_ context.Context, _ json.RawMessage) (any, error) {
	out := []DockerLogin{}
	for _, l := range dockerAuths() {
		l.Password = ""
		out = append(out, l)
	}
	slices.SortFunc(out, func(a, b DockerLogin) int { return strings.Compare(a.Registry, b.Registry) })
	return out, nil
}

// handleDockerLogin signs in, or out with an empty user.
func handleDockerLogin(ctx context.Context, raw json.RawMessage) (any, error) {
	var p DockerLogin
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if !registryRe.MatchString(p.Registry) || strings.HasPrefix(p.User, "-") || strings.ContainsAny(p.User+p.Password, "\r\n\x00") || len(p.User)+len(p.Password) > 10000 {
		return nil, errors.New("bad registry")
	}
	host := p.Registry
	if host == "docker.io" {
		host = dockerHub
	}
	conf := dockerLogins + "/config.json"
	if err := os.MkdirAll(dockerLogins, 0o700); err != nil {
		return nil, err
	}
	// Compose may be a plugin in root's own folder.
	_ = os.Symlink("/root/.docker/cli-plugins", dockerLogins+"/cli-plugins")
	if _, err := os.Stat(conf); errors.Is(err, os.ErrNotExist) {
		if err := os.WriteFile(conf, []byte("{}"), 0o600); err != nil {
			return nil, err
		}
	}
	if p.User == "" {
		_, err := dockerRun(ctx, time.Minute, nil, "logout", host)
		return nil, err
	}
	_, err := dockerRun(context.WithValue(ctx, dockerStdin{}, p.Password), time.Minute, nil, "login", "--username", p.User, "--password-stdin", host)
	return nil, err
}

// ---- newer versions ----

// imageRef splits an image's name: registry, repository, tag. A name with a
// digest has no newer version.
func imageRef(image string) (host, repo, tag string, ok bool) {
	if strings.Contains(image, "@") {
		return "", "", "", false
	}
	host, repo = "docker.io", image
	if first, rest, cut := strings.Cut(image, "/"); cut && (strings.ContainsAny(first, ".:") || first == "localhost") {
		host, repo = first, rest
	}
	tag = "latest"
	if i := strings.LastIndex(repo, ":"); i > 0 {
		repo, tag = repo[:i], repo[i+1:]
	}
	if host == "docker.io" && !strings.Contains(repo, "/") {
		repo = "library/" + repo
	}
	return host, repo, tag, true
}

var authParamRe = regexp.MustCompile(`([a-z]+)="([^"]*)"`)

var registryHTTP = &http.Client{Timeout: 30 * time.Second}

// registryDigest asks a registry what a tag is now, without taking the image.
func registryDigest(ctx context.Context, image string) (string, error) {
	host, repo, tag, ok := imageRef(image)
	if !ok {
		return "", nil
	}
	login := dockerAuths()[host]
	if host == "docker.io" {
		host = "registry-1.docker.io"
	}
	ask := func(auth string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, "HEAD", "https://"+host+"/v2/"+repo+"/manifests/"+tag, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json")
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		resp, err := registryHTTP.Do(req)
		if err == nil {
			resp.Body.Close()
		}
		return resp, err
	}
	resp, err := ask("")
	if err != nil {
		return "", err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		auth, err := registryToken(ctx, resp.Header.Get("WWW-Authenticate"), login)
		if err != nil {
			return "", err
		}
		if resp, err = ask(auth); err != nil {
			return "", err
		}
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s answers %d for %s:%s", host, resp.StatusCode, repo, tag)
	}
	return resp.Header.Get("Docker-Content-Digest"), nil
}

func registryToken(ctx context.Context, challenge string, login DockerLogin) (string, error) {
	kind, rest, _ := strings.Cut(challenge, " ")
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte(login.User+":"+login.Password))
	if strings.EqualFold(kind, "Basic") {
		if login.User == "" {
			return "", errors.New("the registry wants a sign-in")
		}
		return basic, nil
	}
	param := map[string]string{}
	for _, m := range authParamRe.FindAllStringSubmatch(rest, -1) {
		param[m[1]] = m[2]
	}
	u, err := url.Parse(param["realm"])
	if err != nil || u.Scheme != "https" {
		return "", errors.New("the registry asks for a sign-in in an unknown way")
	}
	u.RawQuery = url.Values{"service": {param["service"]}, "scope": {param["scope"]}}.Encode()
	req, err := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	if err != nil {
		return "", err
	}
	if login.User != "" {
		req.Header.Set("Authorization", basic)
	}
	resp, err := registryHTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var t struct {
		Token  string `json:"token"`
		Access string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&t); err != nil || t.Token+t.Access == "" {
		return "", fmt.Errorf("the registry gives no access (%d)", resp.StatusCode)
	}
	if t.Token == "" {
		t.Token = t.Access
	}
	return "Bearer " + t.Token, nil
}

type DockerNewer struct {
	Name string `json:"name"`
	// Digest tells one new version from the next; "" when there is none.
	Digest   string   `json:"digest"`
	Services []string `json:"services"`
}

// handleDockerNewer looks which apps have newer images. What cannot be found
// out (no answer, an image of no registry) is left out.
func handleDockerNewer(ctx context.Context, _ json.RawMessage) (any, error) {
	out := []DockerNewer{}
	seen := map[string]string{} // image -> digest: one app may have a name twice
	for _, name := range dockerApps() {
		x, err := dockerNewer(ctx, name, seen)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err == nil {
			out = append(out, x)
		}
	}
	return out, nil
}

func dockerNewer(ctx context.Context, name string, seen map[string]string) (DockerNewer, error) {
	x := DockerNewer{Name: name, Services: []string{}}
	defer lockDocker(name)()
	if _, err := os.Stat(filepath.Join(dockerDir(name), "now", "app.json")); err != nil {
		return x, err
	}
	defer os.RemoveAll(filepath.Join(dockerDir(name), "peek"))
	if err := unpinned(name, "peek"); err != nil {
		return x, err
	}
	b, err := compose(ctx, time.Minute, name, "peek", "config", "--format", "json")
	if err != nil {
		return x, err
	}
	var m composeModel
	if err := json.Unmarshal(b, &m); err != nil {
		return x, err
	}
	list, err := dockerPS(ctx, name)
	if err != nil {
		return x, err
	}
	var digests []string
	for _, c := range list {
		image := m.Services[c.Service].Image
		if image == "" || !containerRe.MatchString(c.ID) {
			continue
		}
		digest, ok := seen[image]
		if !ok {
			if digest, err = registryDigest(ctx, image); err != nil {
				digest = ""
			}
			seen[image] = digest
		}
		if digest == "" {
			continue
		}
		id, err := dockerRun(ctx, time.Minute, nil, "inspect", "--format", "{{.Image}}", c.ID)
		if err != nil {
			return x, err
		}
		has, err := dockerRun(ctx, time.Minute, nil, "image", "inspect", "--format", "{{.Id}} {{json .RepoDigests}}", strings.TrimSpace(string(id)))
		if err != nil {
			return x, err
		}
		if !strings.Contains(string(has), digest) && !slices.Contains(x.Services, c.Service) {
			x.Services = append(x.Services, c.Service)
			digests = append(digests, digest)
		}
	}
	slices.Sort(x.Services)
	slices.Sort(digests)
	x.Digest = strings.Join(digests, " ")
	return x, nil
}

// ---- a command in a container ----

type DockerExecParams struct {
	ID      string `json:"id"`
	Dir     string `json:"dir"`
	Command string `json:"command"`
}

type DockerExecResult struct {
	Out  string `json:"out"`
	Dir  string `json:"dir"`
	Code int    `json:"code"`
}

// handleDockerExec runs a command in a container of an app of ours. Others are
// not on offer: what they may do to the server has not been checked.
func handleDockerExec(ctx context.Context, raw json.RawMessage) (any, error) {
	var p DockerExecParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if !containerRe.MatchString(p.ID) || len(p.Command) > 8000 || strings.ContainsRune(p.Command+p.Dir, 0) {
		return nil, errors.New("bad command")
	}
	label, err := dockerRun(ctx, time.Minute, nil, "inspect", "--type", "container", "--format", `{{index .Config.Labels "com.docker.compose.project"}}`, p.ID)
	if err != nil {
		return nil, err
	}
	name, ours := strings.CutPrefix(strings.TrimSpace(string(label)), "sova-")
	if !ours || !ValidDockerApp(name) {
		return nil, errors.New("only the containers of the panel's own apps")
	}
	if _, err := os.Stat(dockerDir(name)); err != nil {
		return nil, errors.New("only the containers of the panel's own apps")
	}
	// The folder is kept between commands: each is a new shell.
	mark := "\x01sova:"
	script := `cd -- "$1" 2>/dev/null; eval "$2" 2>&1; c=$?; printf '%s%s' "$3" "$PWD"; exit $c`
	out, err := dockerRun(ctx, 150*time.Second, nil, "exec", p.ID, "sh", "-c", script, "sh", p.Dir, p.Command, mark)
	text, dir, whole := strings.Cut(string(out), mark)
	res := DockerExecResult{Out: tailText(strings.ToValidUTF8(text, "�"), 200000), Dir: dir}
	if !whole {
		res.Dir = p.Dir
	}
	if err != nil {
		if len(out) == 0 || ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
			res.Out = strings.TrimSpace(res.Out + "\n" + err.Error())
		}
		res.Code = 1
	}
	return res, nil
}

// ---- are the apps well ----

type DockerSick struct {
	Name    string `json:"name"`
	Service string `json:"service"`
	Why     string `json:"why"` // restarting, unhealthy, exited
}

var exitedRe = regexp.MustCompile(`^Exited \((\d+)\)`)

// sickDocker names the apps that do not hold. A stopped container is well,
// unless it ended with an error of its own: 137 and 143 are from being stopped.
func sickDocker(list []DockerContainer) []DockerSick {
	out := []DockerSick{}
	for _, c := range list {
		why := ""
		switch m := exitedRe.FindStringSubmatch(c.Status); {
		case c.App == "" || dockerOff(c.App):
			continue
		case c.State == "restarting" || c.State == "dead":
			why = "restarting"
		case strings.Contains(c.Status, "(unhealthy)"):
			why = "unhealthy"
		case stuckDocker(c.App, c.State):
			why = "exited"
		case c.State == "exited" && copying(c.App):
			continue
		case c.State == "exited" && m != nil && m[1] != "0" && m[1] != "137" && m[1] != "143":
			why = "exited"
		}
		if why != "" && !slices.ContainsFunc(out, func(x DockerSick) bool { return x.Name == c.App }) {
			out = append(out, DockerSick{c.App, c.Service, why})
		}
	}
	return out
}

// dockerOff: the app does not run because somebody wanted so.
func dockerOff(name string) bool {
	for _, m := range []string{dockerStopped, dockerHeld} {
		if _, err := os.Stat(filepath.Join(dockerDir(name), m)); err == nil {
			return true
		}
	}
	return false
}

func copying(name string) bool {
	_, err := os.Stat(filepath.Join(dockerDir(name), dockerCopying))
	return err == nil
}

// stuckDocker: stopped for a copy that is over, and not started again yet.
func stuckDocker(name, state string) bool {
	if state != "exited" || !copying(name) {
		return false
	}
	m, _ := dockerBusy.LoadOrStore(name, &sync.Mutex{})
	if !m.(*sync.Mutex).TryLock() {
		return false // the copy is being made
	}
	m.(*sync.Mutex).Unlock()
	return copying(name)
}

func handleDockerSick(ctx context.Context, _ json.RawMessage) (any, error) {
	if len(dockerApps()) == 0 {
		return []DockerSick{}, nil
	}
	list, err := dockerContainers(ctx)
	if err != nil {
		return nil, err
	}
	return sickDocker(list), nil
}

// handleDockerDisk measures apps: their volumes, files and copies, in bytes.
func handleDockerDisk(ctx context.Context, raw json.RawMessage) (any, error) {
	var names []string
	if err := decode(raw, &names); err != nil {
		return nil, err
	}
	out := map[string]int64{}
	for _, name := range names {
		if !ValidDockerApp(name) {
			return nil, errors.New("bad app name")
		}
		n := treeSize(filepath.Join(DockerBackups, name))
		if _, err := os.Stat(dockerDir(name)); err == nil {
			vols, err := dockerVolumes(ctx, name)
			if err != nil {
				return nil, err
			}
			n += treeSize(filepath.Join(dockerDir(name), "files"))
			for _, dir := range vols {
				n += treeSize(dir)
			}
		}
		out[name] = n
	}
	return out, nil
}
