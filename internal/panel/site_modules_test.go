package panel

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sova/internal/agent"
)

func TestSiteModules(t *testing.T) {
	s, f := twoClients(t)
	pub, priv, _ := ed25519.GenerateKey(nil)
	key, dir := supportPublicKey, modulesDir
	supportPublicKey, modulesDir = base64.StdEncoding.EncodeToString(pub), t.TempDir()
	defer func() { supportPublicKey, modulesDir = key, dir }()
	grants := map[string]string{}
	for _, name := range []string{"analytics", "speed", "wordpress", "diskanalyzer", "cloudflare", "dbdoctor", "siteaudit"} {
		grants[name] = "2099-01-01"
		folder := filepath.Join(modulesDir, name)
		if err := os.Mkdir(folder, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, "module.json"), []byte(`{"name":"`+name+`","version":"0.1.0","clients":true}`), 0644); err != nil {
			t.Fatal(err)
		}
	}
	s.must(t, "INSERT INTO hosting_plans(id,name,wordpress,analytics,speed,diskanalyzer,cloudflare,dbdoctor,siteaudit) VALUES(1,'pro',1,1,1,1,1,1,1)")
	s.must(t, "UPDATE users SET plan_id=1 WHERE id=7")
	s.must(t, "UPDATE sites SET status='active',enabled=1,mode='php_fpm'")
	ask := func(h http.HandlerFunc, u *User, id, body string, want int) string {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest("PUT", "/", strings.NewReader(body))
		r.SetPathValue("id", id)
		h(w, r.WithContext(context.WithValue(r.Context(), ctxUser, u)))
		if w.Code != want {
			t.Fatalf("got %d, want %d: %s", w.Code, want, w.Body)
		}
		return w.Body.String()
	}
	f.data = map[string]any{"fs": map[string]int{"size": 42}}
	usage := func(u *User, owner string, want int) {
		t.Helper()
		r := httptest.NewRequest("GET", "/?path=www", nil)
		r.SetPathValue("owner", owner)
		w := httptest.NewRecorder()
		s.handleFileUsage(w, r.WithContext(context.WithValue(r.Context(), ctxUser, u)))
		if w.Code != want || want == 200 && !strings.Contains(w.Body.String(), `"usage":{"size":42}`) {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	usage(tAnna, "anna", 403)
	report := s.siteReport("analytics")
	ask(report, tAnna, "1", "", 403)
	if err := s.setSetting(licenseKey, signLicense(priv, s.panelID(), grants)); err != nil {
		t.Fatal(err)
	}
	s.must(t, "INSERT INTO dns_zones(name,user_id,status) VALUES('anna.com',7,'active'),('bohdan.com',8,'active')")
	client, err := scanUser(s.db.QueryRow("SELECT " + userCols + " FROM users WHERE id=7"))
	if err != nil {
		t.Fatal(err)
	}
	checkSync := func(name string, want bool) {
		t.Helper()
		snap, err := s.cfSnapshot(t.Context(), cfBinding{User: client.ID, Since: client.CreatedAt, Name: name})
		if err != nil || (snap.Identity != "") != want {
			t.Fatalf("sync %s: %+v %v", name, snap, err)
		}
	}
	checkSync("anna.com", true)
	checkSync("bohdan.com", false)
	client.Impersonator = "root"
	checkCloudflare := func(want bool) {
		t.Helper()
		visible := false
		for _, m := range s.activeModules(client) {
			if m.Name == "cloudflare" {
				visible = true
			}
		}
		if visible != want || s.moduleAllowed(client, "cloudflare") != want {
			t.Fatalf("impersonated Cloudflare menu and API should both allow access: %v", want)
		}
	}
	checkCloudflare(true)
	client.Cloudflare = "off"
	checkCloudflare(false)
	client.Cloudflare = ""
	s.must(t, "UPDATE hosting_plans SET cloudflare=0 WHERE id=1")
	checkCloudflare(false)
	client.Cloudflare = "on"
	checkCloudflare(true)
	client.Guest = true
	checkCloudflare(false)
	checkSync("anna.com", false)
	s.must(t, "UPDATE hosting_plans SET cloudflare=1 WHERE id=1")
	usage(tAnna, "bohdan", 404)
	usage(tBohd, "bohdan", 403)
	usage(tAnna, "anna", 200)
	s.must(t, "UPDATE sysusers SET disk_bytes=72 WHERE name='anna'")
	s.must(t, "INSERT INTO sysusers(name,panel_user_id,disk_bytes) VALUES('anna2',7,10),('orphan',NULL,4)")
	s.must(t, "UPDATE databases SET disk_bytes=13 WHERE user_id=7")
	for _, tc := range []struct {
		u       *User
		handler http.HandlerFunc
		code    int
		want    string
	}{
		{tAnna, s.handleServerUsage, 403, "forbidden"},
		{tAnna, s.handleDiskAnalyzer, 200, `"admin":false`},
		{tAdmin, s.handleDiskAnalyzer, 200, `"admin":true`},
	} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/", nil)
		tc.handler(w, r.WithContext(context.WithValue(r.Context(), ctxUser, tc.u)))
		if w.Code != tc.code || !strings.Contains(w.Body.String(), tc.want) || tc.u == tAnna && strings.Contains(w.Body.String(), "bohdan") {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	accounts, err := s.diskAccounts()
	if err != nil || len(accounts) != 4 || accounts[0].Login != "anna" || accounts[0].DB != 26 || len(accounts[0].Owners) != 2 || accounts[0].Owners[0].Size != 72 || accounts[3].Owners[0].Name != "orphan" {
		t.Fatal(accounts, err)
	}
	// Processes: an administrator's only, with the site and its client named.
	s.must(t, "UPDATE sysusers SET panel_user_id=7 WHERE name='anna'")
	f.mu.Lock()
	f.data["process.list"] = map[string]any{"at": 5.5, "list": []map[string]any{
		{"pid": 10, "name": "php-fpm8.3", "user": "anna", "owner": "anna", "site": 1, "kind": "site"},
		{"pid": 11, "name": "python3 bot.py", "user": "anna", "kind": "system"},
		{"pid": 12, "name": "nginx", "user": "www-data", "kind": "web"},
	}}
	f.data["process.action"] = map[string]any{"done": []string{"nginx (12)"}}
	f.mu.Unlock()
	ask(s.handleProcesses, tAnna, "1", "", 403)
	ask(s.handleProcessInfo, tAnna, "1", "", 403)
	ask(s.handleLoadHistory, tAnna, "1", "", 403)
	ask(s.handleLoadHistory, tAdmin, "1", "", 400)
	base := time.Now().Unix()/3600*3600 - 3600
	for i, cpu := range []float64{10, 50} {
		if err := s.saveLoad(base+int64(i)*60, []loadRow{{group: loadTotal, cpu: 100}, {group: loadGroup{"site", "anna.com"}, cpu: cpu, top: "php"}}); err != nil {
			t.Fatal(err)
		}
	}
	hw := httptest.NewRecorder()
	hr := httptest.NewRequest("GET", fmt.Sprintf("/?by=cpu&from=%d&to=%d", base, base+300), nil)
	s.handleLoadHistory(hw, hr.WithContext(context.WithValue(hr.Context(), ctxUser, tAdmin)))
	var hist struct {
		Step   int64
		Total  loadSeries
		Groups []loadSeries
	}
	if err := json.Unmarshal(hw.Body.Bytes(), &hist); err != nil || hist.Step != 60 || len(hist.Groups) != 1 || len(hist.Total.Values) != 5 || hist.Total.Values[2] != nil ||
		hist.Groups[0].Avg != 30 || hist.Groups[0].Peak != 50 || hist.Groups[0].PeakAt != base+60 || hist.Groups[0].Top != "php" || *hist.Groups[0].Values[1] != 50 {
		t.Fatal(hw.Body.String(), err)
	}
	ask(s.handleProcessAction, tAnna, "1", `{"action":"kill","list":[{"pid":12,"start":1}]}`, 403)
	pw := httptest.NewRecorder()
	pr := httptest.NewRequest("GET", "/", nil)
	s.handleProcesses(pw, pr.WithContext(context.WithValue(pr.Context(), ctxUser, tAdmin)))
	var procs struct {
		At   float64
		List []processRow
	}
	if err := json.Unmarshal(pw.Body.Bytes(), &procs); err != nil || procs.At != 5.5 || len(procs.List) != 3 ||
		procs.List[0].Domain != "anna.com" || procs.List[0].Login != "anna" || procs.List[1].Kind != "site" || procs.List[1].Owner != "anna" || procs.List[2].Login != "" {
		t.Fatal(pw.Body.String(), err)
	}
	ask(s.handleProcessAction, tAdmin, "1", `{"action":"hup","list":[{"pid":12,"start":1}]}`, 400)
	ask(s.handleProcessAction, tAdmin, "1", `{"action":"kill","list":[{"pid":0,"start":1}]}`, 400)
	if len(f.all("process.action")) != 0 {
		t.Fatal("a forbidden action reached the agent")
	}
	ask(s.handleProcessAction, tAdmin, "1", `{"action":"kill","list":[{"pid":12,"start":1}]}`, 200)
	var target string
	if err := s.db.QueryRow("SELECT target FROM audit WHERE action='process.kill'").Scan(&target); err != nil || target != "nginx (12)" {
		t.Fatal(target, err)
	}
	ask(s.handleSiteAudit, tAnna, "2", "", 404)
	ask(s.handleSiteAudit, tBohd, "2", "", 403)
	ask(s.handleDBDoctor, tAnna, "2", "", 404)
	ask(s.handleDBDoctor, tBohd, "2", "", 403)
	if len(f.all("db.doctor")) != 0 {
		t.Fatal("unauthorized database sample")
	}
	ask(report, tAnna, "2", "", 404)
	ask(report, tBohd, "2", "", 403)
	ask(s.handleSpeed, tAnna, "2", `{"days":1,"gzip":true}`, 404)
	ask(s.handleMeter, tAnna, "2", `{"enabled":true}`, 404)
	ask(s.handleMeter, tBohd, "2", `{"enabled":true}`, 403)
	ask(s.handleSpeed, tAnna, "1", `{"days":7,"gzip":true,"ttl":900}`, 400)
	ask(s.handleSpeed, tAnna, "1", `{"days":8,"gzip":true}`, 400)
	if len(f.all("site.log")) != 0 {
		t.Fatal("forbidden log access")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/report" || r.Header.Get("X-Sova-License") == "" || r.Header.Get("X-Sova-User") == "" {
			t.Error("incorrect report request")
		}
		var in struct {
			Domain string
			HTTPS  bool
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if in.HTTPS { // the site has no certificate, whatever its settings ask for
			t.Error("HTTPS is asked of a site without a certificate")
		}
		if in.Domain == "anna.com" && r.Header.Get("X-Sova-User") == "7" {
			_, _ = w.Write([]byte(`{"Pages":[{"Status":200,"Path":"/"}],"Issues":[],"Snapshot":{"URL":"https://anna.com/","Files":{"never-stored":"body"}}}`))
			return
		}
		json.NewEncoder(w).Encode(map[string]int{"views": 3})
	}))
	defer server.Close()
	moduleTransports.Store("analytics", &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", server.Listener.Addr().String())
	}})
	defer moduleTransports.Delete("analytics")
	transport, _ := moduleTransports.Load("analytics")
	moduleTransports.Store("siteaudit", transport)
	defer moduleTransports.Delete("siteaudit")
	auditor, err := scanUser(s.db.QueryRow("SELECT " + userCols + " FROM users WHERE id=7"))
	if err != nil {
		t.Fatal(err)
	}
	checkAudit := func(method, body string, code int) string {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, "/", strings.NewReader(body))
		r.SetPathValue("id", "1")
		s.handleSiteAudit(w, r.WithContext(context.WithValue(r.Context(), ctxUser, auditor)))
		if w.Code != code || strings.Contains(w.Body.String(), "never-stored") {
			t.Fatal(w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	checkAudit("POST", `{"Limit":30,"Path":"//example.net/"}`, 400)
	f.mu.Lock()
	f.data["site.inspect"] = agent.BrowserResult{Status: "ok", Views: []agent.BrowserView{{Width: 390, Shot: "fake"}}}
	f.mu.Unlock()
	s.must(t, "UPDATE sites SET force_https=1 WHERE id=1")
	checkAudit("POST", `{"Limit":10,"Path":"/","Weekly":true}`, 200)
	if !strings.Contains(checkAudit("GET", "", 200), `"Weekly":true`) {
		t.Fatal("schedule not saved")
	}
	checkAudit("POST", `{"Limit":10,"Path":"/","Weekly":true}`, 200)
	if !strings.Contains(checkAudit("GET", "", 200), `"Previous":[`) {
		t.Fatal("no comparison")
	}
	checkAudit("PUT", `{"Weekly":false}`, 200)
	if other, err := s.lastAudit(1, 8); err != nil || other.Report != nil {
		t.Fatal(other, err)
	}
	if own, err := s.lastAudit(1, 7); err != nil || own.Options.Weekly || own.Next != 0 || own.Report == nil {
		t.Fatal(own, err)
	}
	moduleTransports.Store("dbdoctor", transport)
	defer moduleTransports.Delete("dbdoctor")
	ask(s.handleDBDoctor, tAnna, "1", "", 200)
	if calls := f.all("db.doctor"); len(calls) != 1 || !strings.Contains(calls[0], "anna_db") || !strings.Contains(calls[0], `"admin":false`) {
		t.Fatal(calls)
	}
	if !strings.Contains(ask(report, tAnna, "1", "", 200), `"account":"anna"`) {
		t.Fatal("wrong client")
	}
	if !strings.Contains(ask(report, tAdmin, "2", "", 200), `"account":"bohdan"`) {
		t.Fatal("admin cannot see second client's account")
	}
	// A short period is asked by its time, a long one by the newest records.
	for _, days := range []int64{1, 30} {
		end := time.Now().Unix()
		start, step := end-days*86400, map[int64]int64{1: 3600, 30: 86400}[days]
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", fmt.Sprintf("/?start=%d&end=%d&step=%d", start, end, step), nil)
		r.SetPathValue("id", "1")
		report(w, r.WithContext(context.WithValue(r.Context(), ctxUser, tAnna)))
		var p agent.SiteLogParams
		asked := f.all("site.log")
		if err := json.Unmarshal([]byte(asked[len(asked)-1]), &p); err != nil || w.Code != 200 {
			t.Fatal(err, w.Code)
		}
		if days == 1 && (p.Start != start-86400 || p.Whole != start || p.End != end) || days == 30 && (p.Start != 0 || !p.History) {
			t.Fatalf("%d days: %+v", days, p)
		}
	}
	if logs := f.all("site.log"); len(logs) != 4 || !strings.Contains(logs[0], "anna.com") || !strings.Contains(logs[1], "bohdan.com") {
		t.Fatal(logs)
	}
	ask(s.handleMeter, tAnna, "1", `{"enabled":true}`, 202)
	s.must(t, "UPDATE sites SET status='active' WHERE id=1")
	ask(s.handleSpeed, tAnna, "1", `{"days":7,"gzip":true,"ttl":60,"all":true,"opcache":true}`, 202)
	spec, err := s.siteSpec(1)
	if err != nil || !spec.SpeedGzip || spec.SpeedDays != 7 || !spec.AnalyticsMeter || !spec.AnalyticsInsert || !spec.PageCache() || !spec.SpeedAll || spec.PHP.Ini["opcache.enable"] != "1" || len(spec.SpeedEpoch) != 32 {
		t.Fatal(spec, err)
	}
	ask(s.handleUserUpdate, tAdmin, "7", `{"dbdoctor":"off","siteaudit":"off","cloudflare":"off","diskanalyzer":"off","speed":"off","analytics":"off","wordpress":"off"}`, 200)
	ask(s.handleUserUpdate, tAdmin, "8", `{"dbdoctor":"on","siteaudit":"on","cloudflare":"on","diskanalyzer":"on","speed":"on","analytics":"on","wordpress":"on"}`, 200)
	checkSync("anna.com", false)
	ask(s.handleUserUpdate, tAdmin, "8", `{"cloudflare":"all"}`, 400)
	ask(s.handleUserUpdate, tAdmin, "8", `{"speed":"all"}`, 400)
	for _, id := range []int{7, 8} {
		u, err := scanUser(s.db.QueryRow("SELECT "+userCols+" FROM users WHERE id=?", id))
		if err != nil {
			t.Fatal(err)
		}
		for name := range grants {
			if s.mayUse(u, agent.ModuleInfo{Name: name, Clients: true}) != (id == 8) {
				t.Fatal("wrong override", id, name)
			}
		}
	}
}

func TestFreeInstallWithoutPurchase(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	oldKey := supportPublicKey
	supportPublicKey = base64.StdEncoding.EncodeToString(pub)
	modulesCache.at = time.Time{}
	defer func() { supportPublicKey = oldKey; modulesCache.at = time.Time{} }()
	s := testServer(t)
	s.must(t, "INSERT INTO users (id,login,role,password_hash) VALUES (1,'root','admin','x')")
	zero, price := 0, 2
	panel := s.panelID()
	offer := siteModules{License: signLicense(priv, panel, map[string]string{"wordpress": "2099-01-01"}), Catalog: []catalogModule{
		{Name: "wordpress", Price: &zero, Version: "0.1.0", Terms: &moduleTerms{Version: "2026-12-13-free"}},
		{Name: "speed", Price: &price, Version: "0.1.0"},
	}}
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { json.NewEncoder(w).Encode(offer) }))
	defer host.Close()
	t.Setenv("SOVA_MODULES_URL", host.URL)
	for _, step := range []struct {
		name, body string
		want       int
	}{
		{"wordpress", "{}", 409}, {"wordpress", `{"terms":"2026-12-13-free"}`, 202}, {"speed", "{}", 402},
	} {
		r := httptest.NewRequest("POST", "/api/modules/"+step.name, strings.NewReader(step.body))
		r.SetPathValue("name", step.name)
		w := httptest.NewRecorder()
		s.handleModule(w, r.WithContext(context.WithValue(r.Context(), ctxUser, tAdmin)))
		if w.Code != step.want {
			t.Fatalf("%s: %d %s", step.name, w.Code, w.Body)
		}
	}
}

