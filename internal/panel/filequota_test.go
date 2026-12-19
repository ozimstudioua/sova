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

// An archive that unpacks for minutes leaves room for the client's saves.
func TestFileReservationLeavesSlack(t *testing.T) {
	s := testServer(t, billingSeed()...)
	s.must(t, "UPDATE hosting_plans SET disk_mb=1")
	s.must(t, "INSERT INTO sysusers(name,panel_user_id,disk_bytes) VALUES('anna',7,0)")
	f := fileScope{owner: "anna", payer: &User{ID: 7, Role: "user"}}
	room := int64(1 << 20)
	n, finish, ok := s.reserveFileSpace(httptest.NewRecorder(), f, -1)
	if !ok || n != room-fileSlack(room) || n >= room {
		t.Fatal(n)
	}
	defer finish(false)
	_, save, ok := s.reserveFileSpace(httptest.NewRecorder(), f, 4096)
	if !ok {
		t.Fatal("a small save failed while an extraction runs")
	}
	save(false)
	w := httptest.NewRecorder()
	if _, _, ok := s.reserveFileSpace(w, f, fileSlack(room)+1); ok || w.Code != 403 {
		t.Fatal("writes together went over the plan")
	}
}
