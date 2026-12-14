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

func TestProgramState(t *testing.T) {
	for path, want := range map[string]bool{
		".config/qBittorrent/qBittorrent-data.conf": true,
		".local/share/app/state.dat":                true,
		"webp/7/img/a.png.webp.no":                  true,
		"webp/7/img/a.png.webp":                     true,
		"webp/7/img/a.conf":                         false,
		"www/a.ua/img/a.png.webp.no":                false,
		".config/systemd/user/x.service":            false,
		".config/autostart/x.desktop":               false,
		".local/bin/x":                              false,
		".bashrc":                                   false,
		"www/a.ua/.config/x.conf":                   false,
		"www/a.ua/x.conf":                           false,
	} {
		if programState(path) != want {
			t.Errorf("%s: want %v", path, want)
		}
	}
}
