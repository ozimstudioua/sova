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
