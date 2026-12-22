package panel

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"sova/internal/agent"
	"sova/internal/auth"
)

// tLinked is a server with SOVA that gives copies, and the way to it.
func tLinked(t *testing.T) (*Server, agent.BackupTarget) {
	t.Helper()
	s := testServer(t,
		`INSERT INTO sysusers (id, name) VALUES (1, 'ivan')`,
		`INSERT INTO sites (id, sysuser_id, domain, doc_root) VALUES (1, 1, 'one.example', 'one.example/public'), (2, 1, 'two.example', '')`,
		`INSERT INTO databases (id, engine, name) VALUES (1, 'mysql', 'shop')`,
		`INSERT INTO backup_keys (id, name, secret) VALUES (5, 'backup server', '`+secretHash(tSecret)+`')`)
	s.exportLimit = auth.NewLimiter(20, time.Minute)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(s.handleBackupLink))
	srv.StartTLS()
	t.Cleanup(srv.Close)
	host, p, _ := net.SplitHostPort(srv.Listener.Addr().String())
	port, _ := strconv.Atoi(p)
	return s, agent.BackupTarget{Type: linkSource, Host: host, Port: port, User: "5", Key: tSecret}
}

const tSecret = "0123456789012345678901234567890123456789"

func TestBackupKeyText(t *testing.T) {
	k := backupKey{Addr: "panel.example:8888", ID: 3, Secret: tSecret}
	got, err := parseBackupKey(" " + k.String() + "\n")
	if err != nil || *got != k {
		t.Fatal(got, err)
	}
	for _, bad := range []string{"", "sova_backup.", "sova_cluster.xx", "sova_backup.e30", k.String()[:40]} {
		if _, err := parseBackupKey(bad); err == nil {
			t.Error("taken:", bad)
		}
	}
	for _, x := range []struct {
		typed, host string
		port        int
		ok          bool
	}{{"", "panel.example", 8888, true}, {"10.0.0.5", "10.0.0.5", 8888, true}, {"10.0.0.5:99", "10.0.0.5", 99, true}, {"https://a.example:7/x", "a.example", 7, true}, {"a b", "", 0, false}, {"a.example:0", "", 0, false}} {
		if h, p, ok := linkAddress(x.typed, k.Addr); ok != x.ok || ok && (h != x.host || p != x.port) {
			t.Error(x.typed, h, p, ok)
		}
	}
}

func TestLinkListAndRefusals(t *testing.T) {
	s, c := tLinked(t)
	ctx := context.Background()
	var l LinkList
	if err := linkAskFor(ctx, c, linkRequest{Op: "list"}, &l); err != nil || len(l.Sites) != 2 || len(l.DBs) != 1 || l.Sites[0].Owner != "ivan" {
		t.Fatal(l, err)
	}
	if err := linkAskFor(ctx, c, linkRequest{Op: "copy", Kind: "site", Name: "other.example", Link: randomRef()}, nil); err == nil || err.Error() != errNotHere.Error() {
		t.Fatal(err)
	}
	if err := linkAskFor(ctx, c, linkRequest{Op: "delete"}, nil); err == nil {
		t.Fatal("an unknown request")
	}
	bad := c
	bad.Key = strings.Repeat("x", 40)
	if err := linkAskFor(ctx, bad, linkRequest{Op: "list"}, nil); err == nil || !strings.Contains(err.Error(), "refused the key") {
		t.Fatal(err)
	}
	if n := s.num(t, `SELECT COUNT(*) FROM audit WHERE action = 'backup.key_access' AND ok = 0`); n != 1 {
		t.Fatal(n)
	}
	if _, err := s.db.Exec(`DELETE FROM backup_keys`); err != nil {
		t.Fatal(err)
	}
	if err := linkAskFor(ctx, c, linkRequest{Op: "list"}, nil); err == nil {
		t.Fatal("a revoked key works")
	}
}

