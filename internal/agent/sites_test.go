package agent

import (
	"strings"
	"testing"
)

func spec() SiteSpec {
	return SiteSpec{ID: 7, Domain: "example.com", Aliases: []string{"shop.example.com"}, WWW: "redirect", User: "example_com_usr",
		DocRoot: "example.com", Mode: "php_fpm", PHPVersion: "8.3", Enabled: true, MaxBodyMB: 64,
		MemoryLimit: "256M", UploadMax: "64M", MaxExecTime: 60, MaxChildren: 10}
}

func TestValidate(t *testing.T) {
	ok := spec()
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	bad := []func(*SiteSpec){
		func(s *SiteSpec) { s.Domain = "Example.com" },
		func(s *SiteSpec) { s.Domain = "a;b.com" },
		func(s *SiteSpec) { s.User = "root" },
		func(s *SiteSpec) { s.User = "www-data" },
		func(s *SiteSpec) { s.DocRoot = "../etc" },
		func(s *SiteSpec) { s.DocRoot = "a/../../b" },
		func(s *SiteSpec) { s.DocRoot = "/abs" },
		func(s *SiteSpec) { s.DocRoot = "x y" },
		func(s *SiteSpec) { s.Aliases = []string{"evil.com;\n include /etc/shadow"} },
		func(s *SiteSpec) { s.Aliases = []string{"www.example.com"} },
		func(s *SiteSpec) { s.PHPVersion = "8.3;" },
		func(s *SiteSpec) { s.MemoryLimit = "256M\nphp_admin_value[x]=1" },
		func(s *SiteSpec) { s.Mode = "proxy"; s.ProxyPort = 22 },
		func(s *SiteSpec) { s.Mode = "cgi" },
	}
	for i, mut := range bad {
		s := spec()
		mut(&s)
		if s.Validate() == nil {
			t.Errorf("case %d: invalid spec accepted: %+v", i, s)
		}
	}
}

func TestRender(t *testing.T) {
	for _, mode := range []string{"php_fpm", "apache", "static", "proxy", "panel", "billing"} {
		s := spec()
		s.Mode = mode
		s.ProxyPort = 3000
		conf, err := render("nginx-site.conf.tmpl", &s)
		if err != nil {
			t.Fatal(err)
		}
		c := string(conf)
		for _, want := range []string{
			"server_name example.com shop.example.com;",
			"server_name www.example.com;",
			"/var/www/example_com_usr/data/logs/example.com-frontend.access.log",
			"root /var/www/example_com_usr/data/www/example.com;",
			"disable_symlinks if_not_owner",
		} {
			if !strings.Contains(c, want) {
				t.Errorf("%s: missing %q in\n%s", mode, want, c)
			}
		}
		switch mode {
		case "php_fpm":
			if !strings.Contains(c, "fastcgi_pass unix:/run/php/sova-site-7.sock;") {
				t.Errorf("php_fpm: no fastcgi_pass")
			}
		case "apache":
			if !strings.Contains(c, "proxy_pass http://127.0.0.1:81;") {
				t.Errorf("apache: no proxy to Apache")
			}
		case "proxy":
			if !strings.Contains(c, "proxy_pass http://127.0.0.1:3000;") {
				t.Errorf("proxy: no proxy_pass")
			}
		case "panel", "billing":
			if !strings.Contains(c, "proxy_pass http://unix:/run/sova-web/panel.sock;") || !strings.Contains(c, "X-Sova-Site "+mode+";") {
				t.Errorf("%s: no proxy_pass to the panel", mode)
			}
		}
	}
	s := spec()
	s.WWW = "alias"
	a, _ := render("apache-site.conf.tmpl", &s)
	if !strings.Contains(string(a), "ServerAlias shop.example.com www.example.com") || !strings.Contains(string(a), "fcgi://sova-site-7/") {
		t.Errorf("apache vhost:\n%s", a)
	}
	p, _ := render("fpm-pool.conf.tmpl", &s)
	for _, want := range []string{"[sova-site-7]", "user = example_com_usr", "open_basedir] = /var/www/example_com_usr/data/", "memory_limit] = 256M"} {
		if !strings.Contains(string(p), want) {
			t.Errorf("pool: missing %q", want)
		}
	}
	s.Enabled = false
	d, _ := render("nginx-site.conf.tmpl", &s)
	if !strings.Contains(string(d), "return 503;") || strings.Contains(string(d), "fastcgi_pass") {
		t.Errorf("disabled site still serves:\n%s", d)
	}
}

