package agent

import (
	_ "embed"
	"strings"
)

//go:embed templates/counter.js
var counterSource string

// counterScript is the visitor counter as one line for nginx to return. It
// stands inside single quotes there: the source has no quote of that kind, no
// dollar sign and no backslash (a test looks).
var counterScript = func() string {
	var out []string
	for _, line := range strings.Split(counterSource, "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "//") {
			out = append(out, line)
		}
	}
	return strings.Join(out, "")
}()

// MeterSite reports whether a site of this mode can count its visitors.
func MeterSite(mode string) bool {
	return mode == "static" || mode == "php_fpm" || mode == "apache" || mode == "proxy"
}

// MeterInsert: nginx adds the counter's tag to the pages itself.
func (s SiteSpec) MeterInsert() bool {
	return s.Enabled && s.AnalyticsMeter && s.AnalyticsInsert && MeterSite(s.Mode)
}

// Recording: SOVA Replay takes the site's visits down.
func (s SiteSpec) Recording() bool { return s.Enabled && s.Replay && MeterSite(s.Mode) }

// Inserts: nginx adds a tag to the pages, so it needs them uncompressed.
func (s SiteSpec) Inserts() bool { return s.MeterInsert() || s.Recording() }

// ShieldSite reports whether a site of this mode runs something to attack.
func ShieldSite(mode string) bool { return mode == "php_fpm" || mode == "apache" || mode == "proxy" }

// Watched: SOVA Shield gets copies of the site's requests.
func (s SiteSpec) Watched() bool { return s.Enabled && s.Shield && ShieldSite(s.Mode) }