// Someone in the middle with a TLS session on either side gets nowhere, even
// passing everything on.
func TestLinkManInTheMiddle(t *testing.T) {
	_, c := tLinked(t)
	cert := httptest.NewUnstartedServer(http.NotFoundHandler())
	cert.StartTLS()
	defer cert.Close()
	l, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: cert.TLS.Certificates})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		in, err := l.Accept()
		if err != nil {
			return
		}
		out, err := tls.Dial("tcp", net.JoinHostPort(c.Host, strconv.Itoa(c.Port)), &tls.Config{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		go func() { _, _ = io.Copy(out, in) }()
		_, _ = io.Copy(in, out)
		in.Close()
	}()
	host, p, _ := net.SplitHostPort(l.Addr().String())
	c.Host = host
	c.Port, _ = strconv.Atoi(p)
	if err := linkAskFor(context.Background(), c, linkRequest{Op: "list"}, nil); err == nil {
		t.Fatal("the one in the middle got in")
	}
}

func TestLinkFakeServer(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Sova-Proof", strings.Repeat("0", 64))
		w.WriteHeader(http.StatusSwitchingProtocols)
	}))
	defer srv.Close()
	host, p, _ := net.SplitHostPort(srv.Listener.Addr().String())
	port, _ := strconv.Atoi(p)
	err := linkAskFor(context.Background(), agent.BackupTarget{Host: host, Port: port, User: "5", Key: tSecret}, linkRequest{Op: "list"}, nil)
	if err == nil || !strings.Contains(err.Error(), "could not prove") {
		t.Fatal(err)
	}
}

func TestRestoreAskNeedsYes(t *testing.T) {
	s, c := tLinked(t)
	ctx := context.Background()
	ref := randomRef()
	if err := linkAskFor(ctx, c, linkRequest{Op: "ask", Ref: ref, Kind: "site", Name: "gone.example"}, nil); err == nil || err.Error() != errNotHere.Error() {
		t.Fatal(err)
	}
	if err := linkAskFor(ctx, c, linkRequest{Op: "ask", Ref: ref, Kind: "db", Engine: "mysql", Name: "shop", MadeAt: 1}, nil); err != nil {
		t.Fatal(err)
	}
	restore := func() error {
		return linkAskFor(ctx, c, linkRequest{Op: "restore", Ref: ref, Repo: newIncRepo(), Password: "long enough", Snap: strings.Repeat("a", 64), Link: randomRef()}, nil)
	}
	if err := restore(); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatal(err)
	}
	// Another key does not see it.
	_, _ = s.db.Exec(`INSERT INTO backup_keys (id, name, secret) VALUES (6, 'other', ?)`, secretHash(tSecret+"6"))
	other := c
	other.User, other.Key = "6", tSecret+"6"
	var got map[string]askState
	if err := linkAskFor(ctx, other, linkRequest{Op: "asks", Refs: []string{ref}}, &got); err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
	answer := func(v string) int {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/", nil)
		r.SetPathValue("id", "1")
		r.SetPathValue("answer", v)
		r = r.WithContext(context.WithValue(r.Context(), ctxUser, &User{ID: 1, Role: "admin"}))
		s.handleAskAnswer(w, r)
		return w.Code
	}
	if code := answer("approve"); code != 200 {
		t.Fatal(code)
	}
	if code := answer("decline"); code != 409 {
		t.Fatal("answered twice", code)
	}
	if err := linkAskFor(ctx, c, linkRequest{Op: "asks", Refs: []string{ref}}, &got); err != nil || got[ref].Status != "approved" {
		t.Fatal(got, err)
	}
	// Allowed: it goes to the agent, which is not there in a test; and once.
	if err := restore(); err == nil || strings.Contains(err.Error(), "not allowed") {
		t.Fatal(err)
	}
	if err := restore(); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatal("restored twice", err)
	}
}

func TestLinkPicks(t *testing.T) {
	l := &LinkList{
		Sites: []LinkedItem{{Name: "a.example"}, {Name: "../../etc"}, {Name: "b.example"}},
		DBs:   []LinkedItem{{Name: "shop", Engine: "mysql"}, {Name: "x;y", Engine: "mysql"}, {Name: "z", Engine: "oracle"}},
	}
	got, bad := linkPicks([]string{"site:*", "db:*", "site:a.example", "mail:m.example"}, l)
	want := []linkPick{{"site", "", "a.example"}, {"site", "", "b.example"}, {"db", "mysql", "shop"}, {"mail", "", "m.example"}}
	if bad != 3 || !slices.Equal(got, want) {
		t.Fatal(got, bad)
	}
	for _, v := range []string{"", "site", "site:", "docker:*", "db:shop", "db:mysql:", "db:mysql:a b", "site:../x"} {
		if checkLinkPlan(&Plan{RemoteItems: []string{v}}) == nil {
			t.Error("taken:", v)
		}
	}
}

