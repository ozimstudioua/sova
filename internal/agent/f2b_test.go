package agent

import (
	"errors"
	"os"
	"regexp"
	"strings"
	"testing"
)

// fail2ban's <HOST> as a plain address group, enough to check the patterns.
func f2bRe(t *testing.T, filter, key string) *regexp.Regexp {
	for _, line := range strings.Split(filter, "\n") {
		if v, ok := strings.CutPrefix(line, key+" = "); ok {
			return regexp.MustCompile(strings.ReplaceAll(v, "<HOST>", `(?P<host>[0-9a-f.:]+)`))
		}
	}
	t.Fatalf("no %s", key)
	return nil
}

func TestF2BFilters(t *testing.T) {
	fail404, ign404 := f2bRe(t, f2bFilter404Text, "failregex"), f2bRe(t, f2bFilter404Text, "ignoreregex")
	scan := f2bRe(t, f2bFilterScanText, "failregex")
	cases := []struct {
		line          string
		is404, static bool
		isScan        bool
	}{
		{`1.2.3.4 - - [10/Dec/2026:17:39:14 +0100] "GET /nope HTTP/1.1" 404 162 "-" "x"`, true, false, false},
		{`1.2.3.4 - - [10/Dec/2026:17:39:14 +0100] "GET /a/b.css?v=2 HTTP/1.1" 404 162 "-" "x"`, true, true, false},
		{`1.2.3.4 - - [10/Dec/2026:17:39:14 +0100] "GET / HTTP/1.1" 200 162 "-" "x"`, false, false, false},
		{`2a03::1 - - [10/Dec/2026:17:39:14 +0100] "GET /.env HTTP/1.1" 404 162 "-" "x"`, true, false, true},
		{`1.2.3.4 - - [10/Dec/2026:17:39:14 +0100] "GET /site/.git/config HTTP/1.1" 403 162 "-" "x"`, false, false, true},
		{`1.2.3.4 - - [10/Dec/2026:17:39:14 +0100] "GET /.env HTTP/1.1" 200 162 "-" "x"`, false, false, false},
		{`1.2.3.4 - - [10/Dec/2026:17:39:14 +0100] "GET /environment HTTP/1.1" 404 162 "-" "x"`, true, false, false},
	}
	for _, c := range cases {
		if got := fail404.MatchString(c.line); got != c.is404 {
			t.Errorf("404 %v: %s", got, c.line)
		}
		if got := ign404.MatchString(c.line); got != c.static {
			t.Errorf("static %v: %s", got, c.line)
		}
		if got := scan.MatchString(c.line); got != c.isScan {
			t.Errorf("scan %v: %s", got, c.line)
		}
	}
}

// The probes a bot tried on a live server, and addresses that are not probes.
func TestF2BScanPaths(t *testing.T) {
	// The filter file writes "%%" for "%".
	scan := f2bRe(t, strings.ReplaceAll(f2bFilterScanText, "%%", "%"), "failregex")
	for path, want := range map[string]bool{
		"/.npmrc": true, "/.netrc": true, "/.pypirc": true, "/.git-credentials": true,
		"/.kube/config": true, "/.docker/config.json": true, "/.env~": true, "/.env.swp": true,
		"/%2eenv": true, "/%2fbackend%2f%2eenv": true, "/%2f%2eaws%2fcredentials": true,
		"/wp-config.php~": true, "/app/.env": true,
		"/wp-config.php": false, "/environment": false, "/docs/npmrc-guide": false, "/.well-known/acme-challenge/x": false,
	} {
		line := `1.2.3.4 - - [19/Dec/2026:19:58:43 +0200] "GET ` + path + ` HTTP/1.1" 403 180 "-" "x"`
		if scan.MatchString(line) != want {
			t.Errorf("%s: want %v", path, want)
		}
	}
}

func TestFlood(t *testing.T) {
	old := F2BConfig{}
	if err := old.Validate(); err != nil || old.Flood.Enabled || !DefaultF2BConfig().Flood.Enabled {
		t.Fatalf("a new server gets the limit, saved settings keep without it: %v %+v", err, old.Flood)
	}
	bad := F2BConfig{Flood: &FloodConf{Enabled: true, Rate: 0, Burst: 1, Conns: 1}}
	if bad.Validate() == nil {
		t.Fatal("zero rate accepted")
	}
	zones, snippet := floodFiles(defaultFlood(), []string{"192.0.2.1/32"})
	if !strings.Contains(zones, "    192.0.2.1/32 1;\n}") || !strings.Contains(zones, "rate=5r/s") || !strings.Contains(snippet, "burst=50 nodelay") {
		t.Errorf("%s%s", zones, snippet)
	}
}

