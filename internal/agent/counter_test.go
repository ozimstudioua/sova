package agent

import (
	"strings"
	"testing"
)

func TestCounter(t *testing.T) {
	if strings.ContainsAny(counterScript, "'$\\\n") || !strings.HasPrefix(counterScript, "(()=>{") || !strings.HasSuffix(counterScript, "})();") {
		t.Fatal("nginx cannot return this script: " + counterScript)
	}
	// One nginx token fits in its 4 KB configuration buffer.
	if len(counterScript) > 3500 {
		t.Fatal(len(counterScript))
	}
	s := spec()
	s.AnalyticsMeter = true
	for _, x := range []struct {
		mode    string
		insert  bool
		want    int // tags put in
		plainer int // places where the site is asked for uncompressed pages
	}{
		{"static", true, 1, 0}, {"php_fpm", true, 1, 1}, {"apache", true, 1, 2}, {"proxy", true, 1, 1},
		{"apache", false, 0, 0}, {"redirect", true, 0, 0}, {"panel", true, 0, 0},
	} {
		s.Mode, s.AnalyticsInsert = x.mode, x.insert
		b, err := render("nginx-site.conf.tmpl", &s)
		if err != nil {
			t.Fatal(err)
		}
		c := string(b)
		plain := strings.Count(c, `Accept-Encoding "";`) + strings.Count(c, `HTTP_ACCEPT_ENCODING "";`)
		if strings.Count(c, "sub_filter '</head>'") != x.want || plain != x.plainer || !strings.Contains(c, counterScript) {
			t.Fatal(x, c)
		}
	}
}

// SOVA Replay puts its own two addresses and its tag, beside the counter's.
func TestRecorderConfig(t *testing.T) {
	s := spec()
	s.ID, s.Mode, s.Replay = 7, "static", true
	for _, meter := range []bool{false, true} {
		s.AnalyticsMeter, s.AnalyticsInsert = meter, meter
		b, err := render("nginx-site.conf.tmpl", &s)
		c := string(b)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(c, "sub_filter '</head>'") != 1 || !strings.Contains(c, `src="/.well-known/sova-replay.js"`) || strings.Contains(c, `src="/.well-known/sova-counter.js"`) != meter ||
			!strings.Contains(c, "zone=sova_rec_7:1m") || !strings.Contains(c, "location = /.well-known/sova-replay {") || !strings.Contains(c, "proxy_set_header X-Sova-Replay 7;") {
			t.Fatal(c)
		}
	}
	s.Replay, s.AnalyticsMeter = false, false
	if b, err := render("nginx-site.conf.tmpl", &s); err != nil || strings.Contains(string(b), "replay") {
		t.Fatal(err, string(b))
	}
}

// SOVA Shield copies only what goes to a program, once a request, and a site
// without it has the config it had.
func TestShieldConfig(t *testing.T) {
	for mode, places := range map[string]int{"php_fpm": 1, "apache": 2, "proxy": 1, "static": 0, "redirect": 0, "panel": 0} {
		s := spec()
		s.ID, s.Mode = 7, mode
		plain, err := render("nginx-site.conf.tmpl", &s)
		if err != nil || strings.Contains(string(plain), "shield") {
			t.Fatal(mode, err, string(plain))
		}
		s.Shield = true
		b, err := render("nginx-site.conf.tmpl", &s)
		c := string(b)
		if err != nil || strings.Count(c, "mirror /.sova-shield;") != places || strings.Contains(c, "location = /.sova-shield {\n        internal;") != (places > 0) {
			t.Fatal(mode, err, c)
		}
		s.Enabled = false
		if b, _ = render("nginx-site.conf.tmpl", &s); strings.Contains(string(b), "shield") {
			t.Fatal(mode, "a site that is off is watched")
		}
	}
}