func TestLinkRoom(t *testing.T) {
	s := testServer(t,
		`INSERT INTO backup_sources (id, name, config, max_gb) VALUES (3, 'src', '{}', 2)`,
		`INSERT INTO backup_plans (id, name, storage_id, source_id) VALUES (9, 'p', 1, 3)`,
		`INSERT INTO backups (run, plan_id, storage_id, size) VALUES ('r', 9, 1, 1073741824)`)
	if n, err := s.linkRoom(&Source{ID: 3, MaxGB: 2}); err != nil || n != 1<<30 {
		t.Fatal(n, err)
	}
	if n, err := s.linkRoom(&Source{ID: 3}); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	if _, err := s.linkRoom(&Source{ID: 3, MaxGB: 1}); err == nil {
		t.Fatal("no limit")
	}
}

func TestRevokeCuts(t *testing.T) {
	var l linkedConns
	ctx, cancel := context.WithCancel(context.Background())
	done := l.add(1, cancel)
	defer done()
	l.cut(2)
	if ctx.Err() != nil {
		t.Fatal("another key's connection was cut")
	}
	l.cut(1)
	if ctx.Err() == nil {
		t.Fatal("still open")
	}
}

// Only folders the key was given, and what is in them.
func TestLinkFolders(t *testing.T) {
	s, c := tLinked(t)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE backup_keys SET paths = '/etc' || char(10) || '/var/www/wow/data'`); err != nil {
		t.Fatal(err)
	}
	var l LinkList
	if err := linkAskFor(ctx, c, linkRequest{Op: "list"}, &l); err != nil || len(l.Dirs) != 2 {
		t.Fatal(l, err)
	}
	for dir, want := range map[string]bool{"/etc": true, "/etc/nginx": true, "/var/www/wow/data/x": true, "/": false, "/var/www/wow": false, "/etcetera": false, "/etc/../root": false, "/etc/": false, "/root": false, "etc": false, "": false} {
		if got := s.keyAllows(5, dir); got != want {
			t.Errorf("%q: %v", dir, got)
		}
		err := linkAskFor(ctx, c, linkRequest{Op: "copy", Kind: "dir", Name: dir, Link: randomRef()}, nil)
		if refused := err != nil && err.Error() == errNotAllowed.Error(); refused == want {
			t.Errorf("%q: %v", dir, err)
		}
	}
	if s.keyAllows(6, "/etc") {
		t.Error("another key")
	}
	if err := linkAskFor(ctx, c, linkRequest{Op: "ask", Ref: randomRef(), Kind: "dir", Name: "/root"}, nil); err == nil || err.Error() != errNotAllowed.Error() {
		t.Error(err)
	}
	got, bad := linkPicks([]string{"dir:*", "dir:/etc", "dir:/etc/ssh"}, &LinkList{Dirs: []LinkedItem{{Name: "/etc"}, {Name: "/a/../b"}, {Name: "/"}}})
	if bad != 2 || !slices.Equal(got, []linkPick{{"dir", "", "/etc"}, {"dir", "", "/etc/ssh"}}) {
		t.Error(got, bad)
	}
	if checkLinkPlan(&Plan{RemoteItems: []string{"dir:*"}, RemoteExcludes: []string{"*.log", "/etc/x"}}) != nil || checkLinkPlan(&Plan{RemoteItems: []string{"dir:*"}, RemoteExcludes: []string{"$(x)"}}) == nil {
		t.Error("exclusions")
	}
}

func TestBackupKeyFolders(t *testing.T) {
	s, _ := tLinked(t)
	put := func(body string) int {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("PUT", "/", strings.NewReader(body))
		r.SetPathValue("id", "5")
		s.handleBackupKeyUpdate(w, r.WithContext(context.WithValue(r.Context(), ctxUser, &User{ID: 1, Role: "admin"})))
		return w.Code
	}
	if code := put(`{"name":"b","paths":["/etc/"," /etc","","/opt//x"]}`); code != 200 {
		t.Fatal(code)
	}
	if k := s.backupKeys(); !slices.Equal(k[0].Paths, []string{"/etc", "/opt/x"}) {
		t.Fatal(k)
	}
	for _, bad := range []string{"/", "/proc", "/var/backups/sova", "etc", "/a/../b"} {
		if code := put(`{"name":"b","paths":["` + bad + `"]}`); code != 400 {
			t.Error(bad, code)
		}
	}
}

func TestBackupSpace(t *testing.T) {
	s := testServer(t,
		`INSERT INTO backup_sources (id, name, config, max_gb) VALUES (3, 'src', '{}', 9)`,
		`INSERT INTO backup_plans (id, name, storage_id, source_id, repo) VALUES (8, 'inc', 1, 3, 'r1'), (9, 'full', 1, NULL, '')`,
		`INSERT INTO backups (run, plan_id, storage_id, size, status, repo) VALUES ('a', 8, 1, 10, 'done', 'r1'), ('b', 8, 1, 5, 'done', 'r1'),
			('c', 9, 1, 100, 'done', ''), ('d', 9, 1, 200, 'done', ''), ('e', 9, 1, 999, 'failed', ''), ('f', NULL, 1, 7, 'done', ''), ('g', 8, 1, 3, 'done', 'r0')`)
	used, by, err := s.spaceUsed(1)
	if err != nil || used != 325 || len(by) != 3 || by[0] != (SpaceUse{"full", "plan", 300}) || by[1] != (SpaceUse{"inc", "plan", 18}) || by[2].Kind != "old" {
		t.Fatal(used, by, err)
	}
	// Measured, it counts for what it is.
	if _, err := s.db.Exec(`INSERT INTO backup_repos (repo, size) VALUES ('r1', 4294967296)`); err != nil {
		t.Fatal(err)
	}
	if used, _, _ = s.spaceUsed(1); used != 4<<30+310 {
		t.Fatal(used)
	}
	if n, err := s.linkRoom(&Source{ID: 3, MaxGB: 9}); err != nil || n != 5<<30 {
		t.Fatal(n, err)
	}
	if _, err := s.db.Exec(`INSERT INTO backup_space (storage_id, day, used, total, free) VALUES (1, unixepoch()/86400 - 1, 5, 100, 50), (1, unixepoch()/86400, 6, 100, 40)`); err != nil {
		t.Fatal(err)
	}
	if sp := s.storageSpace(1); sp == nil || len(sp.Days) != 2 || sp.Free != 40 || sp.Total != 100 || sp.At == 0 {
		t.Fatal(sp)
	}
}

// What the key never gives is left out whatever the backup server asks for.
func TestLinkExcludes(t *testing.T) {
	s, c := tLinked(t)
	if _, err := s.db.Exec(`UPDATE backup_keys SET paths = '/etc', excludes = '/etc/ssh' || char(10) || '*.key'`); err != nil {
		t.Fatal(err)
	}
	for _, q := range []*linkRequest{{Kind: "site", Name: "one.example", Excludes: []string{"cache"}}, {Kind: "dir", Name: "/etc", Excludes: []string{"cache"}}} {
		_, params, err := s.linkCopy(5, q, agent.IncRepo{})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		switch p := params.(type) {
		case agent.IncSiteParams:
			got = p.Excludes
		case agent.IncDirParams:
			got = p.Excludes
		}
		if !slices.Equal(got, []string{"/etc/ssh", "*.key", "cache"}) {
			t.Error(q.Kind, got)
		}
	}
	var l LinkList
	if err := linkAskFor(context.Background(), c, linkRequest{Op: "list"}, &l); err != nil || len(l.Excludes) != 2 {
		t.Fatal(l, err)
	}
	if err := linkAskFor(context.Background(), c, linkRequest{Op: "size", Items: []string{"dir:/root"}}, nil); err == nil || err.Error() != errNotAllowed.Error() {
		t.Error("a size of a folder not given", err)
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("PUT", "/", strings.NewReader(`{"name":"b","excludes":["$(x)"]}`))
	r.SetPathValue("id", "5")
	if s.handleBackupKeyUpdate(w, r.WithContext(context.WithValue(r.Context(), ctxUser, &User{ID: 1, Role: "admin"}))); w.Code != 400 {
		t.Error(w.Code)
	}
}
