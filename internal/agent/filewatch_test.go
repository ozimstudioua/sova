package agent

import "testing"

func TestPathExcluded(t *testing.T) {
	names := map[string]bool{"cache": true, "node_modules": true, "*.min.js": true}
	prefixes := [][]string{{"tmp"}, {"www", "*", "storage", "framework"}}
	cases := map[string]bool{
		"www/a.ua/cache/x.php":                   true,
		"www/a.ua/wp-content/cache":              true,
		"tmp/sess_1":                             true,
		"www/a.ua/storage/framework/views/x.php": true,
		"www/a.ua/storage/app/x.php":             false,
		"www/a.ua/index.php":                     false,
		"www/a.ua/js/app.min.js":                 true,
		"www/tmp/index.php":                      false,
	}
	for p, want := range cases {
		if got := pathExcluded(p, false, names, prefixes); got != want {
			t.Errorf("%s: got %v", p, got)
		}
	}
}

func TestFileKind(t *testing.T) {
	for name, want := range map[string]string{"x.PHP": "php", ".htaccess": "webconf", ".user.ini": "phpconf", "a.sh": "script", "a.jpg": "other"} {
		if k, _ := fileKind(name); k != want {
			t.Errorf("%s: %s", name, k)
		}
	}
}

func TestStartsItself(t *testing.T) {
	for path, want := range map[string]bool{
		".config/systemd/user/x.service": true, ".config/autostart/x.desktop": true, ".bashrc": true, ".forward": true,
		".config/app/state.conf": false, ".local/share/app/state.dat": false, "www/a.ua/.bashrc": false, "www/a.ua/SHA256SUMS-0.1.4": false,
	} {
		if startsItself(path) != want {
			t.Errorf("%s: want %v", path, want)
		}
	}
}

func TestSilentPHP(t *testing.T) {
	for text, want := range map[string]bool{
		"<?php\n// Silence is golden.\n": true, "<?php\n": true, "<?php // Silence is golden": true,
		"<?php\n// x\neval($_GET[1]);": false, "<?php // x ?><?= `id` ?>": false, "<?php /* x */ system('id');": false,
		"<?php // x\rsystem('id');": false, "<?php system('id');": false, "<?php # x": false, "": false,
	} {
		if silentPHP.MatchString(text) != want {
			t.Errorf("%q: want %v", text, want)
		}
	}
}
