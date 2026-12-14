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
	"time"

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
	ask(act, tAnna, "POST", "update", "", 403) // no module for clients, no plan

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

// A client installs from the catalogue within the plan and reaches their own
// apps only.
func TestDockerClients(t *testing.T) {
	s, f := twoClients(t)
	pub, priv, _ := ed25519.GenerateKey(nil)
	key, dir, cat := supportPublicKey, modulesDir, dockerCatalogue
	supportPublicKey, modulesDir = base64.StdEncoding.EncodeToString(pub), t.TempDir()
	dockerCatalogue = func(*Server, context.Context) ([]dockerCard, error) {
		return []dockerCard{{ID: "vault", Memory: map[string]int{"app": 300}, Env: map[string]string{"OPEN": "true"}, Secret: []string{"PASS"}, Compose: []string{"services:", "  app: {}"}}}, nil
	}
	defer func() { supportPublicKey, modulesDir, dockerCatalogue = key, dir, cat }()
	folder := filepath.Join(modulesDir, "docker")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "module.json"), []byte(`{"name":"docker","version":"0.2.0","clients":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.setSetting(licenseKey, signLicense(priv, s.panelID(), map[string]string{"docker": "2099-01-01"})); err != nil {
		t.Fatal(err)
	}
	ask := func(h http.HandlerFunc, u *User, method, name, action, body string, want int) string {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, "/", strings.NewReader(body))
		for k, v := range map[string]string{"name": name, "action": action, "id": action} {
			r.SetPathValue(k, v)
		}
		s.docker(h)(w, r.WithContext(context.WithValue(r.Context(), ctxUser, u)))
		if w.Code != want {
			t.Fatalf("%s %s %s: got %d, want %d: %s", method, name, action, w.Code, want, w.Body)
		}
		return w.Body.String()
	}
	mine := dockerPrefix(tAnna.ID) + "v"
	app := func(name string) agent.DockerAppInfo {
		return agent.DockerAppInfo{Name: name, DockerApp: agent.DockerApp{SitePort: 20000, Limits: map[string]agent.DockerLimit{"app": {MemoryMB: 300}}}}
	}
	f.data = map[string]any{"docker.status": agent.DockerStatus{Apps: []agent.DockerAppInfo{app("admins")}}, "docker.save": agent.DockerSaved{Port: 20000}}

	install := `{"name":"v","app":"vault","env":{"OPEN":"false","PASS":"mine"}}`
	s.must(t, `INSERT INTO hosting_plans (id, name, sites, databases, ftp, mail_domains, mailboxes, dns_zones, cron, disk_mb) VALUES (90, 'D', 0,0,0,0,0,0,0,0)`)
	s.must(t, `UPDATE users SET plan_id = 90 WHERE id = ?`, tAnna.ID)
	ask(s.handleDockerSave, tAnna, "POST", "", "", install, 403) // none in the plan
	s.must(t, `UPDATE hosting_plans SET docker_apps = 2, docker_memory_mb = 500 WHERE id = 90`)
	ask(s.handleDockerSave, tAnna, "POST", "", "", `{"name":"v","app":""}`, 404)
	ask(s.handleDockerSave, tAnna, "POST", "", "", `{"name":"v","app":"vault","compose":"services: {}"}`, 400)

	// The name is an administrators' app's: it does not become the client's.
	f.data["docker.status"] = agent.DockerStatus{Apps: []agent.DockerAppInfo{app(mine)}}
	if got := ask(s.handleDockerSave, tAnna, "POST", "", "", install, 400); !strings.Contains(got, "exists") || s.dockerOwner(mine) != 0 {
		t.Fatal(got)
	}
	f.data["docker.status"] = agent.DockerStatus{Apps: []agent.DockerAppInfo{app("admins")}}
	ask(s.handleDockerSave, tAnna, "POST", "", "", install, 202)
	calls := f.all("docker.save")
	sent := calls[len(calls)-1]
	for _, want := range []string{`"name":"` + mine + `"`, `"OPEN":"false"`, `"memory_mb":300`, `"public":false`, `services:\n  app`} {
		if !strings.Contains(sent, want) {
			t.Errorf("no %s in %s", want, sent)
		}
	}
	if strings.Contains(sent, `"PASS":"mine"`) {
		t.Error("the client's own secret got through: " + sent)
	}
	s.runTasks(t, "docker")

	// The plan's memory is used up by the first one.
	f.data["docker.status"] = agent.DockerStatus{Apps: []agent.DockerAppInfo{app("admins"), app(mine)},
		Containers: []agent.DockerContainer{{ID: "aaaaaaaaaaaa", App: "admins"}, {ID: "bbbbbbbbbbbb", App: mine}, {ID: "cccccccccccc"}}}
	if got := ask(s.handleDockerSave, tAnna, "POST", "", "", strings.Replace(install, `"v"`, `"w"`, 1), 403); !strings.Contains(got, "docker_memory") {
		t.Fatal(got)
	}
	if got := ask(s.handleDocker, tAnna, "GET", "", "", "", 200); strings.Contains(got, "admins") || strings.Contains(got, "cccccccccccc") || !strings.Contains(got, mine) {
		t.Fatal(got)
	}
	// The same name again: refused before anything is saved.
	saves := len(f.all("docker.save"))
	if got := ask(s.handleDockerSave, tAnna, "POST", "", "", install, 400); !strings.Contains(got, "exists") || len(f.all("docker.save")) != saves {
		t.Fatal(got)
	}
	// What fits a site of theirs is said before an app is installed.
	if got := ask(s.handleDocker, tAnna, "GET", "", "", "", 200); !strings.Contains(got, `"upload_mb":256`) || !strings.Contains(got, `"memory_used":300`) {
		t.Fatal(got)
	}
	// A copy with more memory than the app has now is held to the plan too.
	big := app(mine)
	big.Copies = []agent.DockerCopy{{ID: "20261214-100000", MemoryMB: 300}, {ID: "20261214-110000", MemoryMB: 600}, {ID: "20261214-090000", MemoryMB: -1}}
	f.data["docker.status"] = agent.DockerStatus{Apps: []agent.DockerAppInfo{big}}
	if got := ask(s.handleDockerAppAction, tAnna, "POST", mine, "restore", `{"id":"20261214-110000"}`, 403); !strings.Contains(got, "docker_memory") {
		t.Fatal(got)
	}
	ask(s.handleDockerAppAction, tAnna, "POST", mine, "restore", `{"id":"20261214-090000"}`, 400) // not known
	ask(s.handleDockerAppAction, tAnna, "POST", mine, "restore", `{"id":"20261214-100000"}`, 202)
	s.runTasks(t, "docker")
	f.data["docker.status"] = agent.DockerStatus{Apps: []agent.DockerAppInfo{app("admins"), app(mine)},
		Containers: []agent.DockerContainer{{ID: "aaaaaaaaaaaa", App: "admins"}, {ID: "bbbbbbbbbbbb", App: mine}, {ID: "cccccccccccc"}}}
	// Nothing of the others' by name or by container.
	ask(s.handleDockerAppAction, tAnna, "POST", "admins", "stop", "", 404)
	ask(s.handleDockerRemove, tAnna, "DELETE", "admins", "", "", 404)
	ask(s.handleDockerApp, tAnna, "GET", "admins", "", "", 404)
	ask(s.handleDockerAppAction, tBohd, "POST", mine, "stop", "", 403)
	ask(s.handleDockerLogs, tAnna, "GET", "", "aaaaaaaaaaaa", "", 404)
	f.data["docker.logs"] = "line"
	ask(s.handleDockerLogs, tAnna, "GET", "", "bbbbbbbbbbbb", "", 200)

	// A change of settings: the open ones only, over the app's own file.
	f.data["docker.app"] = agent.DockerAppFile{DockerAppInfo: agent.DockerAppInfo{Name: mine, DockerApp: agent.DockerApp{App: "vault"}}, Compose: "own", Env: map[string]string{"OPEN": "false", "PASS": "kept"}}
	ask(s.handleDockerSave, tAnna, "PUT", mine, "", `{"env":{"OPEN":"true","PASS":"x"},"domain":"v.test"}`, 202)
	calls = f.all("docker.save")
	if sent = calls[len(calls)-1]; !strings.Contains(sent, `"OPEN":"true"`) || !strings.Contains(sent, `"PASS":"kept"`) || !strings.Contains(sent, `"compose":"own"`) || !strings.Contains(sent, "https://v.test") {
		t.Fatal(sent)
	}
	s.runTasks(t, "docker")
	if got := ask(s.handleDockerApp, tAnna, "GET", mine, "", "", 200); strings.Contains(got, "kept") || strings.Contains(got, `"own"`) {
		t.Fatal(got)
	}

	// Their own site may lead to their app, another client's may not.
	f.data["docker.ports"] = []int{20000}
	s.must(t, "UPDATE sites SET status='active'")
	site := func(u *User, id string, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest("PATCH", "/", strings.NewReader(`{"mode":"proxy","proxy_port":20000}`))
		r.SetPathValue("id", id)
		s.handleSiteUpdate(w, r.WithContext(context.WithValue(r.Context(), ctxUser, u)))
		if w.Code != want {
			t.Fatalf("site %s: %d %s", id, w.Code, w.Body)
		}
	}
	site(tAnna, "1", 200)
	site(tBohd, "2", 400)
	if _, clients, _ := s.sitePorts(mine); len(clients) != 0 {
		t.Fatal("their own site is in the way of their app", clients)
	}
	if _, clients, _ := s.sitePorts("admins"); len(clients) != 1 {
		t.Fatal(clients)
	}

	// Not paid: the apps stop with the sites, and cannot be started.
	s.holdDockerApps(tAnna.ID, "hold")
	s.runTasks(t, "docker")
	if c := f.all("docker.action"); len(c) != 1 || !strings.Contains(c[0], `"hold"`) {
		t.Fatal(c)
	}
	s.must(t, `UPDATE users SET billing_suspended = 1 WHERE id = ?`, tAnna.ID)
	ask(s.handleDockerAppAction, tAnna, "POST", mine, "start", "", 409)
	s.must(t, `UPDATE users SET billing_suspended = 0 WHERE id = ?`, tAnna.ID)

	// Deleted, with copies left: it counts again when it comes back.
	gone := app(mine)
	gone.Removed, gone.Copies = true, big.Copies
	f.data["docker.status"] = agent.DockerStatus{Apps: []agent.DockerAppInfo{gone}}
	s.must(t, `UPDATE hosting_plans SET docker_memory_mb = 100 WHERE id = 90`)
	ask(s.handleDockerAppAction, tAnna, "POST", mine, "restore", `{"id":"20261214-100000"}`, 403)
	s.must(t, `UPDATE hosting_plans SET docker_memory_mb = 0 WHERE id = 90`)
	ask(s.handleDockerAppAction, tAnna, "POST", mine, "restore", `{"id":"20261214-100000"}`, 202)
	ask(s.handleDockerSave, tAnna, "POST", "", "", strings.Replace(install, `"v"`, `"w"`, 1), 409)
	s.runTasks(t, "docker")

	// What is nowhere any more is forgotten; the client's deletion leaves the app.
	s.must(t, `INSERT INTO docker_apps (name, user_id) VALUES ('u9-old', ?)`, tAnna.ID)
	s.tidyDockerApps(t.Context())
	if s.dockerOwner("u9-old") != 0 || s.dockerOwner(mine) == 0 {
		t.Fatal("tidied wrong")
	}
	s.must(t, `DELETE FROM users WHERE id = ?`, tAnna.ID)
	if s.dockerOwner(mine) != 0 {
		t.Fatal("belongs to nobody")
	}
}

func TestDockerHealth(t *testing.T) {
	var h dockerHealth
	bad := []agent.DockerSick{{Name: "n8n", Service: "n8n", Why: "restarting"}}
	at := time.Now()
	for _, x := range []struct {
		after time.Duration
		sick  []agent.DockerSick
		want  int
	}{{0, bad, 0}, {time.Minute, nil, 0}, {2 * time.Minute, bad, 1}, {3 * time.Minute, nil, 1}, {5 * time.Minute, nil, 1}, {7 * time.Minute, nil, 0}, {8 * time.Minute, bad, 0},
		// Once, and well ever since.
		{9 * time.Minute, nil, 0}, {10 * time.Minute, nil, 0}, {11 * time.Minute, nil, 0}, {12 * time.Minute, nil, 0}} {
		if got := h.look(x.sick, at.Add(x.after)); len(got) != x.want {
			t.Errorf("after %v: %v", x.after, got)
		}
	}
}

// A new version is told of once; the next one again.
func TestDockerNewer(t *testing.T) {
	s, _ := twoClients(t)
	told := func() (n int) {
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM docker_newer WHERE told = 1`).Scan(&n)
		return n
	}
	see := func(digest string) { s.dockerNewer([]agent.DockerNewer{{Name: "n8n", Digest: digest}}) }
	see("")
	if told() != 0 {
		t.Fatal("nothing is new")
	}
	see("sha256:a")
	see("sha256:a")
	if told() != 1 {
		t.Fatal("not told")
	}
	s.must(t, `CREATE TRIGGER again BEFORE UPDATE OF told ON docker_newer WHEN NEW.told = 1 AND OLD.told = 0 BEGIN INSERT INTO settings (key, value) VALUES ('told_again', '1'); END`)
	see("sha256:a")
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM settings WHERE key = 'told_again'`).Scan(&n)
	if n != 0 {
		t.Fatal("told twice")
	}
	see("sha256:b")
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM settings WHERE key = 'told_again'`).Scan(&n)
	if n != 1 {
		t.Fatal("the next version is not told of")
	}
}

