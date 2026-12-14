package panel

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sova/internal/agent"
)

func TestDocker(t *testing.T) {
	s, f := twoClients(t)
	pub, priv, _ := ed25519.GenerateKey(nil)
	key, dir := supportPublicKey, modulesDir
	supportPublicKey, modulesDir = base64.StdEncoding.EncodeToString(pub), t.TempDir()
	defer func() { supportPublicKey, modulesDir = key, dir }()
	folder := filepath.Join(modulesDir, "docker")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "module.json"), []byte(`{"name":"docker","version":"0.1.0"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	ask := func(h http.HandlerFunc, u *User, method, path, body string, want int) string {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, "/", strings.NewReader(body))
		for k, v := range map[string]string{"name": "n8n", "action": path, "id": path} {
			r.SetPathValue(k, v)
		}
		h(w, r.WithContext(context.WithValue(r.Context(), ctxUser, u)))
		if w.Code != want {
			t.Fatalf("got %d, want %d: %s", w.Code, want, w.Body)
		}
		return w.Body.String()
	}
	act := s.docker(s.handleDockerAppAction)
	ask(act, tAdmin, "POST", "update", "", 403) // not paid
	if err := s.setSetting(licenseKey, signLicense(priv, s.panelID(), map[string]string{"docker": "2099-01-01"})); err != nil {
		t.Fatal(err)
	}
	ask(act, tAnna, "POST", "update", "", 403) // never a client's

	// What the agent refuses queues nothing.
	save := s.docker(s.handleDockerSave)
	f.data = map[string]any{"docker.save": agent.DockerSaved{Problem: &agent.DockerProblem{Code: "key", Service: "web", Value: "privileged"}}}
	if got := ask(save, tAdmin, "POST", "", `{"name":"n8n","compose":"x"}`, 400); !strings.Contains(got, "key|web|privileged") {
		t.Fatal(got)
	}
	f.data["docker.save"] = agent.DockerSaved{Port: 20000}
	s.must(t, "UPDATE sites SET mode='proxy', proxy_port=20007 WHERE id=2")
	ask(save, tAdmin, "POST", "", `{"name":"n8n","compose":"x","env":{"KEY":"s3cret"},"port":true}`, 202)
	if calls := f.all("docker.save"); !strings.Contains(calls[1], `"taken":[20007],"clients":[20007]`) || !strings.Contains(calls[1], `"new":true`) {
		t.Fatal(calls)
	}
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM tasks WHERE kind = 'docker.deploy' AND params NOT LIKE '%s3cret%'`).Scan(&n)
	if n != 1 {
		t.Fatal("no task, or the secret is in it")
	}
	ask(act, tAdmin, "POST", "update", "", 409) // one thing at a time
	s.runTasks(t, "docker")
	if len(f.all("docker.deploy")) != 1 {
		t.Fatal("not deployed")
	}
	ask(act, tAdmin, "POST", "update", "", 202)
	ask(act, tAdmin, "POST", "explode", "", 404)

	// A client's site cannot lead to a container.
	f.data["docker.ports"] = []int{20000}
	s.must(t, "UPDATE sites SET status='active'")
	for port, want := range map[string]int{"20000": 400, "3000": 200} {
		if got := ask(s.handleSiteUpdate, tAnna, "PATCH", "1", `{"mode":"proxy","proxy_port":`+port+`}`, want); want == 400 && !strings.Contains(got, "invalid_site") {
			t.Fatal(got)
		}
	}
	f.fail["docker.ports"] = "down"
	ask(s.handleSiteUpdate, tAnna, "PATCH", "1", `{"mode":"proxy","proxy_port":20001}`, 502)
}
