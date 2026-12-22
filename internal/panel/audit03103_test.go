package panel

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"sova/internal/agent"
)

func TestRedactValuesNotNames(t *testing.T) {
	for in, want := range map[string]string{
		`define('DB_PASSWORD', 'MyPassword123');`:                `define('DB_PASSWORD', '***');`,
		`'password' => 'password2024',`:                          `'password' => '***',`,
		`{"token": "token-abc", "x": 1}`:                         `{"token": "***", "x": 1}`,
		`$p = $dev ? 'password1' : 'secret2';`:                   `$p = $dev ? '***' : '***';`,
		`login("root", "secretpass")`:                            `login("***", "***")`,
		`if (isset($_POST['password'])) {`:                       `if (isset($_POST['password'])) {`,
		`<input type="password" name="password" value="hunter">`: `<input type="password" name="password" value="***">`,
		`<db_password>hunter22</db_password>`:                    `<db_password>***</db_password>`,
		`new PDO("mysql://user:hunter22@localhost/db")`:          `new PDO("mysql://user:***@localhost/db")`,
		`<label for="password">Password</label>`:                 `<label for="password">Password</label>`,
	} {
		if got := redact(in); got != want {
			t.Errorf("%s\n got %s\nwant %s", in, got, want)
		}
	}
	for _, p := range []string{"config/parameters.yml", "app.ini", "storage/laravel.log", "wp-config.php"} {
		if !fixSecret.MatchString(p) {
			t.Error("shown to the model:", p)
		}
	}
}

func TestTokenLeavesAdministratorsAlone(t *testing.T) {
	s, _ := twoClients(t)
	s.must(t, `INSERT INTO users (id, login, role, password_hash) VALUES (2, 'second', 'admin', 'x')`)
	call := func(token bool, method, id, body string) int {
		r := httptest.NewRequest(method, "/api/users/"+id, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.SetPathValue("id", id)
		r = r.WithContext(context.WithValue(r.Context(), ctxUser, &User{ID: 1, Login: "root", Role: "admin", Status: "active", ViaToken: token}))
		w := httptest.NewRecorder()
		switch method {
		case "POST":
			s.handleUserCreate(w, r)
		case "PATCH":
			s.handleUserUpdate(w, r)
		case "DELETE":
			s.handleUserDelete(w, r)
		}
		return w.Code
	}
	for _, c := range [][3]string{
		{"POST", "", `{"login":"shadow","role":"admin","password":"long-enough-password"}`},
		{"PATCH", "1", `{"password":""}`},
		{"PATCH", "2", `{"reset_totp":true}`},
		{"PATCH", "7", `{"role":"admin"}`},
		{"DELETE", "2", ``},
	} {
		if code := call(true, c[0], c[1], c[2]); code != 403 {
			t.Error(c, code)
		}
	}
	if code := call(true, "PATCH", "7", `{"password":""}`); code != 200 {
		t.Error("a client's password by a token:", code)
	}
	if code := call(false, "PATCH", "2", `{"password":""}`); code != 200 {
		t.Error("an administrator by a person:", code)
	}
}

func TestDueAuditDoesNotBlockTheRow(t *testing.T) {
	s, _ := twoClients(t)
	s.must(t, `UPDATE sites SET trashed=1 WHERE id=1`)
	s.must(t, `INSERT INTO site_audits(site_id,user_id,options,report,checked,next_check,revision) VALUES(1,1,'{"weekly":true}','{}',1,1,'a')`)
	s.dueAudit(context.Background())
	var next int64
	if err := s.db.QueryRow(`SELECT next_check FROM site_audits WHERE site_id=1`).Scan(&next); err != nil || next < 1000 {
		t.Fatal(next, err)
	}
}

func TestDoctorChangeGoesOnAndUndoes(t *testing.T) {
	s, f := twoClients(t)
	run := func(c doctorChanges, undo bool) (doctorChanges, error) {
		data, _ := json.Marshal(c)
		s.must(t, `INSERT INTO db_doctor_ai(db_id,user_id,changes) VALUES(1,7,?) ON CONFLICT(db_id,user_id) DO UPDATE SET changes=excluded.changes`, data)
		p, _ := json.Marshal(doctorTask{DB: 1, User: 7, Undo: undo})
		err := s.taskDoctorChange(context.Background(), string(p), func(string, ...any) {})
		_, got := s.doctorAI(1, 7)
		return *got, err
	}
	add := doctorChange{Op: "add_index", Table: "t", Index: "idx_a", Columns: []string{"a"}}
	drop := doctorChange{Op: "drop_index", Table: "t", Index: "idx_b"}
	before := &agent.DoctorIndexDef{Name: "idx_b", Columns: []string{"b"}}
	// The first was done before a restart: only the second one runs.
	got, err := run(doctorChanges{Status: "running", Items: []doctorDone{{Change: add, OK: true}, {Change: drop}}}, false)
	if calls := f.all("db.doctor.index"); err != nil || got.Status != "done" || len(calls) != 1 || !strings.Contains(calls[0], "idx_b") {
		t.Fatal(got, err, calls)
	}
	// An undo that fails can be tried again.
	f.fail["db.doctor.index"] = "locked"
	items := []doctorDone{{Change: drop, OK: true, Before: before}}
	if got, err = run(doctorChanges{Status: "undoing", Items: items}, true); err == nil || got.Status != "done" || !got.Items[0].OK {
		t.Fatal(got, err)
	}
	delete(f.fail, "db.doctor.index")
	if got, err = run(got, true); err != nil || got.Status != "undone" || got.Items[0].OK || got.Items[0].Error != "" {
		t.Fatal(got, err)
	}
	if calls := f.all("db.doctor.index"); !strings.Contains(calls[len(calls)-1], `"Undo":true`) {
		t.Fatal(calls)
	}
	// The database is in the trash: not busy for ever.
	s.must(t, `UPDATE databases SET trashed=1 WHERE id=1`)
	if got, err = run(doctorChanges{Status: "running", Items: []doctorDone{{Change: add}}}, false); err == nil || got.Status != "done" {
		t.Fatal(got, err)
	}
}
