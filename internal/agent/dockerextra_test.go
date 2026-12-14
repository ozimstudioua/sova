package agent

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A copy in a backup plan goes through the archive and back whole.
func TestDockerBackupArchive(t *testing.T) {
	dir, _ := fakeDocker(t)
	version(t, dir, "now", "good")
	put(t, dir+"/now/compose.yaml", "services:\n  web:\n    image: good\n")
	put(t, dir+"/files/data/a.txt", "kept")
	src := filepath.Join(t.TempDir(), "copy")
	if err := copyDockerTo(t.Context(), "app", "plan", src); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "docker-app.tar")
	if out, err := run(t.Context(), 0x7fffffffff, "tar", "--remove-files", "-C", src, "-cf", archive, "."); err != nil {
		t.Fatal(string(out))
	}
	out, err := run(t.Context(), 0x7fffffffff, "tar", "-tf", archive)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range strings.Fields(string(out)) {
		if f = strings.TrimPrefix(f, "./"); f != "" && !dockerCopyFileRe.MatchString(f) {
			t.Errorf("a restore would refuse %s", f)
		}
	}
	if !ValidBackupFile("docker-app.tar") || !ValidBackupFile("docker-app.tar.age") || ValidBackupFile("docker-../x.tar") {
		t.Error("the archive's name")
	}
	// What no copy was made of is not restored.
	for _, p := range []string{`{"name":"app","file":"docker-other.tar","run":"20261214-100000-x","sha256":"x"}`, `{"name":"app","file":"docker-app.tar","run":"20261214-100000-x"}`} {
		if _, err := handleRestoreDocker(t.Context(), []byte(p)); err == nil {
			t.Errorf("restored %s", p)
		}
	}
}

func TestImageRef(t *testing.T) {
	for in, want := range map[string]string{
		"nginx":                       "docker.io library/nginx latest",
		"louislam/uptime-kuma:2":      "docker.io louislam/uptime-kuma 2",
		"ghcr.io/a/b/c:v1":            "ghcr.io a/b/c v1",
		"registry.test:5000/x":        "registry.test:5000 x latest",
		"docker.io/valkey/valkey:9":   "docker.io valkey/valkey 9",
		"nginx@sha256:0123456789abcd": "  ",
	} {
		h, r, tag, _ := imageRef(in)
		if got := h + " " + r + " " + tag; got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}

// A registry is asked for a token the way it says, with the saved sign-in.
func TestRegistryDigest(t *testing.T) {
	was, wasL := registryHTTP, dockerLogins
	dockerLogins = t.TempDir()
	defer func() { registryHTTP, dockerLogins = was, wasL }()
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/token":
			if u, p, _ := r.BasicAuth(); u != "me" || p != "secret" || r.URL.Query().Get("scope") != "repository:a/b:pull" {
				w.WriteHeader(401)
				return
			}
			_, _ = w.Write([]byte(`{"token":"T"}`))
		case r.Header.Get("Authorization") != "Bearer T":
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+srv.URL+`/token",service="s",scope="repository:a/b:pull"`)
			w.WriteHeader(401)
		case r.URL.Path == "/v2/a/b/manifests/v1":
			w.Header().Set("Docker-Content-Digest", "sha256:new")
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	registryHTTP = srv.Client()
	host := strings.TrimPrefix(srv.URL, "https://")
	if _, err := registryDigest(t.Context(), host+"/a/b:v1"); err == nil {
		t.Error("no sign-in, and an answer")
	}
	put(t, dockerLogins+"/config.json", `{"auths":{"`+host+`":{"auth":"bWU6c2VjcmV0"}}}`)
	if d, err := registryDigest(t.Context(), host+"/a/b:v1"); err != nil || d != "sha256:new" {
		t.Error(d, err)
	}
	if _, err := registryDigest(t.Context(), host+"/a/b:v2"); err == nil {
		t.Error("a tag that is not there")
	}
	// The password is never given back.
	out, _ := handleDockerLogins(context.Background(), nil)
	if b, _ := json.Marshal(out); strings.Contains(string(b), "secret") || !strings.Contains(string(b), `"user":"me"`) {
		t.Error(string(b))
	}
}

func TestSickDocker(t *testing.T) {
	dir, _ := fakeDocker(t)
	c := func(app, state, status string) DockerContainer {
		return DockerContainer{App: app, Service: "web", State: state, Status: status}
	}
	for _, x := range []struct {
		c    DockerContainer
		want string
	}{
		{c("app", "running", "Up 2 hours (healthy)"), ""},
		{c("app", "running", "Up 2 hours (unhealthy)"), "unhealthy"},
		{c("app", "restarting", "Restarting (1) 5 seconds ago"), "restarting"},
		{c("app", "exited", "Exited (0) 1 hour ago"), ""},
		{c("app", "exited", "Exited (143) 1 hour ago"), ""},
		{c("app", "exited", "Exited (1) 1 hour ago"), "exited"},
		{c("", "restarting", "Restarting (1) 5 seconds ago"), ""}, // somebody else's
	} {
		got := ""
		if l := sickDocker([]DockerContainer{x.c}); len(l) > 0 {
			got = l[0].Why
		}
		if got != x.want {
			t.Errorf("%s: %q", x.c.Status, got)
		}
	}
	put(t, dir+"/"+dockerStopped, "")
	if len(sickDocker([]DockerContainer{c("app", "exited", "Exited (1) 1 hour ago")})) > 0 {
		t.Error("stopped on purpose")
	}
}

