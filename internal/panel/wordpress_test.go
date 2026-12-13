package panel

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sova/internal/agent"
)

func TestWordPressAccess(t *testing.T) {
	s, f := twoClients(t)
	pub, priv, _ := ed25519.GenerateKey(nil)
	key, dir := supportPublicKey, modulesDir
	supportPublicKey, modulesDir = base64.StdEncoding.EncodeToString(pub), t.TempDir()
	defer func() { supportPublicKey, modulesDir = key, dir }()
	folder := filepath.Join(modulesDir, "wordpress")
	if err := os.Mkdir(folder, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "module.json"), []byte(`{"name":"wordpress","version":"0.1.0","clients":true}`), 0644); err != nil {
		t.Fatal(err)
	}
	s.must(t, "INSERT INTO hosting_plans(id,name,wordpress) VALUES(1,'pro',1)")
	s.must(t, "UPDATE users SET plan_id=1 WHERE id=7")
	s.must(t, "UPDATE sites SET status='active',enabled=1,mode='php_fpm'")
	s.must(t, "UPDATE databases SET site_id=1 WHERE id=1")
	anna, err := scanUser(s.db.QueryRow("SELECT " + userCols + " FROM users WHERE id=7"))
	if err != nil {
		t.Fatal(err)
	}
	request := func(u *User, id, body string, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		r.SetPathValue("id", id)
		r = r.WithContext(context.WithValue(r.Context(), ctxUser, u))
		if body == "" {
			s.handleWordPress(w, r)
		} else {
			s.handleWordPressUpdate(w, r)
		}
		if w.Code != want {
			t.Fatalf("got %d, want %d: %s", w.Code, want, w.Body)
		}
	}
	request(anna, "1", "", 403)
	if err := s.setSetting(licenseKey, signLicense(priv, s.panelID(), map[string]string{"wordpress": "2099-01-01"})); err != nil {
		t.Fatal(err)
	}
	request(tBohd, "2", "", 403)
	request(anna, "2", "", 404)
	request(anna, "2", `{"kind":"all"}`, 404)
	anna.Impersonator = "root"
	if !s.moduleAllowed(anna, "wordpress") {
		t.Fatal("an administrator signed in as the client does not see what the client sees")
	}
	if s.mayUse(anna, agent.ModuleInfo{Name: "ai", Clients: true}) {
		t.Fatal("the client's assistant is open to the administrator")
	}
	anna.Impersonator = ""
	request(anna, "1", `{"kind":"plugin","name":"--all"}`, 400)
	request(anna, "1", "", 200)
	request(anna, "1", `{"kind":"all"}`, 409)
	s.must(t, "INSERT INTO db_users(database_id,engine,name) VALUES(1,'mysql','anna_db')")
	request(anna, "1", `{"kind":"all"}`, 202)
	s.must(t, "UPDATE hosting_plans SET wordpress=0")
	var params string
	if err := s.db.QueryRow("SELECT params FROM tasks WHERE kind='wordpress.update'").Scan(&params); err != nil {
		t.Fatal(err)
	}
	if err := s.taskWordPress(context.Background(), 1, params, t.Logf); err == nil || err.Error() != "WordPress access revoked" {
		t.Fatal(err)
	}
	if len(f.all("wordpress.manage")) != 1 {
		t.Fatal("unexpected agent calls")
	}
}
