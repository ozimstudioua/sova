package panel

import (
	"bufio"
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"sova/internal/agent"
)

func TestDBSizesCount(t *testing.T) {
	s := testServer(t,
		`INSERT INTO hosting_plans (id, name, disk_mb) VALUES (1, 'small', 100)`,
		`INSERT INTO users (id, login, role, password_hash, plan_id) VALUES (7, 'olena', 'user', 'x', 1)`,
		`INSERT INTO databases (id, engine, name, user_id, trashed) VALUES (10, 'mysql', 'shop', 7, 0), (11, 'mysql', 'old', 7, 1), (12, 'mysql', 'none', 7, 0), (13, 'mysql', 'admins', NULL, 0)`,
		`INSERT INTO db_users (database_id, engine, name) VALUES (10, 'mysql', 'shop')`)
	f := withAgent(t, s)
	f.data = map[string]any{"db.status": agent.DBStatus{MySQL: agent.DBEngineStatus{Installed: true, Active: true}},
		"db.sizes": map[string]int64{"shop": 60 << 20, "old": 30 << 20, "admins": 900 << 20}}
	s.measureDBs(context.Background())
	if u, err := s.usageErr(7); err != nil || u.DiskBytes != 90<<20 || u.DBBytes != 90<<20 || s.overDisk(payUser) {
		t.Fatalf("%+v %v", u, err)
	}
	// A server that does not answer does not make the databases free.
	f.mu.Lock()
	f.fail["db.sizes"] = "down"
	f.mu.Unlock()
	s.measureDBs(context.Background())
	if u := s.usage(7); u.DiskBytes != 90<<20 {
		t.Errorf("%+v", u)
	}
	f.mu.Lock()
	delete(f.fail, "db.sizes")
	f.data["db.sizes"] = map[string]int64{"shop": 80 << 20, "old": 30 << 20}
	f.mu.Unlock()
	s.measureDBs(context.Background())
	if !s.overDisk(payUser) || s.checkLimit(payUser, "databases") == nil {
		t.Error("over the plan, and nobody noticed")
	}
	// Over it, a database can still be replaced by a smaller one.
	body := `{"token": "10-7-0123456789abcdef01234567", "size": 5, "empty": `
	if code, _ := as(s.handleDBImportStart, payUser, "POST", body+`false}`, "id", "10"); code != 403 {
		t.Error(code)
	}
	if code, v := as(s.handleDBImportStart, payUser, "POST", body+`true}`, "id", "10"); code != 202 {
		t.Error(code, v)
	}
}

// A dump that stops half way reaches the browser as a broken download.
func TestDBExport(t *testing.T) {
	s := testServer(t, `INSERT INTO users (id, login, role, password_hash) VALUES (7, 'olena', 'user', 'x')`,
		`INSERT INTO databases (id, engine, name, user_id) VALUES (10, 'mysql', 'shop', 7)`)
	sock := filepath.Join(t.TempDir(), "a.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	whole := make(chan bool, 1)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_, _ = bufio.NewReader(c).ReadBytes('\n')
			_, _ = io.WriteString(c, "{\"ok\":true}\n")
			_, _ = c.Write(append(binary.BigEndian.AppendUint32(nil, 5), "hello"...))
			if <-whole {
				_, _ = c.Write(make([]byte, 4))
			}
			c.Close()
		}
	}()
	s.agent = &agent.Client{Socket: sock}
	who := payUser
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.SetPathValue("id", "10")
		s.handleDBExport(w, r.WithContext(context.WithValue(r.Context(), ctxUser, who)))
	}))
	defer web.Close()
	for _, ok := range []bool{true, false} {
		whole <- ok
		res, err := http.Get(web.URL)
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != 200 || ok && string(b) != "hello" || (err == nil) != ok {
			t.Errorf("whole %v: %d %q %v", ok, res.StatusCode, b, err)
		}
	}
	who = payOther
	if res, err := http.Get(web.URL); err != nil || res.StatusCode != 404 {
		t.Error("another's database", err)
	}
	who = payUser
	s.transfers.Store(int64(10), "db_exporting")
	if res, err := http.Get(web.URL); err != nil || res.StatusCode != 409 {
		t.Error("two at a time", err)
	}
}
