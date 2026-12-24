package panel

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"sova/internal/agent"
)

// fakeAgent answers every call with success and remembers it.
type fakeAgent struct {
	mu    sync.Mutex
	calls []agent.Request
	fail  map[string]string
	data  map[string]any                // answers of other actions
	on    func(action string, p []byte) // what happens while the agent works
}

func (f *fakeAgent) all(action string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var l []string
	for _, c := range f.calls {
		if c.Action == action {
			l = append(l, string(c.Params))
		}
	}
	return l
}

func withAgent(t *testing.T, s *Server) *fakeAgent {
	f := &fakeAgent{fail: map[string]string{}}
	sock := filepath.Join(t.TempDir(), "a.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				line, _ := bufio.NewReader(c).ReadBytes('\n')
				var q agent.Request
				_ = json.Unmarshal(line, &q)
				f.mu.Lock()
				f.calls = append(f.calls, q)
				fail, data, on := f.fail[q.Action], f.data[q.Action], f.on
				f.mu.Unlock()
				if on != nil {
					on(q.Action, q.Params)
				}
				var p struct{ Domain, Name, File string }
				_ = json.Unmarshal(q.Params, &p)
				res := agent.Response{OK: fail == "", Error: fail}
				name := map[string]string{"backup.site": "site-" + p.Domain + ".tar.gz", "backup.db": "mysql-" + p.Name + ".sql.gz", "backup.mail": "mail-" + p.Domain + ".tar.gz", "backup.encrypt": p.File + ".age"}[q.Action]
				if data != nil {
					res.Data, _ = json.Marshal(data)
				}
				if name != "" && data == nil {
					res.Data, _ = json.Marshal(agent.BackupItem{File: name, Size: 100, SHA256: "sum-" + name})
				}
				_ = json.NewEncoder(c).Encode(res)
			}()
		}
	}()
	s.agent = &agent.Client{Socket: sock}
	return f
}

// as sends a request through the real routes as a signed-in user.
func (s *Server) as(u *User, method, path, body string) (int, map[string]any) {
	mux := http.NewServeMux()
	for p, h := range map[string]http.HandlerFunc{
		"GET /backups": s.handleBackups, "POST /backups/storages": s.handleStorageSave, "PUT /backups/storages/{id}": s.handleStorageSave, "DELETE /backups/storages/{id}": s.handleStorageDelete,
		"POST /backups/plans": s.handlePlanSave, "PUT /backups/plans/{id}": s.handlePlanSave, "DELETE /backups/plans/{id}": s.handlePlanDelete, "POST /backups/plans/{id}/run": s.handlePlanRun,
		"DELETE /backups/{id}": s.handleBackupDelete, "POST /backups/{id}/restore": s.handleBackupRestore, "GET /backups/{id}/download": s.handleBackupDownload, "GET /backups/{id}/log": s.handleBackupLog,
		"POST /backups/cloud/start": s.handleCloudStart, "POST /backups/cloud/finish": s.handleCloudFinish,
	} {
		mux.HandleFunc(p, h)
	}
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxUser, u)))
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

var (
	tAdmin = &User{ID: 1, Login: "root", Role: "admin"}
	tAnna  = &User{ID: 7, Login: "anna", Role: "user"}
	tBohd  = &User{ID: 8, Login: "bohdan", Role: "user"}
)

func twoClients(t *testing.T) (*Server, *fakeAgent) {
	s := testServer(t,
		`INSERT INTO users (id, login, role, password_hash) VALUES (1, 'root', 'admin', 'x'), (7, 'anna', 'user', 'x'), (8, 'bohdan', 'user', 'x')`,
		`INSERT INTO sysusers (id, name, panel_user_id) VALUES (1, 'anna', 7), (2, 'bohdan', 8)`,
		`INSERT INTO sites (id, domain, sysuser_id, doc_root) VALUES (1, 'anna.com', 1, 'anna.com'), (2, 'bohdan.com', 2, 'bohdan.com')`,
		`INSERT INTO databases (id, engine, name, user_id) VALUES (1, 'mysql', 'anna_db', 7), (2, 'mysql', 'bohdan_db', 8), (3, 'pgsql', 'anna_pg', 7)`,
		`INSERT INTO mail_domains (id, name, user_id) VALUES (1, 'anna.com', 7), (2, 'bohdan.com', 8)`,
		`INSERT INTO backup_storages (id, name, type, config) VALUES (2, 'Secret storage', 'sftp', '{"type":"sftp","host":"backup.corp","password":"hunter22"}')`,
		`INSERT INTO backup_plans (id, name, storage_id, password) VALUES (1, 'Nightly of the server', 2, 'adminpassword')`,
	)
	s.ctx = context.Background()
	return s, withAgent(t, s)
}

