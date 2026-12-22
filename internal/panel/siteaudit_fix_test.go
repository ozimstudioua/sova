package panel

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"sova/internal/agent"
	"sova/internal/fsop"
)

// memAgent serves file operations from a map, as the owner's folder would.
func memAgent(t *testing.T, s *Server, files map[string]string) *sync.Mutex {
	return memRoots(t, s, map[string]map[string]string{"www/anna.com": files})
}

// memRoots: several folders of anna, by their path under her home.
func memRoots(t *testing.T, s *Server, roots map[string]map[string]string) *sync.Mutex {
	var mu sync.Mutex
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
				mu.Lock()
				defer mu.Unlock()
				res := agent.Response{OK: true}
				answer := func(v any) { res.Data, _ = json.Marshal(v) }
				fail := func(msg string) { res.OK, res.Error = false, msg }
				switch q.Action {
				case "fs":
					var p agent.FSParams
					_ = json.Unmarshal(q.Params, &p)
					files := roots[p.Within]
					if p.Owner != "anna" || files == nil {
						fail("wrong scope")
						break
					}
					switch p.Op.Op {
					case "list":
						var out []fsop.Entry
						for name, body := range files {
							if !strings.Contains(name, "/") {
								out = append(out, fsop.Entry{Name: name, Type: "file", Size: int64(len(body))})
							}
						}
						answer(out)
					case "read", "stat":
						body, ok := files[p.Op.Path]
						for name := range files {
							ok = ok || p.Op.Op == "stat" && strings.HasPrefix(name, p.Op.Path+"/")
						}
						if !ok {
							fail("open " + p.Op.Path + ": no such file or directory")
						} else {
							answer(map[string]string{"content": body})
						}
					case "grep":
						var hits []fsop.Hit
						for name, body := range files {
							for i, l := range strings.Split(body, "\n") {
								if strings.Contains(strings.ToLower(l), strings.ToLower(p.Op.Text)) {
									hits = append(hits, fsop.Hit{Path: name, Line: i + 1, Text: l})
								}
							}
						}
						answer(map[string]any{"hits": hits})
					case "delete":
						for _, x := range p.Op.Paths {
							delete(files, x)
						}
					default:
						fail("unexpected op " + p.Op.Op)
					}
				case "fs.write":
					var p agent.FSWriteParams
					_ = json.Unmarshal(q.Params, &p)
					if files := roots[p.Within]; p.Owner == "anna" && files != nil {
						files[p.Path] = p.Content
					} else {
						fail("wrong scope")
					}
				case "php.lint":
					var p agent.PHPLintParams
					_ = json.Unmarshal(q.Params, &p)
					msg := ""
					if strings.Contains(p.Content, "broken(") {
						msg = "Parse error on line 1"
					}
					answer(map[string]string{"error": msg})
				default:
					fail("unexpected " + q.Action)
				}
				_ = json.NewEncoder(c).Encode(res)
			}()
		}
	}()
	s.agent = &agent.Client{Socket: sock}
	return &mu
}

