package agent

import (
	"regexp"
	"strings"
	"testing"
)

func TestPrivatePages(t *testing.T) {
	re := regexp.MustCompile("(?i)" + strings.TrimPrefix(privatePages, "~*"))
	for uri, want := range map[string]bool{
		"/cart/": true, "/uk/checkout": true, "/Login.php": true, "/my-account/orders/": true, "/checkout-2/": true, "/shop/cart": true,
		"/%D0%BA%D0%BE%D1%88%D0%B8%D0%BA/": true, "/%d0%ba%d0%be%d1%88%d0%b8%d0%ba": true, "/wp-json/wp/v2/posts": true,
		"/": false, "/about/": false, "/blog/how-to-pack-a-cartridge/": false, "/cartoons": false, "/contacts": false, "/blog/2026/12/news/": false,
	} {
		if re.MatchString(uri) != want {
			t.Errorf("%s: private %v", uri, !want)
		}
	}
	if len(privatePages) > 3500 || strings.ContainsAny(privatePages, "\"{;") {
		t.Fatal("nginx cannot read it", len(privatePages))
	}
}

func TestStaticHidesPHP(t *testing.T) {
	s := spec()
	for mode, want := range map[string]bool{"static": true, "php_fpm": false, "apache": false} {
		s.Mode = mode
		b, err := render("nginx-site.conf.tmpl", &s)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "phtml|phar") != want || strings.Contains(string(b), "index index.php") == want {
			t.Fatal(mode, string(b))
		}
	}
}