func TestF2BConfigValidate(t *testing.T) {
	c := F2BConfig{Ignore: []string{" 10.0.0.0/8", "", "10.0.0.0/8"}, Jails: map[string]F2BJailConf{"web404": {Enabled: true, MaxRetry: 10, FindTime: 1, BanTime: 30}}}
	if err := c.Validate(); err != nil || len(c.Ignore) != 1 || len(c.Jails) != 5 || !c.Jails["web404"].Enabled {
		t.Fatalf("%v %+v", err, c)
	}
	bad := F2BConfig{Jails: map[string]F2BJailConf{"x": {}}}
	if bad.Validate() == nil {
		t.Fatal("unknown jail accepted")
	}
	bad = F2BConfig{Jails: map[string]F2BJailConf{"ssh": {MaxRetry: 0, FindTime: 1, BanTime: 1}}}
	if bad.Validate() == nil {
		t.Fatal("zero attempts accepted")
	}
}

// Beside rules the server had, only the chosen ones are written and the
// defaults, which the others inherit, stay out of the file.
func TestF2BBeside(t *testing.T) {
	c := DefaultF2BConfig()
	c.Beside, c.Ignore = true, []string{"192.0.2.1"}
	for id, j := range c.Jails {
		j.Enabled = id == "recidive"
		c.Jails[id] = j
	}
	out := renderF2B(c, []int{4896}, false)
	if strings.Contains(out, "[DEFAULT]") || strings.Contains(out, "[sshd]") || strings.Contains(out, "enabled = false") {
		t.Errorf("touches the other rules:\n%s", out)
	}
	if !strings.Contains(out, "[recidive]") || !strings.Contains(out, "ignoreip = 127.0.0.1/8 ::1 192.0.2.1") {
		t.Errorf("incomplete:\n%s", out)
	}
	if strings.Count(out, "\nbanaction = ") != 1 || !strings.Contains(out, "banaction = nftables-allports") {
		t.Errorf("repeat offenders are to lose every port:\n%s", out)
	}
	c.Beside = false
	if out := renderF2B(c, nil, false); !strings.Contains(out, "[DEFAULT]\nignoreip") || !strings.Contains(out, "[sshd]\nenabled = false") {
		t.Errorf("an ordinary server changed:\n%s", out)
	}
}

func TestForeignF2B(t *testing.T) {
	dir := t.TempDir()
	_ = os.MkdirAll(dir+"/jail.d", 0o755)
	write := func(name, text string) { _ = os.WriteFile(dir+"/"+name, []byte(text), 0o600) }
	write("jail.d/defaults-debian.conf", "[DEFAULT]\nbackend = systemd\n[sshd]\nenabled = true\n")
	write("jail.d/sova.conf", "[recidive]\n")
	if m := foreignF2B(dir); len(m) != 0 {
		t.Errorf("a plain install counts as foreign: %v", m)
	}
	write("jail.d/mine.local", "# [no]\n[DEFAULT]\nbantime = 1h\n[sshd]\nport = 4896\n[my-404]\nenabled = true\n")
	m := foreignF2B(dir)
	if m["my-404"] != dir+"/jail.d/mine.local" || m["no"] != "" {
		t.Errorf("rules: %v", m)
	}
	if l := takenF2B(m); len(l) != 1 || l[0] != "ssh" {
		t.Errorf("taken: %v", l)
	}
}

func TestProxiedBy(t *testing.T) {
	proxied := []byte("[sova-web-404]\naction = %(action_)s\n         sova-nginx-deny[name=sova-web-404]\n")
	for _, c := range []struct {
		name, conf string
		err        error
		jails      []byte
		want       bool
	}{
		{"no proxy", "http {\n  server_name x;\n}\n", nil, nil, false},
		{"a comment", "http {\n  # set_real_ip_from 10.0.0.1;\n}\n", nil, nil, false},
		{"a proxy", "  set_real_ip_from 173.245.48.0/20;\n", nil, nil, true},
		{"on one line", "http { set_real_ip_from 10.0.0.1; }\n", nil, nil, true},
		{"the proxy is gone", "http {}\n", nil, proxied, false},
		{"no answer, was on", "nginx: [emerg] set_real_ip_from x\n", errors.New("exit 1"), proxied, true},
		{"no answer, was off", "set_real_ip_from 10.0.0.1;\n", errors.New("exit 1"), nil, false},
	} {
		if got := proxiedBy([]byte(c.conf), c.err, c.jails); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

// The bans in nginx are added to those in the firewall, only behind a proxy.
func TestF2BProxied(t *testing.T) {
	if len(webLogs()) == 0 {
		t.Skip("no web logs here")
	}
	if out := renderF2B(DefaultF2BConfig(), nil, true); strings.Count(out, "action = %(action_)s\n         sova-nginx-deny[") != 2 {
		t.Errorf("no bans in nginx:\n%s", out)
	}
	if out := renderF2B(DefaultF2BConfig(), nil, false); strings.Contains(out, "sova-nginx-deny") {
		t.Errorf("bans in nginx without a proxy:\n%s", out)
	}
}