func (s *Server) runTasks(t *testing.T, lane string) {
	t.Helper()
	for s.runNext(context.Background(), lane) {
	}
	rows, err := s.db.Query(`SELECT kind, error FROM tasks WHERE status = 'failed'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var k, e string
		_ = rows.Scan(&k, &e)
		t.Logf("task %s: %s", k, e)
	}
}

func backupsOf(v map[string]any) []map[string]any {
	var l []map[string]any
	for _, x := range v["backups"].([]any) {
		l = append(l, x.(map[string]any))
	}
	return l
}

// A client sees in the administrators' run their own archives and nothing
// else about it.
func TestClientSeesOwnPartOfAdminRun(t *testing.T) {
	s, f := twoClients(t)
	if code, _ := s.as(tAdmin, "POST", "/backups/plans/1/run", ""); code != 202 {
		t.Fatal(code)
	}
	s.runTasks(t, "backup")
	_, v := s.as(tAnna, "GET", "/backups", "")
	list := backupsOf(v)
	if len(list) != 1 || list[0]["by_admin"] != true {
		t.Fatalf("%v", list)
	}
	raw, _ := json.Marshal(v)
	for _, leak := range []string{"bohdan", "Secret storage", "backup.corp", "hunter22", "Nightly", "adminpassword", "sha256", "owner_gen", `"encrypted":true`} {
		if strings.Contains(string(raw), leak) {
			t.Errorf("the client sees %q: %s", leak, raw)
		}
	}
	if n := len(list[0]["items"].([]any)); n != 4 {
		t.Fatalf("%d items, 4 expected", n)
	}

	// Theirs can be restored, another's cannot even be named.
	if code, v := s.as(tAnna, "POST", "/backups/1/restore?file=site-bohdan.com.tar.gz.age", ""); code != 404 {
		t.Fatal(code, v)
	}
	if code, _ := s.as(tAnna, "GET", "/backups/1/download?file=mysql-bohdan_db.sql.gz.age", ""); code != 404 {
		t.Fatal(code)
	}
	if code, _ := s.as(tAnna, "DELETE", "/backups/1", ""); code != 404 {
		t.Fatal("a client deletes the administrators' run", code)
	}
	if code, v := s.as(tAnna, "POST", "/backups/1/restore?file=mysql-anna_db.sql.gz.age", ""); code != 202 {
		t.Fatal(code, v)
	}
	s.runTasks(t, "cbackup")
	if got := f.all("backup.restore_db"); len(got) != 1 || !strings.Contains(got[0], `"sha256":"sum-`) {
		t.Fatal(got)
	}
	if code, v := s.as(tAnna, "POST", "/backups/1/restore?file=mysql-anna_pg.sql.gz.age", ""); code != 409 || v["error"] != "restore_pg_admin" {
		t.Fatal(code, v)
	}

	// A failure does not tell where the administrators keep their copies.
	f.fail["backup.restore_mail"] = "dial tcp backup.corp:22: refused"
	if code, _ := s.as(tAnna, "POST", "/backups/1/restore?file=mail-anna.com.tar.gz.age", ""); code != 202 {
		t.Fatal(code)
	}
	s.runTasks(t, "cbackup")
	var e string
	if err := s.db.QueryRow(`SELECT error FROM tasks ORDER BY id DESC LIMIT 1`).Scan(&e); err != nil || e == "" || strings.Contains(e, "corp") {
		t.Fatalf("%q %v", e, err)
	}

	// The site goes to Bohdan: Anna's copy of it stays hers to see, but is
	// not put over his site; he does not get her old files.
	if _, err := s.db.Exec(`UPDATE sysusers SET panel_user_id = 8 WHERE id = 1; UPDATE databases SET user_id = 8 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if code, v := s.as(tAnna, "POST", "/backups/1/restore?file=site-anna.com.tar.gz.age", ""); code != 409 {
		t.Fatal(code, v)
	}
	if code, _ := s.as(tBohd, "POST", "/backups/1/restore?file=mysql-anna_db.sql.gz.age", ""); code != 404 {
		t.Fatal(code)
	}

	// A later client under the same id and login is someone else.
	if _, err := s.db.Exec(`DELETE FROM users WHERE id = 7; INSERT INTO users (id, login, role, password_hash) VALUES (7, 'anna', 'user', 'x')`); err != nil {
		t.Fatal(err)
	}
	if _, v := s.as(tAnna, "GET", "/backups", ""); len(backupsOf(v)) != 0 {
		t.Fatalf("the next client sees the last one's copies: %v", v)
	}
}

// Ownership changed between the click and the work.
func TestClientRestoreCheckedAgain(t *testing.T) {
	s, f := twoClients(t)
	s.as(tAdmin, "POST", "/backups/plans/1/run", "")
	s.runTasks(t, "backup")
	if code, v := s.as(tAnna, "POST", "/backups/1/restore?file=mysql-anna_db.sql.gz.age", ""); code != 202 {
		t.Fatal(code, v)
	}
	if _, err := s.db.Exec(`UPDATE databases SET user_id = 8 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	s.runTasks(t, "cbackup")
	if got := f.all("backup.restore_db"); len(got) != 0 {
		t.Fatal("restored over another client's database")
	}
}

func TestClientPlansAreTheirs(t *testing.T) {
	s, f := twoClients(t)
	plan := func(name string, storage int) string {
		return fmt.Sprintf(`{"name":%q,"storage_id":%d,"frequency":"daily","hour":3,"keep":50,"sites":"1,2","databases":"all","mail":"all","enabled":true}`, name, storage)
	}
	// The administrators' storage, plan and its password are out of reach.
	if code, _ := s.as(tAnna, "POST", "/backups/plans", plan("x", 2)); code != 400 {
		t.Fatal(code)
	}
	if code, _ := s.as(tAnna, "PUT", "/backups/plans/1", plan("x", 1)); code != 404 {
		t.Fatal(code)
	}
	for _, c := range [][2]string{{"DELETE", "/backups/plans/1"}, {"POST", "/backups/plans/1/run"}, {"DELETE", "/backups/storages/1"}, {"DELETE", "/backups/storages/2"}} {
		if code, _ := s.as(tAnna, c[0], c[1], ""); code != 404 {
			t.Fatal(c, code)
		}
	}
	code, v := s.as(tAnna, "POST", "/backups/plans", plan("mine", 1))
	if code != 201 {
		t.Fatal(code, v)
	}
	var keep int
	id := int(v["id"].(float64))
	_ = s.db.QueryRow(`SELECT keep FROM backup_plans WHERE id = ?`, id).Scan(&keep)
	if keep != 3 {
		t.Fatalf("%d copies on the server's disk", keep)
	}
	if code, v := s.as(tAnna, "POST", "/backups/plans", plan("second", 1)); code != 403 || v["error"] != "backup_one_local" {
		t.Fatal(code, v)
	}
	if code, _ := s.as(tBohd, "POST", fmt.Sprintf("/backups/plans/%d/run", id), ""); code != 404 {
		t.Fatal(code)
	}
	if code, _ := s.as(tAnna, "POST", fmt.Sprintf("/backups/plans/%d/run", id), ""); code != 202 {
		t.Fatal(code)
	}
	if code, _ := s.as(tAnna, "POST", fmt.Sprintf("/backups/plans/%d/run", id), ""); code != 409 {
		t.Fatal("a second copy at once", code)
	}
	s.runTasks(t, "cbackup")
	made := strings.Join(append(f.all("backup.site"), append(f.all("backup.db"), f.all("backup.mail")...)...), "\n")
	if strings.Contains(made, "bohdan") || !strings.Contains(made, "anna.com") {
		t.Fatalf("a client's copy of: %s", made)
	}
	// Only its maker sees it, and not the administrators' list.
	for u, n := range map[*User]int{tAnna: 1, tBohd: 0, tAdmin: 0} {
		if _, v := s.as(u, "GET", "/backups", ""); len(backupsOf(v)) != n {
			t.Errorf("%s: %d copies, %d expected", u.Login, len(backupsOf(v)), n)
		}
	}
	if use := s.usage(7); use.DiskBytes != 400 {
		t.Errorf("copies on the disk are not counted: %d", use.DiskBytes)
	}

	// An archive of unknown making from a client's side is not restored.
	if _, err := s.db.Exec(`UPDATE backups SET items = replace(items, 'sha256', 'x')`); err != nil {
		t.Fatal(err)
	}
	if code, v := s.as(tAnna, "POST", "/backups/1/restore?file=mysql-anna_db.sql.gz", ""); code != 409 || v["error"] != "restore_unproven" {
		t.Fatal(code, v)
	}

	// The client goes: the copy on the disk is the administrators' now.
	if _, err := s.db.Exec(`DELETE FROM users WHERE id = 7`); err != nil {
		t.Fatal(err)
	}
	if _, v := s.as(tAdmin, "GET", "/backups", ""); len(backupsOf(v)) != 1 || len(v["plans"].([]any)) != 1 {
		t.Fatal(v)
	}
}

// fakeSignIn plays the sign-in of both services.
func fakeSignIn(t *testing.T) (state *string) {
	state = new(string)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		refuse := func(code int, e string) {
			w.WriteHeader(code)
			fmt.Fprintf(w, `{"error":%q}`, e)
		}
		switch r.URL.Path {
		case "/oauth2/token":
			if r.Form.Get("code") != "good" || len(r.Form.Get("code_verifier")) < 43 {
				refuse(400, "invalid_grant")
				return
			}
			fmt.Fprint(w, `{"access_token":"a","refresh_token":"dropbox-refresh"}`)
		case "/2/users/get_current_account":
			if b, _ := io.ReadAll(r.Body); string(b) != "null" {
				t.Errorf("body %q", b)
			}
			fmt.Fprint(w, `{"account_id":"dbid:1","email":"anna@example.com"}`)
		case "/device/code":
			fmt.Fprint(w, `{"device_code":"dev","user_code":"ABCD-EFGH","verification_url":"https://evil.example/","expires_in":1800,"interval":5}`)
		case "/token":
			if r.Form.Get("client_secret") != "google-secret" {
				refuse(401, "invalid_client")
				return
			}
			switch *state {
			case "":
				refuse(428, "authorization_pending")
			case "denied":
				refuse(403, "access_denied")
			case "unticked":
				fmt.Fprint(w, `{"access_token":"a","refresh_token":"g","scope":"openid"}`)
			default:
				fmt.Fprintf(w, `{"access_token":"a","refresh_token":"google-refresh","scope":%q}`, googleScope)
			}
		case "/drive/v3/about":
			fmt.Fprintf(w, `{"user":{"permissionId":%q,"emailAddress":"anna@gmail.com"}}`, *state)
		default:
			t.Error(r.URL)
		}
	}))
	a, b, c := dropboxAPIBase, googleOAuth, googleAPIBase
	dropboxAPIBase, googleOAuth, googleAPIBase = srv.URL, srv.URL, srv.URL
	t.Cleanup(func() { srv.Close(); dropboxAPIBase, googleOAuth, googleAPIBase = a, b, c })
	return state
}