// An administrator is told when a client's plan leaves their site unrecorded.
func TestReplayPlan(t *testing.T) {
	s, _ := twoClients(t)
	pub, priv, _ := ed25519.GenerateKey(nil)
	key, dir := supportPublicKey, modulesDir
	supportPublicKey, modulesDir = base64.StdEncoding.EncodeToString(pub), t.TempDir()
	defer func() { supportPublicKey, modulesDir = key, dir; clear(replayTargets.m) }()
	folder := filepath.Join(modulesDir, "replay")
	if err := os.Mkdir(folder, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "module.json"), []byte(`{"name":"replay","version":"0.1.0","clients":true}`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := s.setSetting(licenseKey, signLicense(priv, s.panelID(), map[string]string{"replay": "2099-01-01"})); err != nil {
		t.Fatal(err)
	}
	s.must(t, "INSERT INTO hosting_plans(id,name,replay) VALUES(1,'pro',0)")
	s.must(t, "UPDATE users SET plan_id=1 WHERE id=7")
	s.must(t, "UPDATE sites SET status='active',enabled=1,mode='static'")
	save := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("PUT", "/", strings.NewReader(`{"enabled":true,"sample":100,"days":14,"mb":500,"min_seconds":3}`))
		r.SetPathValue("id", "1")
		s.handleReplaySave(w, r.WithContext(context.WithValue(r.Context(), ctxUser, &User{ID: 1, Role: "admin"})))
		return w
	}
	if w := save(); w.Code != 409 || !strings.Contains(w.Body.String(), "replay_plan") {
		t.Fatal(w.Code, w.Body)
	}
	s.must(t, "UPDATE sites SET replay=1 WHERE id=1")
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/replay", nil)
	r.Header.Set("X-Sova-Replay", "1")
	s.handleReplayPublic(w, r)
	if w.Code != 200 || w.Body.Len() != 0 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(w.Code, w.Header(), w.Body)
	}
	s.must(t, "UPDATE hosting_plans SET replay=1")
	clear(replayTargets.m)
	if s.replayTarget(1) == "" {
		t.Fatal("a plan with recordings is not recorded")
	}
}
