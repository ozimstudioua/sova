package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeDocker stands for Docker: the app works when its run.json says so, and
// every command is written down.
func fakeDocker(t *testing.T) (dir string, said func() string) {
	t.Helper()
	root, bin := t.TempDir(), t.TempDir()
	was, wasB, wasP := DockerRoot, DockerBackups, dockerPoll
	DockerRoot, DockerBackups, dockerPoll = root, t.TempDir(), time.Millisecond
	t.Cleanup(func() { DockerRoot, DockerBackups, dockerPoll = was, wasB, wasP })
	log := filepath.Join(bin, "log")
	script := `#!/bin/bash
echo "$*" >>` + log + `
case "$*" in
*" ps "*) cat ` + bin + `/ps ;;
*" up "*) grep -q good ` + root + `/app/now/run.json || { echo "does not start" >&2; exit 1; } ;;
*" config "*) echo '{"services":{}}' ;;
esac
`
	if err := os.WriteFile(bin+"/docker", []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	put(t, bin+"/ps", `{"ID":"aaaaaaaaaaaa","Service":"web","State":"running"}`+"\n"+`{"ID":"bbbbbbbbbbbb","Service":"worker","State":"exited"}`+"\n")
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	dir = filepath.Join(root, "app")
	return dir, func() string { b, _ := os.ReadFile(log); _ = os.Remove(log); return string(b) }
}

func put(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func version(t *testing.T, dir, name, text string) {
	for f, s := range map[string]string{"run.json": `{"x":"` + text + `"}`, "env.json": "{}", "app.json": "{}"} {
		put(t, filepath.Join(dir, name, f), s)
	}
}

// An agent stopped at any point of a deploy leaves a version to go back to.
func TestDeployCutShort(t *testing.T) {
	for name, left := range map[string]map[string]string{
		"not begun":             {"now": "good", "next": "bad"},
		"between the two moves": {"prev": "good", "next": "bad"},
		"before the start":      {"prev": "good", "now": "bad"},
		"and another was saved": {"prev": "good", "now": "bad", "next": "bad2"},
		"on the way back":       {"prev": "good"},
	} {
		dir, _ := fakeDocker(t)
		for v, text := range left {
			version(t, dir, v, text)
		}
		_, err := handleDockerDeploy(t.Context(), []byte(`{"name":"app"}`))
		if name != "on the way back" && (err == nil || !strings.Contains(err.Error(), "from before are back")) {
			t.Errorf("%s: %v", name, err)
		}
		b, _ := os.ReadFile(dir + "/now/run.json")
		list, _ := os.ReadDir(dir)
		if !strings.Contains(string(b), "good") || len(list) != 1 {
			t.Errorf("%s: left with %s %v", name, b, list)
		}
	}
}

// What was stopped on purpose stays stopped after a copy.
func TestCopyStartsWhatRan(t *testing.T) {
	dir, said := fakeDocker(t)
	version(t, dir, "now", "good")
	if err := startStopped(t.Context(), "app", []string{"aaaaaaaaaaaa", "cccccccccccc"}); err != nil {
		t.Fatal(err)
	}
	if got := said(); !strings.HasSuffix(got, "\nstart aaaaaaaaaaaa\n") {
		t.Fatal(got)
	}
	if err := startStopped(t.Context(), "app", []string{"aaaaaaaaaaaa", "bbbbbbbbbbbb"}); err != nil {
		t.Fatal(err)
	}
	if got := said(); !strings.HasSuffix(got, "now/run.json start\n") && !strings.HasSuffix(got, " start\n") {
		t.Fatal(got)
	}
}

// A restore that is refused leaves everything as it was.
func TestRestoreRefused(t *testing.T) {
	dir, _ := fakeDocker(t)
	src := filepath.Join(DockerBackups, "app", "20261214-100000")
	put(t, src+"/copy.json", `{"volumes":[]}`)
	empty := t.TempDir() // no compose.yaml in it
	for _, f := range []string{"app", "files"} {
		if err := tarDir(t.Context(), empty, filepath.Join(src, f+".tar.gz")); err != nil {
			t.Fatal(err)
		}
	}
	if err := restoreDocker(t.Context(), "app", "20261214-100000", nil); err == nil {
		t.Fatal("restored from nothing")
	}
	if _, err := os.Stat(dir); err == nil {
		t.Fatal("the name of a removed app is taken")
	}
	version(t, dir, "now", "good")
	if err := os.Mkdir(dir+"/files", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := restoreDocker(t.Context(), "app", "20261214-100000", nil); err == nil {
		t.Fatal("restored from nothing")
	}
	if list, _ := os.ReadDir(dir); len(list) != 2 {
		t.Fatal(list)
	}
}

func TestDockerPorts(t *testing.T) {
	port := func(ip, host string) DockerPort { return DockerPort{Service: "web", IP: ip, Host: host, Target: 80} }
	for _, x := range []struct {
		ports []DockerPort
		want  string
		port  int
	}{
		{[]DockerPort{port("127.0.0.1", "20005")}, "20005", 20005},
		{[]DockerPort{port("127.0.0.1", "8080")}, "20005", 8080}, // SOVA_PORT only in a comment
		{[]DockerPort{port("127.0.0.1", "8080"), port("", "9000")}, "9000", 9000},
		{[]DockerPort{port("127.0.0.1", "8080"), port("127.0.0.1", "9000")}, "20005", 0},
		{nil, "20005", 0},
	} {
		if n := sitePort(x.ports, x.want); n != x.port {
			t.Errorf("%v %s: %d", x.ports, x.want, n)
		}
	}
	now := []DockerPort{port("127.0.0.1", "20005")}
	if clientsPort(now, nil, []int{20005}) == nil || clientsPort(now, now, []int{20005}) != nil || clientsPort(now, nil, []int{20006}) != nil {
		t.Error("clients' ports")
	}
	fakeDocker(t)
	put(t, DockerBackups+"/gone/20261214-100000/copy.json", `{"ports":[{"host":"20005"}]}`)
	if !usedDockerPorts()[20005] {
		t.Error("the port of a removed app with a copy is given away")
	}
}
