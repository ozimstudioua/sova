package agent

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func problemOf(err error) string {
	var p *DockerProblem
	if errors.As(err, &p) {
		return p.Code
	}
	if err != nil {
		return "error: " + err.Error()
	}
	return ""
}

func TestComposeTree(t *testing.T) {
	svc := func(line string) string { return "services:\n  web:\n    image: nginx\n    " + line + "\n" }
	for _, tc := range []struct{ text, want string }{
		{svc("restart: always"), ""},
		{"version: '3.8'\nname: x\nx-note: {a: 1}\n" + svc("x-y: 1"), ""},
		{svc("ports: ['127.0.0.1:80:80']"), ""},
		{"x-base: &b\n  restart: always\nservices:\n  web:\n    <<: *b\n    image: nginx\n", ""},
		{"x-base: &b\n  privileged: true\nservices:\n  web:\n    <<: *b\n    image: nginx\n", "key"},
		{"include: [/etc/passwd]\n" + svc("restart: always"), "key"},
		{"secrets: {a: {file: /etc/shadow}}\n" + svc("restart: always"), "key"},
		{"configs: {a: {file: /etc/shadow}}\n" + svc("restart: always"), "key"},
		{svc("restart: always") + "volumes:\n  d:\n    driver_opts: {type: none, o: bind, device: /}\n", "key"},
		{svc("restart: always") + "volumes: {d: {external: true, name: other}}\n", "key"},
		{svc("restart: always") + "networks: {d: {external: true, name: host}}\n", "key"},
		{"services: {}\n", "services"}, {"services:\n  web: {restart: always}\n", "image"}, {"[1, 2]", "yaml"}, {"a: [", "yaml"}, {"", "services"},
	} {
		_, err := composeTree(tc.text)
		if got := problemOf(err); got != tc.want {
			t.Errorf("%q: %q, want %q (%v)", tc.text, got, tc.want, err)
		}
	}
	// Everything that lets a container out or makes Compose read the server's files.
	for _, key := range []string{
		"privileged: true", "pid: host", "ipc: host", "uts: host", "userns_mode: host", "cgroup_parent: x", "cgroup: host",
		"devices: ['/dev/sda:/dev/sda']", "device_cgroup_rules: ['a *:* rwm']", "env_file: /etc/shadow", "extends: {file: /etc/passwd, service: x}",
		"build: /", "volumes_from: [other]", "external_links: [x]", "runtime: x", "gpus: all", "use_api_socket: true",
		"post_start: [{command: id, privileged: true}]", "provider: {type: /bin/sh}", "secrets: [a]", "configs: [a]", "sysctls: {a: 1}",
		"oom_score_adj: -1000", "label_file: /etc/shadow", "credential_spec: {file: x}", "develop: {}", "storage_opt: {}", "isolation: x",
	} {
		if _, err := composeTree(svc(key)); problemOf(err) != "key" {
			t.Errorf("%s: %v", key, err)
		}
	}
}