func TestAuditFixTools(t *testing.T) {
	s, _ := twoClients(t)
	files := map[string]string{
		"index.php":  "<?php\ndefine('DB_PASSWORD', 'hunter22');\n$title = 'Home';\n?><html><head><title><?= $title ?></title></head>",
		".env":       "SECRET=1",
		"login.php":  "<html><head><title>Sign in</title></head>",
		"config.php": "<?php $db_pass = \"hunter22\";",
	}
	mu := memAgent(t, s, files)
	ctx := context.Background()
	j := &fixJob{site: 1, user: 7, owner: "anna", within: "www/anna.com", status: "running", files: map[string]*fixFile{}}
	call := func(name, args string, failed bool, want string) string {
		t.Helper()
		text, bad := s.fixTool(ctx, j, name, json.RawMessage(args))
		if bad != failed || !strings.Contains(text, want) || strings.Contains(text, "hunter22") {
			t.Fatalf("%s %s: %v %q", name, args, bad, text)
		}
		return text
	}
	if l := call("list_dir", `{"path":"."}`, false, "index.php"); strings.Contains(l, ".env") {
		t.Fatal("secret listed", l)
	}
	call("read_file", `{"path":".env"}`, true, "passwords")
	call("read_file", `{"path":"../bohdan.com/index.php"}`, true, "")
	call("read_file", `{"path":"index.php"}`, false, "'DB_PASSWORD', '***'")
	call("read_file", `{"path":"config.php"}`, false, `"***"`)
	call("search", `{"text":"<title>"}`, false, "login.php:1:")
	call("search", `{"text":"hunter22"}`, false, "")
	call("edit_file", `{"path":".htaccess","old_text":"a","new_text":"b"}`, true, "never .htaccess")
	call("edit_file", `{"path":"index.php","old_text":"<title>","new_text":"<title>x"}`, false, "line 4")
	call("edit_file", `{"path":"index.php","old_text":"missing","new_text":"b"}`, true, "not found")
	call("edit_file", `{"path":"index.php","old_text":"'***'","new_text":"''"}`, true, "hidden value")
	call("edit_file", `{"path":"login.php","old_text":"</head>","new_text":"<meta name=\"robots\" content=\"noindex\"></head>"}`, false, "Staged")
	call("create_file", `{"path":"login.php","content":"x"}`, true, "exists")
	call("create_file", `{"path":"robots.txt","content":"User-agent: *\nDisallow: /cabinet/\n"}`, false, "new file")
	call("finish", `{"summary":"Added noindex to sign-in"}`, false, "Done")
	mu.Lock()
	if files["login.php"] != "<html><head><title>Sign in</title></head>" {
		t.Fatal("written before review")
	}
	mu.Unlock()
	j.status = "review"
	snap := j.snapshot()
	if len(snap.Changes) != 3 || snap.Summary != "Added noindex to sign-in" || snap.Changes[0].Edits[0].Line != 4 {
		t.Fatalf("%+v", snap)
	}
	fixJobs.Store(fixKey(1, 7), j)
	defer fixJobs.Delete(fixKey(1, 7))
	s.must(t, "UPDATE users SET siteaudit='on' WHERE id IN (7,8)")
	pub, priv, _ := ed25519.GenerateKey(nil)
	key, dir := supportPublicKey, modulesDir
	supportPublicKey, modulesDir = base64.StdEncoding.EncodeToString(pub), t.TempDir()
	defer func() { supportPublicKey, modulesDir = key, dir }()
	if err := os.MkdirAll(filepath.Join(modulesDir, "siteaudit"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modulesDir, "siteaudit", "module.json"), []byte(`{"name":"siteaudit","version":"0.2.0","clients":true}`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := s.setSetting(licenseKey, signLicense(priv, s.panelID(), map[string]string{"siteaudit": "2099-01-01"})); err != nil {
		t.Fatal(err)
	}
	do := func(path string, u *User) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/", nil)
		r.SetPathValue("id", "1")
		w := httptest.NewRecorder()
		r = r.WithContext(context.WithValue(r.Context(), ctxUser, u))
		switch path {
		case "apply":
			s.handleAuditFixApply(w, r)
		case "undo":
			s.handleAuditFixUndo(w, r)
		}
		return w
	}
	anna, err := scanUser(s.db.QueryRow("SELECT " + userCols + " FROM users WHERE id=7"))
	if err != nil {
		t.Fatal(err)
	}
	bohdan, _ := scanUser(s.db.QueryRow("SELECT " + userCols + " FROM users WHERE id=8"))
	if w := do("apply", bohdan); w.Code != 404 && w.Code != 403 {
		t.Fatal("another client applied", w.Code)
	}
	mu.Lock()
	files["login.php"] += " "
	mu.Unlock()
	if w := do("apply", anna); w.Code != 409 || !strings.Contains(w.Body.String(), "login.php") {
		t.Fatal("changed file overwritten", w.Code, w.Body.String())
	}
	mu.Lock()
	files["login.php"] = strings.TrimSuffix(files["login.php"], " ")
	mu.Unlock()
	if w := do("apply", anna); w.Code != 200 || !strings.Contains(w.Body.String(), `"undo":true`) {
		t.Fatal(w.Code, w.Body.String())
	}
	mu.Lock()
	if !strings.Contains(files["login.php"], "noindex") || !strings.Contains(files["index.php"], "<title>x") || !strings.Contains(files["index.php"], "hunter22") || files["robots.txt"] == "" {
		t.Fatal(files)
	}
	files["index.php"] += "\n// edited by hand"
	mu.Unlock()
	w := do("undo", anna)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"kept":["index.php"]`) {
		t.Fatal(w.Code, w.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Contains(files["login.php"], "noindex") || files["robots.txt"] != "" || !strings.Contains(files["index.php"], "edited by hand") {
		t.Fatal(files)
	}
	if w := do("undo", anna); w.Code != 409 {
		t.Fatal("undone twice", w.Code)
	}
}

func TestAuditPlan(t *testing.T) {
	text := "```json\n" + `{"coverage":"Checked [[P1]]","actions":[{"title":"Add H1","level":"urgent","evidence":"[[P1]] and [[P9]]","fix":"x","paths":["[[P1]]"],"codes":["h1"],"files":true}],"limits":["MS is local"]}` + "\n```"
	p := parsePlan(text, map[string]string{"[[P1]]": "/news/{id}"})
	if p == nil || p.Coverage != "Checked /news/{id}" || p.Actions[0].Level != "medium" || p.Actions[0].Evidence != "/news/{id} and [[P9]]" || p.Actions[0].Paths[0] != "/news/{id}" || !p.Actions[0].Files {
		t.Fatalf("%+v", p)
	}
	for _, bad := range []string{"plain text", `{"actions":[{"title":""}]}`, `{"actions":"x"}`} {
		if parsePlan(bad, nil) != nil {
			t.Fatal(bad)
		}
	}
	if got := redact(`$cfg['db_password'] = "s3cret"; $title = "Home";`); got != `$cfg['db_password'] = "***"; $title = "***";` {
		t.Fatal(got)
	}
	if got := redact(`<title>Home</title>`); got != `<title>Home</title>` {
		t.Fatal(got)
	}
}

func TestAuditFixCopy(t *testing.T) {
	s, _ := twoClients(t)
	s.must(t, "UPDATE sites SET status='active', enabled=1 WHERE id=1")
	s.must(t, "INSERT INTO sites (id, domain, sysuser_id, doc_root, staging_of, status, enabled) VALUES (3, 'test.anna.com', 1, 'test.anna.com', 1, 'active', 1)")
	site := map[string]string{"head.php": "<head><link rel=\"canonical\" href=\"/\"></head>"}
	copyFiles := map[string]string{"head.php": site["head.php"]}
	mu := memRoots(t, s, map[string]map[string]string{"www/anna.com": site, "www/test.anna.com": copyFiles})
	anna, err := scanUser(s.db.QueryRow("SELECT " + userCols + " FROM users WHERE id=7"))
	if err != nil {
		t.Fatal(err)
	}
	x, err := scanSite(s.db.QueryRow(`SELECT ` + siteCols + siteFrom + `WHERE s.id = 1`))
	if err != nil {
		t.Fatal(err)
	}
	cp := s.fixCopy(anna, x)
	if cp == nil || cp.Domain != "test.anna.com" {
		t.Fatal("copy not offered", cp)
	}
	j := &fixJob{site: 1, user: 7, owner: "anna", within: "www/test.anna.com", copy: cp, status: "running", files: map[string]*fixFile{}}
	ctx := context.Background()
	if text, bad := s.fixTool(ctx, j, "edit_file", json.RawMessage(`{"path":"head.php","old_text":"href=\"/\"","new_text":"href=\"https://test.anna.com/\""}`)); bad {
		t.Fatal(text)
	}
	j.status = "review"
	fixJobs.Store(fixKey(1, 7), j)
	defer fixJobs.Delete(fixKey(1, 7))
	s.must(t, "UPDATE users SET siteaudit='on' WHERE id IN (7,8)")
	pub, priv, _ := ed25519.GenerateKey(nil)
	key, dir := supportPublicKey, modulesDir
	supportPublicKey, modulesDir = base64.StdEncoding.EncodeToString(pub), t.TempDir()
	defer func() { supportPublicKey, modulesDir = key, dir }()
	_ = os.MkdirAll(filepath.Join(modulesDir, "siteaudit"), 0755)
	_ = os.WriteFile(filepath.Join(modulesDir, "siteaudit", "module.json"), []byte(`{"name":"siteaudit","version":"0.2.0","clients":true}`), 0644)
	if err := s.setSetting(licenseKey, signLicense(priv, s.panelID(), map[string]string{"siteaudit": "2099-01-01"})); err != nil {
		t.Fatal(err)
	}
	anna, _ = scanUser(s.db.QueryRow("SELECT " + userCols + " FROM users WHERE id=7"))
	do := func(method, path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/", nil)
		r.SetPathValue("id", "1")
		w := httptest.NewRecorder()
		r = r.WithContext(context.WithValue(r.Context(), ctxUser, anna))
		map[string]func(http.ResponseWriter, *http.Request){"apply": s.handleAuditFixApply, "transfer": s.handleAuditFixTransfer, "undo": s.handleAuditFixUndo, "patch": s.handleAuditFixPatch}[path](w, r)
		return w
	}
	if w := do("POST", "apply"); w.Code != 200 || !strings.Contains(w.Body.String(), `"copy":"test.anna.com"`) {
		t.Fatal(w.Code, w.Body.String())
	}
	mu.Lock()
	if strings.Contains(site["head.php"], "https") || !strings.Contains(copyFiles["head.php"], "test.anna.com") {
		t.Fatal("written to the wrong place", site, copyFiles)
	}
	site["head.php"] += "\n"
	mu.Unlock()
	if w := do("POST", "transfer"); w.Code != 409 || !strings.Contains(w.Body.String(), "fix_site_differs") {
		t.Fatal("changed site file overwritten", w.Code, w.Body.String())
	}
	mu.Lock()
	site["head.php"] = strings.TrimSuffix(site["head.php"], "\n")
	mu.Unlock()
	if w := do("GET", "patch"); w.Code != 200 || !strings.Contains(w.Body.String(), "+<head><link rel=\"canonical\" href=\"https://anna.com/\"></head>") {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := do("POST", "transfer"); w.Code != 200 || !strings.Contains(w.Body.String(), `"transferred":`) {
		t.Fatal(w.Code, w.Body.String())
	}
	mu.Lock()
	if site["head.php"] != `<head><link rel="canonical" href="https://anna.com/"></head>` {
		t.Fatal("copy address carried to the site", site)
	}
	mu.Unlock()
	if w := do("POST", "transfer"); w.Code != 409 {
		t.Fatal("transferred twice", w.Code)
	}
	if w := do("POST", "undo"); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Contains(site["head.php"], "https") || !strings.Contains(copyFiles["head.php"], "https://test.anna.com/") {
		t.Fatal("undo must restore the site and leave the copy", site, copyFiles)
	}
}
