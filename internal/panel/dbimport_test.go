package panel

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"sova/internal/agent"
)

func TestDBImportAPI(t *testing.T) {
	s := testServer(t,
		`INSERT INTO hosting_plans (id, name, disk_mb) VALUES (1, 'small', 100)`,
		`INSERT INTO users (id, login, role, password_hash, plan_id) VALUES (1, 'root', 'admin', 'x', NULL), (7, 'olena', 'user', 'x', 1), (8, 'other', 'user', 'x', 1)`,
		`INSERT INTO sysusers (id, name, panel_user_id, disk_bytes) VALUES (70, 'olena', 7, 0), (80, 'other', 8, 0)`,
		`INSERT INTO databases (id, engine, name, user_id) VALUES (10, 'mysql', 'shop', 7), (11, 'mysql', 'bare', 7)`,
		`INSERT INTO db_users (database_id, engine, name) VALUES (10, 'mysql', 'shop'), (10, 'mysql', 'shop2')`)
	f := withAgent(t, s)

	for _, c := range []struct {
		u    *User
		id   string
		body string
		want int
		code string
	}{
		{payOther, "10", `{"size": 5}`, 404, "not_found"},
		{payUser, "11", `{"size": 5}`, 409, "db_no_user"},
		{payUser, "10", `{"size": 0}`, 400, "bad_request"},
		{payUser, "10", `{"size": 104857601}`, 403, "plan_limit"},
	} {
		if code, v := as(s.handleDBImportUpload, c.u, "POST", c.body, "id", c.id); code != c.want || v["error"] != c.code {
			t.Errorf("%s %s: %d %v", c.id, c.body, code, v)
		}
	}
	code, v := as(s.handleDBImportUpload, payUser, "POST", `{"size": 5}`, "id", "10")
	token, _ := v["token"].(string)
	if code != 201 || !strings.HasPrefix(token, "10-7-") || !agent.ValidImportToken(token) {
		t.Fatal(code, v)
	}

	// Another's upload, and one for another database, are not there.
	for _, u := range []*User{payAdmin, payOther} {
		if code, _ := as(s.handleDBImportStart, u, "POST", fmt.Sprintf(`{"token": %q, "size": 5}`, token), "id", "10"); code != 404 {
			t.Errorf("%s started another's upload: %d", u.Login, code)
		}
		if code, _ := as(s.handleDBImportReceived, u, "GET", "", "id", "10", "token", token); code != 404 {
			t.Errorf("%s sees another's upload: %d", u.Login, code)
		}
	}
	// Files of other owners, and what is in the trash, cannot be read.
	for body, want := range map[string]int{
		`{"owner": "other", "path": "a.sql"}`:    404,
		`{"owner": "olena", "path": ""}`:         400,
		`{"owner": "olena", "path": ".trash/a"}`: 400,
	} {
		if code, _ := as(s.handleDBImportStart, payUser, "POST", body, "id", "10"); code != want {
			t.Errorf("%s: %d", body, code)
		}
	}

	code, v = as(s.handleDBImportStart, payUser, "POST", fmt.Sprintf(`{"token": %q, "size": 5, "name": "a.sql", "empty": true}`, token), "id", "10")
	if code != 202 {
		t.Fatal(code, v)
	}
	// One at a time, and the database stays meanwhile.
	if code, v := as(s.handleDBImportStart, payUser, "POST", `{"owner": "olena", "path": "a.sql"}`, "id", "10"); code != 409 || v["error"] != "db_importing" {
		t.Error(code, v)
	}
	if code, v := as(s.handleDBDelete, payUser, "DELETE", "", "id", "10"); code != 409 {
		t.Error(code, v)
	}
	if !s.runNext(context.Background(), "dbimport") {
		t.Fatal("the lane did not take the import")
	}
	var p agent.DBImportParams
	_ = json.Unmarshal([]byte(f.all("db.import")[0]), &p)
	if p.Name != "shop" || len(p.Users) != 2 || p.Users[0] != "shop" || !p.Empty || p.MaxBytes != 100<<20 || p.Size != 5 || p.Token != token {
		t.Errorf("%+v", p)
	}
	state := func() map[string]any {
		t.Helper()
		_, v := as(s.handleDBImportState, payUser, "GET", "", "id", "10")
		m, _ := v["import"].(map[string]any)
		return m
	}
	if x := state(); x["status"] != "done" || x["file"] != "a.sql" {
		t.Error(x)
	}

	// A failure is explained, and a whole upload can be tried again.
	f.fail["db.import"] = "MariaDB: ERROR 1050 (42S01) at line 1: Table 'a' already exists"
	f.mu.Lock()
	f.data = map[string]any{"db.import_status": agent.DBImportState{Received: 5}}
	f.mu.Unlock()
	start := fmt.Sprintf(`{"token": %q, "size": 5}`, token)
	if code, _ := as(s.handleDBImportStart, payUser, "POST", start, "id", "10"); code != 202 {
		t.Fatal(code)
	}
	s.runNext(context.Background(), "dbimport")
	if x := state(); x["status"] != "failed" || x["code"] != "exists" || x["token"] != token {
		t.Error(x)
	}

	// Cancelled while it waits.
	if code, _ := as(s.handleDBImportStart, payUser, "POST", start, "id", "10"); code != 202 {
		t.Fatal(code)
	}
	if code, _ := as(s.handleDBImportCancel, payOther, "DELETE", "", "id", "10"); code != 404 {
		t.Error(code)
	}
	if code, _ := as(s.handleDBImportCancel, payUser, "DELETE", "", "id", "10"); code != 200 || s.runNext(context.Background(), "dbimport") {
		t.Error("a cancelled import ran", code)
	}
	if x := state(); x["code"] != "cancel" {
		t.Error(x)
	}
}
