package agent

import (
	"os"
	"regexp"
	"testing"
)

func TestAddonCatalog(t *testing.T) {
	seen := map[string]bool{}
	pkgRe := regexp.MustCompile(`^[a-z0-9][a-z0-9.+-]+$`)
	for _, a := range addonCatalog {
		if seen[a.Key] {
			t.Errorf("duplicate add-on %s", a.Key)
		}
		seen[a.Key] = true
		kinds := 0
		if len(a.Packages) > 0 {
			kinds++
		}
		if a.Node > 0 {
			kinds++
		}
		if a.Custom != "" {
			kinds++
		}
		if kinds != 1 {
			t.Errorf("%s: needs exactly one of packages, node, custom", a.Key)
		}
		for _, p := range a.Packages {
			if !pkgRe.MatchString(p) {
				t.Errorf("%s: bad package %q", a.Key, p)
			}
		}
	}
	// Every add-on needs a name and a hint in both languages.
	b, err := os.ReadFile("../../web/src/lib/i18n.svelte.js")
	if err != nil {
		t.Skip(err)
	}
	for k := range seen {
		for _, key := range []string{"'addon." + k + "'", "'addon." + k + ".hint'"} {
			if n := len(regexp.MustCompile(regexp.QuoteMeta(key)+`:`).FindAll(b, -1)); n != 2 {
				t.Errorf("%s: %d translations, want 2", key, n)
			}
		}
	}
}