// What its owner had stopped does not start with their payment.
func TestHoldDocker(t *testing.T) {
	dir, said := fakeDocker(t)
	version(t, dir, "now", "good")
	act := func(a string) string {
		_, err := handleDockerAction(t.Context(), []byte(`{"name":"app","action":"`+a+`"}`))
		if err != nil && a != "release" { // the stand-in has a container that never runs
			t.Fatal(a, err)
		}
		return said()
	}
	act("stop")
	if got := act("hold") + act("release"); got != "" {
		t.Fatal(got)
	}
	_ = os.Remove(dir + "/" + dockerStopped)
	if got := act("hold"); !strings.Contains(got, " stop") {
		t.Fatal(got)
	}
	if got := act("release"); !strings.Contains(got, " up ") {
		t.Fatal(got)
	}
	if dockerOff("app") {
		t.Fatal("still held")
	}
}

func TestDockerExecOwn(t *testing.T) {
	dir, _ := fakeDocker(t)
	// The stand-in says no project: not a container of ours.
	if _, err := handleDockerExec(t.Context(), []byte(`{"id":"aaaaaaaaaaaa","command":"id"}`)); err == nil {
		t.Fatal("ran in a container that is not the panel's")
	}
	version(t, dir, "now", "good")
	bin := t.TempDir()
	put(t, bin+"/docker", "#!/bin/bash\nif [ $1 = inspect ]; then echo sova-app; else shift 2; exec \"$@\"; fi\n")
	_ = os.Chmod(bin+"/docker", 0o755)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	// dockerRun has a PATH of its own, but the program is found by the agent's.
	run := func(dir, cmd string) DockerExecResult {
		b, _ := json.Marshal(DockerExecParams{ID: "aaaaaaaaaaaa", Dir: dir, Command: cmd})
		out, err := handleDockerExec(t.Context(), b)
		if err != nil {
			t.Fatal(err)
		}
		return out.(DockerExecResult)
	}
	if r := run("/usr", "cd bin; echo it\\'s; echo bad >&2"); r.Dir != "/usr/bin" || r.Out != "it's\nbad\n" && r.Out != "it's\nbad" || r.Code != 0 {
		t.Errorf("%+v", r)
	}
	if r := run("/usr", "echo no; false"); r.Dir != "/usr" || !strings.HasPrefix(r.Out, "no") || r.Code == 0 {
		t.Errorf("%+v", r)
	}
	if r := run("/usr", "exit 3"); r.Dir != "/usr" || r.Code == 0 {
		t.Errorf("%+v", r)
	}
}

// An app stopped for a copy comes back even when Docker was not up for it, and
// is reported until then.
func TestResumeAfterCopy(t *testing.T) {
	dir, said := fakeDocker(t)
	version(t, dir, "now", "good")
	put(t, dir+"/copying", `["aaaaaaaaaaaa"]`)
	down := []DockerContainer{{App: "app", Service: "web", State: "exited", Status: "Exited (143) 1 hour ago"}}
	unlock := lockDocker("app")
	if len(sickDocker(down)) != 0 {
		t.Error("ill while it is copied")
	}
	unlock()
	if len(sickDocker(down)) != 1 {
		t.Error("down after the copy, and nobody is told")
	}
	log := slog.New(slog.DiscardHandler)
	path := os.Getenv("PATH")
	t.Setenv("PATH", t.TempDir()) // no Docker
	resumeDocker(t.Context(), log)
	if !copying("app") {
		t.Fatal("given up")
	}
	t.Setenv("PATH", path)
	resumeDocker(t.Context(), log)
	if copying("app") || !strings.Contains(said(), "start aaaaaaaaaaaa") {
		t.Fatal("not started")
	}
}

// A copy of an app does not go over another one that took its name.
func TestSameDocker(t *testing.T) {
	dir, _ := fakeDocker(t)
	if err := sameDocker("app", "one"); err != nil {
		t.Error("the name is free:", err)
	}
	version(t, dir, "now", "good")
	markDocker("app")
	id := dockerAppInfo("app").ID
	if id == "" || dockerID("app") != id {
		t.Fatal("no lasting ID")
	}
	if err := sameDocker("app", id); err != nil {
		t.Error(err)
	}
	for _, other := range []string{"", "one"} {
		if sameDocker("app", other) == nil {
			t.Errorf("%q goes over another app", other)
		}
	}
	p := `{"name":"app","app_id":"one","file":"docker-app.tar","run":"20261214-100000-x","sha256":"x"}`
	if _, err := handleRestoreDocker(t.Context(), []byte(p)); err == nil || !strings.Contains(err.Error(), "another app") {
		t.Error(err)
	}
}

// An older copy does not say what memory the app may use; its settings do.
func TestMeasureCopies(t *testing.T) {
	dir, _ := fakeDocker(t)
	version(t, dir, "now", "good")
	put(t, dir+"/now/app.json", `{"limits":{"a":{"memory_mb":700},"b":{"memory_mb":300}}}`)
	for _, id := range []string{"20261214-100000", "20261214-110000"} {
		put(t, dockerCopyDir("app", id)+"/copy.json", `{"why":"manual","volumes":["x"]}`)
	}
	if err := tarDir(t.Context(), dir+"/now", dockerCopyDir("app", "20261214-100000")+"/app.tar.gz"); err != nil {
		t.Fatal(err)
	}
	measureCopies(t.Context())
	c := dockerCopies("app")
	if len(c) != 2 || c[0].MemoryMB != -1 || c[1].MemoryMB != 1000 || c[1].Why != "manual" {
		t.Fatal(c)
	}
	if left, _ := filepath.Glob(dockerCopyDir("app", "*") + "/.app*"); len(left) != 0 {
		t.Error(left)
	}
}
