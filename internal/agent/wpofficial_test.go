package agent

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWPOfficial(t *testing.T) {
	root := t.TempDir()
	put := func(p, text string) {
		f := filepath.Join(root, p)
		_ = os.MkdirAll(filepath.Dir(f), 0o755)
		if err := os.WriteFile(f, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m5 := func(s string) string { return fmt.Sprintf("%x", md5.Sum([]byte(s))) }
	zipped := func(files map[string]string) string {
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		for n, s := range files {
			w, _ := z.Create(n)
			_, _ = w.Write([]byte(s))
		}
		_ = z.Close()
		return b.String()
	}
	asked := map[string]int{}
	web := map[string]string{
		wpAPI + "/core/checksums/1.0/?version=7.2&locale=en_US": `{"checksums":{"wp-login.php":"` + m5("new login") + `","wp-includes/version.php":"` + m5("<?php $wp_version = '7.2';") + `"}}`,
		wpAPI + "/core/checksums/1.0/?version=7.1&locale=en_US": `{"checksums":{"wp-login.php":"` + m5("old login") + `"}}`,
		wpAPI + "/core/checksums/1.0/?version=7.1&locale=uk":    `{"checksums":false}`,
		wpDownloads + "/plugin-checksums/shop/2.0.json":         `{"files":{"shop.php":{"sha256":["` + fmt.Sprintf("%x", sha256.Sum256([]byte("<?php\n/*\nPlugin Name: Shop\nVersion: 2.0\n*/"))) + `","00"]}}}`,
		wpDownloads + "/theme/nice.1.0.zip":                     zipped(map[string]string{"nice/functions.php": "theme code"}),
		wpAPI + "/translations/core/1.0/?version=7.1":           `{"translations":[{"language":"uk","package":"` + wpDownloads + `/translation/core/7.1/uk.zip"}]}`,
		wpDownloads + "/translation/core/7.1/uk.zip":            zipped(map[string]string{"uk.l10n.php": "words"}),
	}
	c := &wpCatalog{fetch: func(_ context.Context, u string, _ int64) (*os.File, error) {
		asked[u]++
		s, ok := web[u]
		if !ok {
			return nil, errWPNone
		}
		f, _ := os.CreateTemp(t.TempDir(), "")
		_, _ = f.WriteString(s)
		_, _ = f.Seek(0, 0)
		return f, nil
	}}

	// 7.1 with an update to 7.2 unpacked and half copied.
	w := "www/a.ua/"
	put(w+"wp-includes/version.php", "<?php $wp_version = '7.1';\n$wp_local_package = 'uk';")
	put(w+"wp-content/upgrade/wordpress-7.2/wordpress/wp-includes/version.php", "<?php $wp_version = '7.2';")
	put(w+"wp-content/upgrade/wordpress-7.2/wordpress/wp-login.php", "new login")
	put(w+"wp-login.php", "new login")
	put(w+".maintenance", "<?php $upgrading = 1797162034; ?>")
	put(w+"wp-content/plugins/shop/shop.php", "<?php\n/*\nPlugin Name: Shop\nVersion: 2.0\n*/")
	put(w+"wp-content/themes/nice/style.css", "/*\nTheme Name: Nice\nVersion: 1.0\n*/")
	put(w+"wp-content/themes/nice/functions.php", "theme code")
	put(w+"wp-content/languages/uk.l10n.php", "words")
	// Not WordPress's: a changed file, an added one, the right text in a wrong
	// place, code in .maintenance, a file outside of any WordPress.
	put(w+"wp-content/plugins/shop/evil.php", "<?php eval($_POST[1]);")
	put(w+"wp-content/themes/nice/404.php", "theme code")
	put(w+"wp-includes/wp-login.php", "new login")
	put(w+"wp-cron.php", "changed")
	put("www/b.ua/wp-login.php", "new login")
	put("www/c.ua/wp-includes/version.php", "<?php $wp_version = '7.2';")
	put("www/c.ua/.maintenance", "<?php $upgrading = 1; eval($_GET[1]); ?>")
	_ = os.Symlink(filepath.Join(root, w+"wp-login.php"), filepath.Join(root, "www/c.ua/wp-login.php"))

	want := map[string]string{
		w + ".maintenance": "WordPress", w + "wp-login.php": "WordPress 7.2",
		w + "wp-content/upgrade/wordpress-7.2/wordpress/wp-login.php": "WordPress 7.2",
		w + "wp-content/plugins/shop/shop.php":                        "shop 2.0",
		w + "wp-content/themes/nice/functions.php":                    "nice 1.0",
		w + "wp-content/languages/uk.l10n.php":                        "WordPress 7.1",
		w + "wp-content/plugins/shop/evil.php":                        "", w + "wp-content/themes/nice/404.php": "",
		w + "wp-includes/wp-login.php": "", w + "wp-cron.php": "", "www/b.ua/wp-login.php": "",
		"www/c.ua/.maintenance": "", "www/c.ua/wp-login.php": "",
	}
	for range 2 {
		hits := []FileHit{{Path: w + "wp-content/upgrade/gone/x.php"}} // removed since: no news
		for p := range want {
			hits = append(hits, FileHit{Path: p})
		}
		got := c.markOfficial(context.Background(), root, hits)
		if len(got) != len(want) {
			t.Fatal(len(got), "finds")
		}
		for _, h := range got {
			if h.Official != want[h.Path] {
				t.Errorf("%s: %q", h.Path, h.Official)
			}
		}
	}
	for u, n := range asked {
		if n > 1 || !strings.HasPrefix(u, "https://") {
			t.Errorf("%s asked %d times", u, n)
		}
	}
}