func TestCheckModel(t *testing.T) {
	files := t.TempDir()
	if err := os.Mkdir(filepath.Join(files, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/", filepath.Join(files, "link")); err != nil {
		t.Fatal(err)
	}
	check := func(text string, public bool) string {
		t.Helper()
		var m composeModel
		if err := json.Unmarshal([]byte(text), &m); err != nil {
			t.Fatal(err)
		}
		_, err := checkModel(&m, "sova-app", files, public)
		return problemOf(err)
	}
	svc := func(more string) string { return `{"services":{"web":{"image":"nginx",` + more + `}}}` }
	bind := func(src string) string {
		return svc(`"volumes":[{"type":"bind","source":"` + src + `","target":"/x"}]`)
	}
	port := func(ip string) string {
		return svc(`"ports":[{"host_ip":"` + ip + `","published":"8080","target":80}]`)
	}
	for _, tc := range []struct {
		text   string
		public bool
		want   string
	}{
		{bind(files + "/data"), false, ""}, {bind(files + "/new"), false, ""},
		{bind(files + "/link"), false, "bind"}, {bind(files + "/data/link"), false, "bind"}, {bind(files), false, "bind"},
		{bind(files + "/.."), false, "bind"}, {bind("/"), false, "bind"}, {bind("/var/run/docker.sock"), false, "bind"},
		{port("127.0.0.1"), false, ""}, {port(""), false, "port_public"}, {port("0.0.0.0"), false, "port_public"}, {port(""), true, ""},
		{svc(`"ports":[{"host_ip":"127.0.0.1","target":80}]`), false, "port_random"},
		{svc(`"network_mode":"host"`), true, "network_mode"}, {svc(`"network_mode":"container:x"`), true, "network_mode"}, {svc(`"network_mode":"service:db"`), false, ""},
		{svc(`"cap_add":["SYS_ADMIN"]`), true, "cap_add"}, {svc(`"cap_add":["ALL"]`), true, "cap_add"}, {svc(`"cap_add":["NET_BIND_SERVICE"]`), false, ""},
		{svc(`"security_opt":["apparmor:unconfined"]`), true, "security_opt"}, {svc(`"security_opt":["no-new-privileges:true"]`), false, ""},
		{svc(`"deploy":{"resources":{"reservations":{"devices":[{"driver":"cdi"}]}}}`), true, "devices"},
		{svc(`"logging":{"driver":"syslog"}`), true, "logging"},
		{`{"services":{"web":{"image":"--help"}}}`, true, "image"},
		{`{"services":{"web":{"image":"x"}},"volumes":{"d":{"name":"sova-app_d"}}}`, false, ""},
		{`{"services":{"web":{"image":"x"}},"volumes":{"d":{"name":"sova-other_d"}}}`, false, "volume"},
		{`{"services":{"web":{"image":"x"}},"volumes":{"d":{"name":"sova-app_d","driver_opts":{"device":"/"}}}}`, true, "volume"},
		{`{"services":{"web":{"image":"x"}},"networks":{"d":{"name":"host"}}}`, true, "network"},
		{`{"services":{"web":{"image":"x"}},"networks":{"d":{"name":"sova-app_d","driver":"macvlan"}}}`, true, "network"},
	} {
		if got := check(tc.text, tc.public); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.text, got, tc.want)
		}
	}
}

func TestDockerEnvAndLimits(t *testing.T) {
	for _, k := range []string{"PATH", "DOCKER_HOST", "COMPOSE_FILE", "LD_PRELOAD", "A-B", "", "HTTPS_PROXY", "home"} {
		if validDockerEnv(map[string]string{k: "x"}) == nil {
			t.Error("accepted", k)
		}
	}
	if err := validDockerEnv(map[string]string{"SOVA_PORT": "1", "db_password": "a'$b\n"}); err != nil {
		t.Error(err)
	}
	tree, err := composeTree("services:\n  web:\n    image: a\n    deploy: {resources: {limits: {memory: 1g, cpus: '2'}}}\n  db: {image: b}\n")
	if err != nil {
		t.Fatal(err)
	}
	if err := fitTree(tree, map[string]DockerLimit{"web": {MemoryMB: 256}, "gone": {CPUs: 1}}, map[string]string{"db": "b@sha256:1"}); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(tree)
	if want := `{"services":{"db":{"image":"b@sha256:1"},"web":{"deploy":{"resources":{"limits":{"cpus":"2"}}},"image":"a","mem_limit":"256m"}}}`; string(b) != want {
		t.Error(string(b))
	}
	if fitTree(tree, map[string]DockerLimit{"web": {MemoryMB: 1}}, nil) == nil {
		t.Error("accepted 1 MB")
	}
	for name, ok := range map[string]bool{"n8n": true, "my-app": true, "../x": false, "a": false, "App": false, "x-": false, "": false} {
		if ValidDockerApp(name) != ok {
			t.Error(name)
		}
	}
}
