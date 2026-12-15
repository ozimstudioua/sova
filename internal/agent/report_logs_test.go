package agent

import (
	"compress/gzip"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReportHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "access.log")
	f, err := os.Create(path + ".2.gz")
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	gz.Write([]byte("old\n"))
	if err = gz.Close(); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err = os.WriteFile(path+".1", []byte("yesterday\n"), 0600); err != nil {
		t.Fatal(err)
	}
	check := func(history bool, want string) {
		v, e := reportLogs(context.Background(), path, history)
		if e != nil {
			t.Fatal(e)
		}
		data := v.(map[string]any)
		if data["truncated"] != false || strings.Join(data["lines"].([]string), ",") != want {
			t.Fatal(data)
		}
	}
	check(false, "")
	if err = os.WriteFile(path, []byte("now\n"), 0600); err != nil {
		t.Fatal(err)
	}
	check(true, "old,yesterday,now")
	check(false, "now")
}
func TestPerformanceTemplate(t *testing.T) {
	s := spec()
	s.SpeedTTL = 30
	s.SpeedEpoch = strings.Repeat("a", 32)
	s.AnalyticsMeter = true
	for _, mode := range []string{"apache", "php_fpm", "static"} {
		s.Mode = mode
		b, e := render("nginx-site.conf.tmpl", &s)
		if e != nil {
			t.Fatal(e)
		}
		for k, want := range map[string]bool{"proxy_cache_path": mode == "apache", "fastcgi_cache_path": mode == "php_fpm", "sova-counter.js": true, "$http_cookie": mode != "static", "$upstream_http_set_cookie": mode != "static"} {
			if strings.Contains(string(b), k) != want {
				t.Fatalf("%s: %s", mode, k)
			}
		}
	}
	s.Mode = "php_fpm"
	s.Staging = true
	if s.PageCache() {
		t.Fatal("staging")
	}
	s.Staging = false
	s.AuthUser = "private"
	if s.PageCache() {
		t.Fatal("private")
	}
	s.AuthUser = ""
	s.SpeedEpoch = "untrusted"
	if s.Validate() == nil {
		t.Fatal("invalid epoch")
	}
}

func TestReportDay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "access.log")
	day := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	line := func(at time.Time, what string) string {
		return `192.0.2.1 - - [` + at.Format("02/Jan/2006:15:04:05 -0700") + `] "GET /` + what + ` HTTP/2.0" 200 1 "-" "-"` + "\n"
	}
	put := func(name, text string, at time.Time) {
		f, err := os.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(name, ".gz") {
			gz := gzip.NewWriter(f)
			gz.Write([]byte(text))
			gz.Close()
		} else {
			f.Write([]byte(text))
		}
		f.Close()
		os.Chtimes(name, at, at)
	}
	put(path, line(day.Add(20*time.Hour), "c")+line(day.Add(24*time.Hour), "next"), day.Add(30*time.Hour))
	put(path+".1", line(day.Add(9*time.Hour), "b")+"garbage\n", day.Add(19*time.Hour))
	put(path+".2.gz", line(day.Add(-time.Hour), "before")+line(day.In(time.FixedZone("", 7200)), "a"), day.Add(8*time.Hour))
	put(path+".3.gz", "not read", day.Add(-50*time.Hour))
	v, err := reportDay(t.Context(), path, day.Unix(), day.Unix(), day.Add(24*time.Hour).Unix())
	if err != nil {
		t.Fatal(err)
	}
	lines := v.(map[string]any)["lines"].([]string)
	if len(lines) != 3 || !strings.Contains(lines[0], "/a ") || !strings.Contains(lines[1], "/b ") || !strings.Contains(lines[2], "/c ") || v.(map[string]any)["truncated"] != false {
		t.Fatal(v)
	}
	put(path+".1", strings.Repeat(line(day.Add(9*time.Hour), "many"), 120000), day.Add(19*time.Hour))
	v, _ = reportDay(t.Context(), path, day.Unix(), day.Unix(), day.Add(24*time.Hour).Unix())
	lines = v.(map[string]any)["lines"].([]string)
	if len(lines) > 100000 || len(lines) < 80000 || !strings.Contains(lines[len(lines)-1], "/c ") || v.(map[string]any)["truncated"] != true {
		t.Fatal(len(lines))
	}
	// What is left out is only from the time before: the period itself is whole.
	v, _ = reportDay(t.Context(), path, day.Unix(), day.Add(10*time.Hour).Unix(), day.Add(24*time.Hour).Unix())
	if lines = v.(map[string]any)["lines"].([]string); v.(map[string]any)["truncated"] != false || !strings.Contains(lines[len(lines)-1], "/c ") {
		t.Fatal(len(lines), v.(map[string]any)["truncated"])
	}
	// A log larger than the tail of reportLogs is still read whole.
	put(path+".1", strings.Repeat(line(day.Add(9*time.Hour), strings.Repeat("x", 200)), 60000), day.Add(19*time.Hour))
	v, _ = reportDay(t.Context(), path, day.Unix(), day.Unix(), day.Add(24*time.Hour).Unix())
	if n := len(v.(map[string]any)["lines"].([]string)); n != 60002 || v.(map[string]any)["truncated"] != false {
		t.Fatal(n, v.(map[string]any)["truncated"])
	}
}
