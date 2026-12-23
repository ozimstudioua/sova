package panel

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"sova/internal/agent"
)

func TestAntispam(t *testing.T) {
	s, f := twoClients(t)
	s.must(t, `INSERT INTO mail_boxes (id, domain_id, local, password_hash) VALUES (1, 1, 'ann', 'x'), (2, 2, 'bo', 'x')`)
	s.must(t, `INSERT INTO mail_aliases (domain_id, local, targets) VALUES (1, 'info', 'ann@anna.com')`)
	pub, priv, _ := ed25519.GenerateKey(nil)
	key, dir := supportPublicKey, modulesDir
	supportPublicKey, modulesDir = base64.StdEncoding.EncodeToString(pub), t.TempDir()
	defer func() { supportPublicKey, modulesDir = key, dir }()
	folder := filepath.Join(modulesDir, "antispam")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "module.json"), []byte(`{"name":"antispam","version":"0.1.0","clients":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.setSetting(licenseKey, signLicense(priv, s.panelID(), map[string]string{"antispam": "2099-01-01"})); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	asked := map[string]map[string]any{}
	answers := map[string]string{
		"/policy": `{"policy":{"policies":{}},"server":{"on":true,"learn":true}}`,
		"/call":   `{"body":{"ok":true},"apply":true,"learn":{"class":"ham","boxes":["ann@anna.com","bo@bohdan.com"],"mid":"m@x","t":5}}`,
		"/ingest": `{"apply":false,"notices":[{"domain":"anna.com","text":{"uk":"увага","en":"look"}}]}`,
	}
	module := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		in := map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&in)
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("X-Sova-Internal") != "1" {
			w.WriteHeader(403)
			return
		}
		asked[r.URL.Path] = in
		_, _ = w.Write([]byte(answers[r.URL.Path]))
	}))
	defer module.Close()
	moduleTransports.Store("antispam", &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return net.Dial("tcp", module.Listener.Addr().String())
	}})
	defer moduleTransports.Delete("antispam")
	f.mu.Lock()
	if f.data == nil {
		f.data = map[string]any{}
	}
	f.data["mail.status"] = agent.MailStatus{Installed: true}
	f.data["antispam.learn"] = agent.AntispamLearnResult{Found: 1, Moved: 1}
	f.mu.Unlock()
	was := antispamSocket
	antispamSocket = filepath.Join(t.TempDir(), "ask.sock")
	defer func() { s.antispamListen(context.Background(), false); antispamSocket = was }()
	do := func(u *User, method, path, body string) (int, string) {
		mux := http.NewServeMux()
		mux.HandleFunc("/api/antispam/{path...}", s.handleAntispam)
		r := httptest.NewRequest(method, "/api/antispam/"+path, strings.NewReader(body))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxUser, u)))
		return w.Code, w.Body.String()
	}

	// Without the right to it: nothing.
	if code, _ := do(tAnna, "GET", "overview", ""); code != 403 {
		t.Fatal(code)
	}
	anna := *tAnna
	anna.Antispam = "on"
	guest := anna
	guest.Guest = true
	if code, _ := do(&guest, "GET", "overview", ""); code != 403 {
		t.Fatal("a guest:", code)
	}
	code, body := do(&anna, "POST", "mail/1/ham", `{"list":true}`)
	if code != 200 || !strings.Contains(body, `"moved":1`) {
		t.Fatal(code, body)
	}
	// The module is told of the client's own mail only, and may touch only that.
	mu.Lock()
	raw, _ := json.Marshal(asked["/call"])
	mu.Unlock()
	if strings.Contains(string(raw), "bohdan") || !strings.Contains(string(raw), `"targets":["ann@anna.com"]`) || !strings.Contains(string(raw), `"admin":false`) {
		t.Fatalf("%s", raw)
	}
	learn := f.all("antispam.learn")
	if len(learn) != 1 || strings.Contains(learn[0], "bohdan") {
		t.Fatalf("%v", learn)
	}
	if n := len(f.all("antispam.apply")); n != 1 {
		t.Fatal(n, "times applied")
	}
	if st := s.antispamState(); !st.On || !st.Learn || !s.antispamLearns() {
		t.Fatal(st)
	}
	s.want(t, 1, "SELECT count(*) FROM tasks WHERE kind='mail.apply'")
	for _, p := range []string{"train", "check"} {
		if code, _ := do(&anna, "POST", p, "{}"); code != 403 {
			t.Fatal(p, code)
		}
	}
	code, body = do(&anna, "GET", "status", "")
	if code != 200 || strings.Contains(body, "bohdan") || strings.Contains(body, "blacklists") {
		t.Fatal(code, body)
	}

	// The filter's question goes to the module and back, a line each way.
	mu.Lock()
	answers["/ask"], answers["/explain"], answers["/config"] = "{\"v\":\"fraud\"}\n", `{"v":"ok"}`, `{"provider":"openai","keys":{"openai":true},"ready":true}`
	answers["/call"] = `{"body":{"ok":true},"fetch":{"boxes":["ann@anna.com","bo@bohdan.com"],"mid":"m@x","t":5}}`
	mu.Unlock()
	c, err := net.Dial("unix", antispamSocket)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = c.Write([]byte("{\"f\":\"abc\"}\n"))
	if b, err := io.ReadAll(c); err != nil || string(b) != "{\"v\":\"fraud\"}\n" || asked["/ask"]["f"] != "abc" {
		t.Fatalf("%q %v", b, err)
	}
	c.Close()
	// A person's question: the letter is read from their own mailboxes only.
	f.mu.Lock()
	f.data["antispam.letter"] = agent.AntispamLetterResult{Raw: []byte("hi")}
	f.mu.Unlock()
	if code, body := do(&anna, "POST", "mail/7/ask", "{}"); code != 200 || !strings.Contains(body, `"text":true`) || asked["/explain"]["id"] != 7.0 || asked["/explain"]["raw"] != "aGk=" {
		t.Fatal(code, body, asked["/explain"])
	}
	if l := f.all("antispam.letter"); len(l) != 1 || strings.Contains(l[0], "bohdan") {
		t.Fatal(l)
	}
	// The key is the administrators'.
	admin := &User{ID: 1, Role: "admin"}
	for _, p := range []string{"GET config", "PUT config", "POST models", "GET borrow", "DELETE config/keys/openai"} {
		m, path, _ := strings.Cut(p, " ")
		if code, _ := do(&anna, m, path, "{}"); code != 403 {
			t.Fatal(p, code)
		}
	}
	n := len(f.all("antispam.apply"))
	if code, body := do(admin, "PUT", "config", `{"provider":"openai"}`); code != 200 || !strings.Contains(body, `"ready":true`) || len(f.all("antispam.apply")) != n+1 {
		t.Fatal(code, body)
	}

	// The journal goes to the module, then it is acknowledged.
	f.mu.Lock()
	f.data["antispam.read"] = agent.AntispamBatch{Records: []json.RawMessage{json.RawMessage(`{"id":"1"}`)}, Token: agent.AntispamToken{File: "1.log", Done: true}}
	f.mu.Unlock()
	if err := s.antispamCollect(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.all("antispam.ack")) != 1 {
		t.Fatal("not acknowledged")
	}
	mu.Lock()
	answers["/ingest"] = "nonsense"
	mu.Unlock()
	if s.antispamCollect(context.Background()) == nil || len(f.all("antispam.ack")) != 1 {
		t.Fatal("acknowledged what the module has not taken in")
	}

	// An agent that is silent changes nothing; a module that is gone does.
	f.mu.Lock()
	f.fail["mail.status"] = "busy"
	f.mu.Unlock()
	if s.antispamSync(context.Background()) == nil || !s.antispamState().On {
		t.Fatal("turned off by a failure")
	}
	if err := os.RemoveAll(folder); err != nil {
		t.Fatal(err)
	}
	if err := s.antispamSync(context.Background()); err != nil || s.antispamState() != (antispamState{}) {
		t.Fatal(err, s.antispamState())
	}
	calls := f.all("antispam.apply")
	if !strings.Contains(calls[len(calls)-1], `"on":false`) {
		t.Fatalf("%s", calls[len(calls)-1])
	}
	if err := s.antispamSync(context.Background()); err != nil || len(f.all("antispam.apply")) != len(calls) {
		t.Fatal("touched again")
	}
}

func TestBlacklists(t *testing.T) {
	gone := &net.DNSError{IsNotFound: true}
	for _, c := range []struct {
		addrs         []string
		err           error
		listed, known bool
	}{{[]string{"127.0.0.4"}, nil, true, true}, {[]string{"127.255.255.254"}, nil, false, false}, {[]string{"127.0.0.1"}, nil, false, false}, {nil, gone, false, true}, {nil, errors.New("timeout"), false, false}} {
		if l, k := readBlacklist(c.addrs, c.err); l != c.listed || k != c.known {
			t.Error(c, l, k)
		}
	}
	row := func(listed, known bool) []blacklistRow {
		return []blacklistRow{{List: "x", Name: "X", Listed: listed, Known: known}}
	}
	was, now := blacklistState{IP: "1", Rows: row(true, true)}, blacklistState{IP: "1", Rows: row(false, false)}
	if on, off := blacklistChange(was, now); len(on)+len(off) != 0 {
		t.Error("silence taken for an answer")
	}
	now.Rows = row(false, true)
	if _, off := blacklistChange(was, now); !slices.Equal(off, []string{"X"}) {
		t.Error(off)
	}
	if on, _ := blacklistChange(now, was); !slices.Equal(on, []string{"X"}) {
		t.Error(on)
	}
}
