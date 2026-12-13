package agent

import (
	"compress/gzip"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