func TestRenderSSL(t *testing.T) {
	base := SiteSpec{ID: 7, Domain: "example.com", WWW: "redirect", User: "example_com_usr", DocRoot: "example.com",
		Mode: "static", Enabled: true, MaxBodyMB: 64, MemoryLimit: "256M", UploadMax: "64M", MaxExecTime: 60, MaxChildren: 5}

	s := base
	s.SSL, s.ForceHTTPS, s.HSTS = true, true, true
	out, err := render("nginx-site.conf.tmpl", &s)
	if err != nil {
		t.Fatal(err)
	}
	conf := string(out)
	for _, want := range []string{
		"return 301 https://example.com$request_uri;", // www redirect goes straight to https
		"return 301 https://$host$request_uri;",       // http -> https
		"ssl_certificate /etc/sova/ssl/site-7/fullchain.pem;",
		"Strict-Transport-Security",
	} {
		if !strings.Contains(conf, want) {
			t.Errorf("forced HTTPS config lacks %q:\n%s", want, conf)
		}
	}
	if strings.Count(conf, "root /var/www/") != 1 {
		t.Errorf("site body must appear once (HTTPS server only):\n%s", conf)
	}

	s = base
	s.SSL = true
	out, _ = render("nginx-site.conf.tmpl", &s)
	conf = string(out)
	if strings.Contains(conf, "https://$host") || strings.Contains(conf, "Strict-Transport") {
		t.Errorf("optional HTTPS must not redirect or send HSTS:\n%s", conf)
	}
	if !strings.Contains(conf, "return 301 $scheme://example.com$request_uri;") {
		t.Errorf("www redirect must keep the scheme:\n%s", conf)
	}

	s = base
	out, _ = render("nginx-site.conf.tmpl", &s)
	if strings.Contains(string(out), "ssl") {
		t.Errorf("plain site must not mention TLS:\n%s", out)
	}
}

func TestCertNames(t *testing.T) {
	for n, want := range map[string]bool{"example.com": true, "*.example.com": true, "*.*.example.com": false, "a.*.example.com": false, "*": false} {
		if ValidCertName(n) != want {
			t.Errorf("ValidCertName(%q) = %v", n, !want)
		}
	}
}

func TestPoolPHPExtra(t *testing.T) {
	s := spec()
	p, err := render("fpm-pool.conf.tmpl", &s)
	if err != nil || !strings.Contains(string(p), "pm = ondemand") || !strings.Contains(string(p), "post_max_size] = 64M") {
		t.Fatalf("default pool: %v\n%s", err, p)
	}
	s.PHP = PHPExtra{PM: "dynamic", MaxRequests: 500, Ini: map[string]string{
		"post_max_size": "200M", "date.timezone": "Europe/Kyiv", "disable_functions": "exec,system", "error_reporting": "E_ALL & ~E_DEPRECATED"}}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	p, _ = render("fpm-pool.conf.tmpl", &s)
	for _, want := range []string{"pm = dynamic", "pm.start_servers = 2", "pm.max_requests = 500", "php_value[post_max_size] = 200M",
		"php_value[date.timezone] = Europe/Kyiv", "php_admin_value[disable_functions] = exec,system", "php_value[error_reporting] = E_ALL & ~E_DEPRECATED"} {
		if !strings.Contains(string(p), want) {
			t.Errorf("pool: missing %q\n%s", want, p)
		}
	}
	if strings.Count(string(p), "post_max_size") != 1 {
		t.Errorf("post_max_size twice:\n%s", p)
	}
	for k, v := range map[string]string{"open_basedir": "/", "auto_prepend_file": "/tmp/x.php", "date.timezone": "${HOME}", "x": "a\nb", "precision": `1"`, "Bad Key": "1"} {
		s.PHP.Ini = map[string]string{k: v}
		if s.Validate() == nil {
			t.Errorf("%s=%q accepted", k, v)
		}
	}
}

func TestPoolLegacy(t *testing.T) {
	s := spec()
	s.PHP.Legacy = true
	b, err := render("fpm-pool.conf.tmpl", &s)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"auto_prepend_file] = /usr/local/share/sova/legacy.php", ":/usr/local/share/sova/\n"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("missing %q in\n%s", want, b)
		}
	}
}

func TestStaticSpeed(t *testing.T) {
	for _, mode := range []string{"static", "php_fpm", "apache", "proxy"} {
		s := spec()
		s.Mode = mode
		s.SpeedDays = 7
		s.SpeedGzip = true
		c, err := render("nginx-site.conf.tmpl", &s)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(c), "gzip on;") != (mode != "proxy") {
			t.Fatal(mode, string(c))
		}
		// The pages themselves too, each place once: nginx takes no doubles.
		pages := map[string][]string{"static": {"location / {"}, "php_fpm": {"location / {", `location ~ \.php$ {`}, "apache": {"location / {"}}[mode]
		for _, meter := range []bool{false, true} {
			s.AnalyticsMeter, s.AnalyticsInsert = meter, meter
			c, err := render("nginx-site.conf.tmpl", &s)
			if err != nil {
				t.Fatal(err)
			}
			for _, page := range pages {
				i := strings.LastIndex(string(c), page)
				body, _, _ := strings.Cut(string(c)[max(i, 0):], "\n    }")
				if i < 0 || strings.Count(body, "gzip on;") != 1 {
					t.Fatal(mode, meter, body)
				}
			}
		}
		if mode != "proxy" && strings.Count(string(c), "expires 7d;") != 1 {
			t.Fatal(mode, string(c))
		}
		if mode == "php_fpm" && !strings.Contains(string(c), "try_files $uri /index.php?$args;") {
			t.Fatal(string(c))
		}
	}
	s := spec()
	s.SpeedDays = -1
	if s.Validate() == nil {
		t.Fatal("invalid browser cache duration")
	}
}
