package panel

import (
	"net/http/httptest"
	"testing"
)

func TestFileReservations(t *testing.T) {
	s := testServer(t, billingSeed()...)
	s.must(t, "UPDATE hosting_plans SET disk_mb=1")
	s.must(t, "INSERT INTO sysusers(name,panel_user_id,disk_bytes) VALUES('anna',7,1048566)")
	f := fileScope{owner: "anna", payer: &User{ID: 7, Role: "user"}}
	n, finish, ok := s.reserveFileSpace(httptest.NewRecorder(), f, 6)
	if !ok || n != 6 {
		t.Fatal(n)
	}
	w := httptest.NewRecorder()
	if _, _, ok := s.reserveFileSpace(w, f, 5); ok || w.Code != 403 {
		t.Fatal("parallel writes share one budget")
	}
	finish(false)
	n, finish, ok = s.reserveFileSpace(httptest.NewRecorder(), f, 10)
	if !ok || n != 10 {
		t.Fatal(n)
	}
	finish(true)
	if _, _, ok := s.reserveFileSpace(httptest.NewRecorder(), f, -1); ok {
		t.Fatal("full account allowed extraction")
	}
	missing := int64(99)
	if s.payerOf(&missing) != nil {
		t.Fatal("unavailable account must not bypass plan")
	}
}
