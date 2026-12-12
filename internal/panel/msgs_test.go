package panel

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// Every literal key given to tr must exist in both languages.
func TestMessageKeys(t *testing.T) {
	re := regexp.MustCompile(`\btr\([a-zA-Z.]+, "([a-z0-9_.]+)"`)
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range re.FindAllSubmatch(b, -1) {
			key := string(m[1])
			if key[len(key)-1] == '.' {
				continue // a prefix: the rest is added at run time
			}
			for _, lang := range []string{"uk", "en"} {
				if _, ok := msgs[lang][key]; !ok {
					t.Errorf("%s: %q missing in %s", f, key, lang)
				}
			}
		}
	}
	for k := range msgs["uk"] {
		if _, ok := msgs["en"][k]; !ok {
			t.Errorf("%q missing in en", k)
		}
	}
	for k := range msgs["en"] {
		if _, ok := msgs["uk"][k]; !ok {
			t.Errorf("%q missing in uk", k)
		}
	}
}
