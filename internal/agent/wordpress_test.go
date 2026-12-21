package agent

import (
	"reflect"
	"strings"
	"testing"
)

func TestWPInventory(t *testing.T) {
	info, err := wpInventory(func(args ...string) ([]byte, error) {
		return []byte(map[string]string{
			"core version":                    "6.7\n",
			"core check-update --format=json": `[{"version":"6.8"}]`,
			"plugin list --format=json":       `[{"name":"akismet","update":"available"},{"name":"--require=bad","update":"available"},{"name":"current","update":"none"},{"name":"advanced-cache.php","status":"dropin","update":false,"version":"","update_version":null}]`,
			"theme list --format=json":        `[{"name":"twenty","update":"available"}]`,
		}[strings.Join(args, " ")]), nil
	})
	if err != nil || info.Version != "6.7" || info.Next != "6.8" {
		t.Fatal(info, err)
	}
	if len(info.Plugins) != 4 || info.Plugins[3] != (WPItem{Name: "advanced-cache.php", Status: "dropin", Update: "none"}) {
		t.Fatal(info.Plugins)
	}
	want := [][]string{{"core", "update"}, {"core", "update-db"}, {"plugin", "update", "akismet"}, {"theme", "update", "twenty"}}
	if got := info.commands(WPChange{Kind: "all"}); !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	if got := info.commands(WPChange{"plugin", "akismet"}); !reflect.DeepEqual(got, want[2:3]) {
		t.Fatal(got)
	}
	for _, bad := range []WPChange{{"core", "url"}, {"eval", "code"}, {"theme", "../escape"}, {"plugin", "--all"}, {"plugin", "current"}, {"plugin", "twenty"}, {"plugin", "unknown"}} {
		if got := info.commands(bad); len(got) > 0 {
			t.Fatal(bad, got)
		}
	}
	if _, err := wpInventory(func(...string) ([]byte, error) { return []byte("PHP Warning"), nil }); err == nil {
		t.Fatal("bad output accepted")
	}
}

func TestWPApply(t *testing.T) {
	for _, tc := range []struct {
		label, host, db, snap, version string
		wantSave, wantUpdate, wantOK   bool
	}{
		{"remote", "example.com", "wp", "saved", "2", false, false, false},
		{"other db", "localhost", "other", "saved", "2", false, false, false},
		{"no snapshot", "localhost", "wp", "", "2", true, false, false},
		{"unchanged", "localhost", "wp", "saved", "1", true, true, false},
		{"success", "localhost", "wp", "saved", "2", true, true, true},
	} {
		t.Run(tc.label, func(t *testing.T) {
			p := WPParams{Change: WPChange{Kind: "all"}, DBs: []string{"wp"}}
			before := WPInfo{Plugins: []WPItem{{Name: "example", Version: "1", Update: "available"}}}
			saved, updated := false, false
			run := func(args ...string) ([]byte, error) {
				switch strings.Join(args[:2], " ") {
				case "config get":
					if args[2] == "DB_HOST" {
						return []byte(tc.host), nil
					}
					return []byte(tc.db), nil
				case "plugin update":
					if !saved || tc.snap == "" {
						t.Fatal("update before snapshot")
					}
					updated = true
					return nil, nil
				case "core version":
					return []byte("6.8"), nil
				case "plugin list":
					return []byte(`[{"name":"example","version":"` + tc.version + `","update":"none"}]`), nil
				default:
					return []byte("[]"), nil
				}
			}
			_, err := wpApply(p, before, run, func(db string) (string, error) {
				if db != "wp" {
					t.Fatal(db)
				}
				saved = true
				return tc.snap, nil
			})
			if saved != tc.wantSave || updated != tc.wantUpdate || (err == nil) != tc.wantOK {
				t.Fatal(saved, updated, err)
			}
		})
	}
}
