package panel

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// A local module works without a license, for administrators only, and the
// panel cannot put one in.
func TestLocalModules(t *testing.T) {
	wasDir := modulesDir
	modulesDir = t.TempDir()
	defer func() { modulesDir = wasDir }()
	s := testServer(t)
	_ = os.MkdirAll(filepath.Join(modulesDir, "x-own"), 0o755)
	_ = os.WriteFile(filepath.Join(modulesDir, "x-own", "module.json"), []byte(`{"name":"x-own","version":"0.1.0","clients":true,"title":{"uk":"Моє"}}`), 0o644)

	if a := s.activeModules(&User{Role: "admin"}); len(a) != 1 || a[0].Title["uk"] != "Моє" {
		t.Fatal("admin", a)
	}
	for _, u := range []*User{{ID: 5, Role: "user", AI: "on", Analytics: "on"}, {ID: 5, Role: "user", Impersonator: "admin"}} {
		if a := s.activeModules(u); len(a) != 0 || s.moduleAllowed(u, "x-own") {
			t.Fatal("a client sees it", a)
		}
	}
	if i := s.moduleIssues(); len(i) != 0 {
		t.Fatal("issues", i)
	}
	r := httptest.NewRequest("POST", "/api/modules/x-own", nil)
	r.SetPathValue("name", "x-own")
	r = r.WithContext(context.WithValue(r.Context(), ctxUser, &User{ID: 1, Role: "admin"}))
	w := httptest.NewRecorder()
	if s.handleModule(w, r); w.Code != 404 {
		t.Fatal("installed from the panel", w.Code)
	}
}
