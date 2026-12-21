package panel

import (
	"context"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestMenuSave(t *testing.T) {
	s := testServer(t, `INSERT INTO users (id, login, role, password_hash) VALUES (7, 'a', 'user', 'x'), (8, 'b', 'user', 'x')`)
	put := func(body string) int {
		r := httptest.NewRequest("PUT", "/api/profile/menu", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.handleMenuSave(w, r.WithContext(context.WithValue(r.Context(), ctxUser, &User{ID: 7, Role: "user"})))
		return w.Code
	}
	if c := put(`{"order":["server","fav"],"hidden":["cron"],"fav":["x-amdir"]}`); c != 200 {
		t.Fatal(c)
	}
	want := &menuPrefs{[]string{"server", "fav"}, []string{"cron"}, []string{"x-amdir"}}
	if m := s.menuOf(7); !reflect.DeepEqual(m, want) {
		t.Fatal(m)
	}
	if s.menuOf(8) != nil {
		t.Fatal("another user's menu changed")
	}
	for _, bad := range []string{`{"fav":["a","a"]}`, `{"hidden":["<b>"]}`} {
		if c := put(bad); c != 400 {
			t.Error(bad, c)
		}
	}
	if !reflect.DeepEqual(s.menuOf(7), want) {
		t.Error("a refused menu was kept")
	}
	if put(`{}`); s.menuOf(7) != nil {
		t.Error("not reset")
	}
}
