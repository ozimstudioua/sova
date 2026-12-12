package agent

import "testing"

func TestParseUpgradable(t *testing.T) {
	out := `Listing...
php8.3-fpm/noble-updates,noble-security 8.3.6-0ubuntu0.24.04.5 amd64 [upgradable from: 8.3.6-0ubuntu0.24.04.4]
gnupg/noble-updates 2.4.4-2ubuntu17.7 all [upgradable from: 2.4.4-2ubuntu17.6]
mariadb-server/bookworm-security 1:10.11.11-0+deb12u1 amd64 [upgradable from: 1:10.11.6-0+deb12u1]
linux-image-generic/noble-updates 6.8.0.90.90 amd64 [upgradable from: 6.8.0.88.88]
garbage line
`
	l := parseUpgradable(out)
	if len(l) != 4 {
		t.Fatalf("got %d packages: %+v", len(l), l)
	}
	// Security first, then by name.
	if l[0].Name != "mariadb-server" || !l[0].Security || l[0].Group != "db" || l[0].From != "1:10.11.6-0+deb12u1" {
		t.Errorf("first: %+v", l[0])
	}
	if l[1].Name != "php8.3-fpm" || !l[1].Security || l[1].Group != "php" {
		t.Errorf("second: %+v", l[1])
	}
	if l[2].Name != "gnupg" || l[2].Security || l[2].Group != "system" {
		t.Errorf("third: %+v", l[2])
	}
	if l[3].Group != "kernel" {
		t.Errorf("fourth: %+v", l[3])
	}
}

func TestPHPStr(t *testing.T) {
	for in, want := range map[string]string{`a$b`: `'a$b'`, `it's`: `'it\'s'`, `c:\x`: `'c:\\x'`} {
		if got := phpStr(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}