func TestCloudSignIn(t *testing.T) {
	s, f := twoClients(t)
	state := fakeSignIn(t)
	if code, v := s.as(tAnna, "POST", "/backups/cloud/start", `{"type":"dropbox"}`); code != 409 || v["error"] != "cloud_not_set_up" {
		t.Fatal(code, v)
	}
	if err := s.setSetting("cloud_apps", CloudApps{DropboxKey: "dropboxkey1", GoogleID: "1-a.apps.googleusercontent.com", GoogleSecret: "google-secret"}); err != nil {
		t.Fatal(err)
	}
	start := func(u *User, body string) map[string]any {
		t.Helper()
		code, v := s.as(u, "POST", "/backups/cloud/start", body)
		if code != 200 {
			t.Fatal(code, v)
		}
		return v
	}
	finish := func(u *User, v map[string]any, code string) (int, map[string]any) {
		key := v["key"].(string)
		if x := s.cloud.flows[key]; x != nil {
			x.next = x.next.Add(-1e12) // as if the interval had passed
		}
		return s.as(u, "POST", "/backups/cloud/finish", fmt.Sprintf(`{"key":%q,"code":%q}`, key, code))
	}

	d := start(tAnna, `{"type":"dropbox"}`)
	if !strings.HasPrefix(d["url"].(string), "https://www.dropbox.com/oauth2/authorize?") {
		t.Fatal(d)
	}
	if code, _ := finish(tBohd, d, "good"); code != 410 {
		t.Fatal("another user ends the sign-in", code)
	}
	if code, v := finish(tAnna, d, "bad"); code != 400 || v["error"] != "cloud_code_wrong" {
		t.Fatal(code, v)
	}
	if code, v := finish(tAnna, d, "good"); code != 200 || v["account"] != "anna@example.com" {
		t.Fatal(code, v)
	}
	if code, _ := finish(tAnna, d, "good"); code != 410 {
		t.Fatal("the sign-in was used twice", code)
	}

	g := start(tAnna, `{"type":"gdrive"}`)
	if g["url"] != "https://www.google.com/device" || g["code"] != "ABCD-EFGH" {
		t.Fatal(g)
	}
	if code, v := finish(tAnna, g, ""); code != 200 || v["pending"] != true {
		t.Fatal(code, v)
	}
	*state = "unticked"
	if code, v := finish(tAnna, g, ""); code != 400 || v["error"] != "cloud_no_access" {
		t.Fatal(code, v)
	}
	*state = "denied"
	if code, v := finish(tAnna, start(tAnna, `{"type":"gdrive"}`), ""); code != 400 || v["error"] != "cloud_denied" {
		t.Fatal(code, v)
	}
	*state = "one"
	code, v := finish(tAnna, start(tAnna, `{"type":"gdrive"}`), "")
	if code != 200 {
		t.Fatal(code, v)
	}
	id := int(v["id"].(float64))

	// The keys are kept and never shown; Google's secret is only used.
	st, err := s.storage(int64(id))
	if err != nil || st.Config.RefreshToken != "google-refresh" || st.Config.ClientSecret != "google-secret" || st.UserID == nil {
		t.Fatalf("%+v %v", st, err)
	}
	var cfg string
	_ = s.db.QueryRow(`SELECT config FROM backup_storages WHERE id = ?`, id).Scan(&cfg)
	if strings.Contains(cfg, "google-secret") {
		t.Fatal(cfg)
	}
	for _, u := range []*User{tAnna, tBohd, tAdmin} {
		_, v := s.as(u, "GET", "/backups", "")
		raw, _ := json.Marshal(v)
		if strings.Contains(string(raw), "refresh") && strings.Contains(string(raw), "google-refresh") || strings.Contains(string(raw), "google-secret") || strings.Contains(string(raw), "dropbox-refresh") {
			t.Errorf("%s sees the keys: %s", u.Login, raw)
		}
		if u != tAnna && strings.Contains(string(raw), "anna@gmail.com") {
			t.Errorf("%s sees Anna's account", u.Login)
		}
	}
	if code, _ := s.as(tBohd, "POST", "/backups/cloud/start", fmt.Sprintf(`{"type":"gdrive","storage_id":%d}`, id)); code != 404 {
		t.Fatal(code)
	}

	// Renaming keeps the account; another account is refused once there
	// are copies in this one.
	if code, v := s.as(tAnna, "PUT", fmt.Sprintf("/backups/storages/%d", id), `{"name":"Мій диск","config":{"type":"sftp","host":"evil.example"}}`); code != 200 {
		t.Fatal(code, v)
	}
	if st, _ := s.storage(int64(id)); st.Name != "Мій диск" || st.Type != "gdrive" || st.Config.RefreshToken != "google-refresh" {
		t.Fatalf("%+v", st)
	}
	if code, v := s.as(tAnna, "POST", "/backups/plans", fmt.Sprintf(`{"name":"cloud","storage_id":%d,"frequency":"manual","keep":7,"sites":"all","databases":"all","mail":"none"}`, id)); code != 201 {
		t.Fatal(code, v)
	} else if code, _ := s.as(tAnna, "POST", fmt.Sprintf("/backups/plans/%v/run", v["id"]), ""); code != 202 {
		t.Fatal(code)
	}
	s.runTasks(t, "cbackup")
	if p := f.all("backup.push"); len(p) != 1 || !strings.Contains(p[0], `"type":"gdrive"`) || strings.Contains(p[0], "bohdan") {
		t.Fatal(p)
	}
	again := fmt.Sprintf(`{"type":"gdrive","storage_id":%d}`, id)
	*state = "two"
	if code, v := finish(tAnna, start(tAnna, again), ""); code != 409 || v["error"] != "cloud_other_account" {
		t.Fatal(code, v)
	}
	*state = "one"
	if code, v := finish(tAnna, start(tAnna, again), ""); code != 200 {
		t.Fatal(code, v)
	}
}

// What a client's storage is dialled with says "the internet only".
func TestClientStorageIsPublicOnly(t *testing.T) {
	s, f := twoClients(t)
	body := `{"name":"x","config":{"type":"sftp","host":"example.com","user":"u","password":"p","public_only":false}}`
	if code, v := s.as(tAnna, "POST", "/backups/storages", body); code != 200 {
		t.Fatal(code, v)
	}
	if got := f.all("backup.test"); len(got) != 1 || !strings.Contains(got[0], `"public_only":true`) {
		t.Fatal(got)
	}
	_, _ = s.db.Exec(`UPDATE backup_storages SET config = replace(config, 'true', 'false')`)
	if st, err := s.storage(3); err != nil || !st.Config.PublicOnly {
		t.Fatalf("%+v %v", st, err)
	}
	if st, _ := s.storage(2); st.Config.PublicOnly {
		t.Fatal("the administrators' storage may be in their own network")
	}
}
