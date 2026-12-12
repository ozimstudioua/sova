package agent

import (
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