// A plan copies the chosen apps, a failed one makes it partial, and a restore
// takes only what the panel knows the sum of.
func TestDockerInBackups(t *testing.T) {
	s, f := twoClients(t)
	f.data = map[string]any{
		"docker.status": agent.DockerStatus{Apps: []agent.DockerAppInfo{{Name: "a1", Started: true}, {Name: "b1", Started: true}, {Name: "c1"}}},
		"backup.docker": agent.BackupItem{File: "docker-a1.tar", Size: 5, SHA256: "abc"},
	}
	s.must(t, `INSERT INTO backup_plans (id, name, storage_id, frequency, hour, weekday, keep, sites, databases, mail, enabled, docker) SELECT 70, 'apps', MIN(id), 'manual', 0, 0, 1, 'none', 'none', 'none', 1, 'a1,c1' FROM backup_storages`)
	var gen string
	_ = s.db.QueryRow(`SELECT gen FROM backup_plans WHERE id = 70`).Scan(&gen)
	if err := s.taskBackupRun(t.Context(), `{"plan_id":70,"gen":"`+gen+`"}`, t.Logf); err != nil {
		t.Fatal(err)
	}
	if c := f.all("backup.docker"); len(c) != 1 || !strings.Contains(c[0], `"a1"`) {
		t.Fatal(c)
	}
	var id int64
	_ = s.db.QueryRow(`SELECT MAX(id) FROM backups`).Scan(&id)
	b, err := s.visibleBackup(tAdmin, id)
	if err != nil || len(b.Items) != 1 || b.Items[0].App != "a1" {
		t.Fatal(b, err)
	}
	if _, _, code, _ := s.restoreCheck(b, &b.Items[0], nil); code != "" {
		t.Error(code)
	}
	if _, _, code, _ := s.restoreCheck(b, &b.Items[0], tAnna); code == "" {
		t.Error("a client restores from the administrators' copy")
	}
	// The name is a client's now: the administrators' data does not come to them.
	s.must(t, `INSERT INTO docker_apps (name, user_id) VALUES ('a1', ?)`, tAnna.ID)
	if _, _, code, _ := s.restoreCheck(b, &b.Items[0], nil); code != "restore_app_changed" {
		t.Error(code)
	}
	b.Items[0].OwnerGen = s.userGenOf(tAnna.ID)
	if _, _, code, _ := s.restoreCheck(b, &b.Items[0], nil); code != "" {
		t.Error(code)
	}
	b.Items[0].SHA256 = ""
	if _, _, code, _ := s.restoreCheck(b, &b.Items[0], nil); code == "" {
		t.Error("an archive of unknown origin")
	}
	for sel, want := range map[string]bool{"all": true, "none": true, "a1,b-2": true, "": false, "a,,b": false, "../x": false} {
		if validDockerSel(sel) != want {
			t.Error(sel)
		}
	}
}
