package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// What an app's compose file may ask for. Whoever controls Docker without
// limits is root on the server, and the panel is not root: so the agent takes
// only files that keep the containers inside. The keys are checked before
// Compose sees the file (include, env_file or build would read the server's
// files), the values after Compose has filled in the variables.

// DockerProblem is why a compose file is refused; the page has the words.
type DockerProblem struct {
	Code    string `json:"code"`
	Service string `json:"service,omitempty"`
	Value   string `json:"value,omitempty"`
}

func (p *DockerProblem) Error() string {
	return strings.TrimSpace(fmt.Sprintf("compose file refused: %s %s %s", p.Code, p.Service, p.Value))
}

const maxCompose = 64 << 10

var (
	dockerAppRe   = regexp.MustCompile(`^[a-z][a-z0-9-]{1,30}$`)
	dockerSvcRe   = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,62}$`)
	dockerEnvRe   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,99}$`)
	dockerChildRe = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,62}$`)

	composeTop     = []string{"services", "volumes", "networks"}
	composeService = []string{
		"image", "command", "entrypoint", "environment", "ports", "expose", "volumes", "networks", "network_mode",
		"depends_on", "restart", "healthcheck", "user", "group_add", "working_dir", "labels", "hostname", "domainname",
		"container_name", "mem_limit", "mem_reservation", "cpus", "cpu_shares", "pids_limit", "deploy", "logging",
		"ulimits", "shm_size", "tmpfs", "stop_grace_period", "stop_signal", "init", "read_only", "cap_drop", "cap_add",
		"security_opt", "extra_hosts", "dns", "dns_search", "tty", "stdin_open", "platform", "links",
	}
	composeVolume  = []string{"name", "driver", "labels"}
	composeNetwork = []string{"name", "driver", "internal", "labels", "ipam", "enable_ipv6"}
	// What Docker gives a container anyway.
	plainCaps = []string{
		"AUDIT_WRITE", "CHOWN", "DAC_OVERRIDE", "FOWNER", "FSETID", "KILL", "MKNOD", "NET_BIND_SERVICE",
		"NET_RAW", "SETFCAP", "SETGID", "SETPCAP", "SETUID", "SYS_CHROOT",
	}
)

// ValidDockerApp checks an app's name.
func ValidDockerApp(s string) bool { return dockerAppRe.MatchString(s) && !strings.HasSuffix(s, "-") }

// dockerProject is the app's Compose project, apart from what others run.
func dockerProject(name string) string { return "sova-" + name }

func validDockerEnv(env map[string]string) error {
	if len(env) > 200 {
		return &DockerProblem{Code: "env", Value: "> 200"}
	}
	for k, v := range env {
		up := strings.ToUpper(k)
		if !dockerEnvRe.MatchString(k) || up == "PATH" || up == "HOME" || strings.HasPrefix(up, "DOCKER_") ||
			strings.HasPrefix(up, "COMPOSE_") || strings.HasPrefix(up, "LD_") || strings.HasPrefix(up, "BUILDKIT_") ||
			strings.HasSuffix(up, "_PROXY") || len(v) > 8000 || strings.ContainsRune(v, 0) {
			return &DockerProblem{Code: "env", Value: k}
		}
	}
	return nil
}

// composeTree reads a compose file and refuses keys that are not on the list.
// Compose is given the tree, not the text, so both read it the same way.
func composeTree(text string) (map[string]any, error) {
	if len(text) > maxCompose {
		return nil, &DockerProblem{Code: "size"}
	}
	var tree map[string]any
	if err := yaml.Unmarshal([]byte(text), &tree); err != nil {
		return nil, &DockerProblem{Code: "yaml", Value: err.Error()}
	}
	for k := range tree {
		if k == "version" || k == "name" || strings.HasPrefix(k, "x-") {
			delete(tree, k)
		} else if !slices.Contains(composeTop, k) {
			return nil, &DockerProblem{Code: "key", Value: k}
		}
	}
	services, ok := tree["services"].(map[string]any)
	if !ok || len(services) == 0 {
		return nil, &DockerProblem{Code: "services"}
	}
	for name, v := range services {
		svc, ok := v.(map[string]any)
		if !ok || !dockerSvcRe.MatchString(name) {
			return nil, &DockerProblem{Code: "services", Service: name}
		}
		if err := onlyKeys(svc, composeService, name); err != nil {
			return nil, err
		}
		if img, _ := svc["image"].(string); strings.TrimSpace(img) == "" {
			return nil, &DockerProblem{Code: "image", Service: name}
		}
	}
	for part, keys := range map[string][]string{"volumes": composeVolume, "networks": composeNetwork} {
		if tree[part] == nil {
			delete(tree, part)
			continue
		}
		all, ok := tree[part].(map[string]any)
		if !ok {
			return nil, &DockerProblem{Code: "key", Value: part}
		}
		for name, v := range all {
			if v == nil {
				continue
			}
			m, ok := v.(map[string]any)
			if !ok {
				return nil, &DockerProblem{Code: "key", Value: part + "." + name}
			}
			if err := onlyKeys(m, keys, part+"."+name); err != nil {
				return nil, err
			}
		}
	}
	if _, err := json.Marshal(tree); err != nil {
		return nil, &DockerProblem{Code: "yaml", Value: err.Error()}
	}
	return tree, nil
}

// onlyKeys drops x- keys, which are notes, and refuses unknown ones.
func onlyKeys(m map[string]any, keys []string, where string) error {
	for k := range m {
		if strings.HasPrefix(k, "x-") {
			delete(m, k)
		} else if !slices.Contains(keys, k) {
			return &DockerProblem{Code: "key", Service: where, Value: k}
		}
	}
	return nil
}

// DockerLimit bounds one service; zero means no limit.
type DockerLimit struct {
	MemoryMB int     `json:"memory_mb"`
	CPUs     float64 `json:"cpus"`
}

// fitTree puts the panel's limits and pinned images into the tree.
func fitTree(tree map[string]any, limits map[string]DockerLimit, pins map[string]string) error {
	services := tree["services"].(map[string]any)
	for name, l := range limits {
		svc, ok := services[name].(map[string]any)
		if !ok {
			continue // the service is gone from the file
		}
		if l.MemoryMB != 0 && (l.MemoryMB < 16 || l.MemoryMB > 4<<20) || l.CPUs != 0 && (l.CPUs < 0.05 || l.CPUs > 512) {
			return &DockerProblem{Code: "limits", Service: name}
		}
		// Compose refuses two different limits for one thing.
		drop := func(key string) {
			d, _ := svc["deploy"].(map[string]any)
			r, _ := d["resources"].(map[string]any)
			if lim, ok := r["limits"].(map[string]any); ok {
				delete(lim, key)
			}
		}
		if l.MemoryMB > 0 {
			drop("memory")
			svc["mem_limit"] = strconv.Itoa(l.MemoryMB) + "m"
		}
		if l.CPUs > 0 {
			drop("cpus")
			svc["cpus"] = l.CPUs
		}
	}
	for name, ref := range pins {
		if svc, ok := services[name].(map[string]any); ok {
			svc["image"] = ref
		}
	}
	return nil
}

// composeModel is the part of `docker compose config` that is checked.
type composeModel struct {
	Services map[string]struct {
		Image       string   `json:"image"`
		NetworkMode string   `json:"network_mode"`
		CapAdd      []string `json:"cap_add"`
		SecurityOpt []string `json:"security_opt"`
		Links       []string `json:"links"`
		Logging     struct {
			Driver string `json:"driver"`
		} `json:"logging"`
		Deploy struct {
			Resources struct {
				Reservations struct {
					Devices []any `json:"devices"`
					Generic []any `json:"generic_resources"`
				} `json:"reservations"`
			} `json:"resources"`
		} `json:"deploy"`
		Ports []struct {
			HostIP    string `json:"host_ip"`
			Published string `json:"published"`
			Target    int    `json:"target"`
		} `json:"ports"`
		Volumes []struct {
			Type   string `json:"type"`
			Source string `json:"source"`
			Target string `json:"target"`
		} `json:"volumes"`
	} `json:"services"`
	Volumes map[string]struct {
		Name       string            `json:"name"`
		Driver     string            `json:"driver"`
		DriverOpts map[string]string `json:"driver_opts"`
		External   bool              `json:"external"`
	} `json:"volumes"`
	Networks map[string]struct {
		Name       string            `json:"name"`
		Driver     string            `json:"driver"`
		DriverOpts map[string]string `json:"driver_opts"`
		External   bool              `json:"external"`
	} `json:"networks"`
}

// DockerPort is a port of the server that leads to a container.
type DockerPort struct {
	Service string `json:"service"`
	IP      string `json:"ip"`
	Host    string `json:"host"`
	Target  int    `json:"target"`
}

func loopback(ip string) bool { return ip == "127.0.0.1" || ip == "::1" }

// checkModel refuses values that would let a container out: the server's
// folders, its network, more rights. files is the app's own folder.
func checkModel(m *composeModel, project, files string, public bool) ([]DockerPort, error) {
	ports := []DockerPort{}
	for name, s := range m.Services {
		bad := func(code, value string) error { return &DockerProblem{Code: code, Service: name, Value: value} }
		if s.Image == "" || strings.HasPrefix(s.Image, "-") {
			return nil, bad("image", s.Image)
		}
		if n := s.NetworkMode; n != "" && n != "none" && n != "bridge" && !strings.HasPrefix(n, "service:") {
			return nil, bad("network_mode", n)
		}
		for _, c := range s.CapAdd {
			if !slices.Contains(plainCaps, strings.TrimPrefix(strings.ToUpper(c), "CAP_")) {
				return nil, bad("cap_add", c)
			}
		}
		for _, o := range s.SecurityOpt {
			if o != "no-new-privileges" && o != "no-new-privileges:true" && o != "no-new-privileges=true" {
				return nil, bad("security_opt", o)
			}
		}
		if d := s.Logging.Driver; d != "" && d != "json-file" && d != "local" && d != "none" {
			return nil, bad("logging", d)
		}
		if r := s.Deploy.Resources.Reservations; len(r.Devices)+len(r.Generic) > 0 {
			return nil, bad("devices", "")
		}
		for _, p := range s.Ports {
			if p.Published == "" || p.Published == "0" {
				return nil, bad("port_random", strconv.Itoa(p.Target))
			}
			if !public && !loopback(p.HostIP) {
				return nil, bad("port_public", p.Published)
			}
			ports = append(ports, DockerPort{name, p.HostIP, p.Published, p.Target})
		}
		for _, v := range s.Volumes {
			switch v.Type {
			case "volume", "tmpfs":
			case "bind":
				// Only right under the app's own folder: that folder is root's and
				// no container sees it whole, so none can put a link there.
				child, ok := strings.CutPrefix(v.Source, files+"/")
				if !ok || !dockerChildRe.MatchString(child) {
					return nil, bad("bind", v.Source)
				}
				if fi, err := os.Lstat(filepath.Join(files, child)); err == nil && !fi.IsDir() {
					return nil, bad("bind", v.Source)
				} else if err != nil && !errors.Is(err, os.ErrNotExist) {
					return nil, err
				}
			default:
				return nil, bad("volume", v.Type)
			}
		}
	}
	for name, v := range m.Volumes {
		if v.External || v.Driver != "" && v.Driver != "local" || len(v.DriverOpts) > 0 || !strings.HasPrefix(v.Name, project+"_") {
			return nil, &DockerProblem{Code: "volume", Service: "volumes." + name, Value: v.Name}
		}
	}
	for name, n := range m.Networks {
		if n.External || n.Driver != "" && n.Driver != "bridge" || len(n.DriverOpts) > 0 || !strings.HasPrefix(n.Name, project+"_") {
			return nil, &DockerProblem{Code: "network", Service: "networks." + name, Value: n.Name}
		}
	}
	slices.SortFunc(ports, func(a, b DockerPort) int { return strings.Compare(a.Service+a.Host, b.Service+b.Host) })
	return ports, nil
}
