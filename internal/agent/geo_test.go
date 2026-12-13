package agent

import (
	"compress/gzip"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUpdateGeo(t *testing.T) {
	var asked []string
	body := "data \xab\xcd\xefMaxMind.com"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Path)
		if r.URL.Path == "/2027-01" {
			http.NotFound(w, r)
			return
		}
		gz := gzip.NewWriter(w)
		gz.Write([]byte(body))
		gz.Close()
	}))
	defer srv.Close()
	was := geoURL
	geoURL = srv.URL + "/%s"
	defer func() { geoURL = was }()
	file := filepath.Join(t.TempDir(), "geo", "country.mmdb")
	step := func(day, want string) {
		t.Helper()
		asked = nil
		now, _ := time.Parse("2006-01-02", day)
		if err := updateGeo(t.Context(), file, now); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(asked, ","); got != want {
			t.Fatalf("%s: asked %q, want %q", day, got, want)
		}
		if b, _ := os.ReadFile(file); string(b) != body {
			t.Fatal("content")
		}
	}
	step("2026-12-13", "/2026-12")
	step("2026-12-31", "")
	step("2027-01-01", "/2027-01") // not out yet: December's stays
	step("2027-02-03", "/2027-02")
	body = "<html>"
	if now := time.Date(2027, 5, 3, 0, 0, 0, 0, time.UTC); updateGeo(t.Context(), file, now) == nil {
		t.Fatal("took a page for a database")
	}
	if b, _ := os.ReadFile(file); string(b) == body {
		t.Fatal("the good list is gone")
	}
}
