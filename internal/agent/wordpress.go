package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"strings"
	"time"
)

// WordPress operations run with the site's PHP and Unix identity. Never take
// command lines, package URLs or paths from the module.
type WPParams struct {
	Owner, Domain, Dir, PHP string
	DBs                     []string
	Change                  WPChange
}
type WPChange struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

var wpSlug = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,159}$`)

func (c WPChange) Valid() bool {
	switch c.Kind {
	case "core", "plugins", "themes", "all":
		return c.Name == ""
	case "plugin", "theme":
		return wpSlug.MatchString(c.Name)
	}
	return false
}

type WPItem struct {
	Name    string `json:"name"`
	Status  string `json:"status"`
	Version string `json:"version"`
	Update  string `json:"update"`
	Next    string `json:"update_version"`
}

// WP-CLI is loose with types: a drop-in such as advanced-cache.php comes with
// "update": false. One odd field must not cost the whole list.
func (i *WPItem) UnmarshalJSON(b []byte) error {
	var raw map[string]any
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	text := func(key string) string { s, _ := raw[key].(string); return s }
	*i = WPItem{Name: text("name"), Status: text("status"), Version: text("version"), Update: text("update"), Next: text("update_version")}
	if i.Update == "" {
		i.Update = "none"
	}
	return nil
}

type WPInfo struct {
	State    string   `json:"state"`
	Version  string   `json:"version"`
	Next     string   `json:"next"`
	Plugins  []WPItem `json:"plugins"`
	Themes   []WPItem `json:"themes"`
	Snapshot string   `json:"snapshot,omitempty"`
}
type wpRun func(...string) ([]byte, error)

func wpInventory(run wpRun) (WPInfo, error) {
	var info WPInfo
	version, err := run("core", "version")
	if err != nil {
		return info, err
	}
	info.Version = strings.TrimSpace(string(version))
	var updates []struct{ Version string }
	for _, q := range []struct {
		args []string
		dst  any
	}{
		{[]string{"core", "check-update", "--format=json"}, &updates},
		{[]string{"plugin", "list", "--format=json"}, &info.Plugins},
		{[]string{"theme", "list", "--format=json"}, &info.Themes},
	} {
		b, e := run(q.args...)
		if e != nil || json.Unmarshal(b, q.dst) != nil {
			return WPInfo{}, errors.New("WordPress inventory failed: " + q.args[0] + " " + q.args[1])
		}
	}
	if len(updates) > 0 {
		info.Next = updates[0].Version
	}
	info.State = "ready"
	return info, nil
}

func (i WPInfo) commands(c WPChange) [][]string {
	if !c.Valid() {
		return nil
	}
	var commands [][]string
	if (c.Kind == "core" || c.Kind == "all") && i.Next != "" {
		commands = append(commands, []string{"core", "update"}, []string{"core", "update-db"})
	}
	for _, group := range []struct {
		kind  string
		items []WPItem
	}{{"plugin", i.Plugins}, {"theme", i.Themes}} {
		args := []string{group.kind, "update"}
		for _, item := range group.items {
			if item.Update == "available" && wpSlug.MatchString(item.Name) && (c.Kind == "all" || c.Kind == group.kind+"s" || c.Kind == group.kind && c.Name == item.Name) {
				args = append(args, item.Name)
			}
		}
		if len(args) > 2 {
			commands = append(commands, args)
		}
	}
	return commands
}

func handleWordPress(ctx context.Context, raw json.RawMessage) (any, error) {
	var p WPParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	change := p.Change != (WPChange{})
	if !ValidDocRoot(p.Dir) || !phpVerRe.MatchString(p.PHP) || change && !p.Change.Valid() {
		return nil, errors.New("invalid WordPress request")
	}
	su, home, err := (&SnapshotParams{Owner: p.Owner, Domain: p.Domain}).owner()
	if err != nil {
		return nil, err
	}
	dir := home + "/data/www/" + p.Dir
	if _, err := asUser(ctx, su, nil, "/bin/test", "-f", dir+"/wp-includes/version.php"); err != nil {
		return WPInfo{State: "absent"}, nil
	}
	if _, err := os.Stat(wpCLI); err != nil {
		return WPInfo{State: "missing_cli"}, nil
	}
	run := func(args ...string) ([]byte, error) {
		flags := []string{wpCLI, "--path=" + dir, "--no-color", "--skip-plugins", "--skip-themes"}
		// Only stdout: PHP's warnings go to stderr and are no part of the JSON.
		out, e := asUserStdout(ctx, 10*time.Minute, su, "/usr/bin/php"+p.PHP, append(flags, args...)...)
		if e != nil {
			return nil, errors.New("WP-CLI failed: " + args[0] + " " + args[1])
		}
		return out, nil
	}
	info, err := wpInventory(run)
	if err != nil || !change {
		return info, err
	}
	return wpApply(p, info, run, func(db string) (string, error) {
		return snapshot(ctx, su, home, p.Domain, dir, []StageDB{{To: db}}, func(string, ...any) {})
	})
}

// wpApply only accepts updates reported by the local installation. A zero
// exit status alone does not establish that WP-CLI updated every package.
func wpApply(p WPParams, info WPInfo, run wpRun, save func(string) (string, error)) (any, error) {
	commands := info.commands(p.Change)
	if len(commands) == 0 {
		return nil, errors.New("no matching update available")
	}
	host, err := run("config", "get", "DB_HOST", "--type=constant")
	if h := strings.TrimSpace(string(host)); err != nil || (h != "localhost" && h != "127.0.0.1") {
		return nil, errors.New("WordPress must use the local MySQL server")
	}
	db, err := run("config", "get", "DB_NAME", "--type=constant")
	if err != nil || len(p.DBs) != 1 || !ValidDBName(p.DBs[0]) || strings.TrimSpace(string(db)) != p.DBs[0] {
		return nil, errors.New("link the single WordPress MySQL database to this site first")
	}
	snap, err := save(p.DBs[0])
	if err != nil || snap == "" {
		return nil, errors.New("snapshot failed, update skipped")
	}
	for _, cmd := range commands {
		if _, err := run(cmd...); err != nil {
			return nil, errors.New(err.Error() + ", saved version " + snap)
		}
	}
	after, err := wpInventory(run)
	if err != nil || !info.updated(after, commands) {
		return nil, errors.New("could not verify update, saved version " + snap)
	}
	after.Snapshot = snap
	return after, nil
}

func (i WPInfo) updated(after WPInfo, commands [][]string) bool {
	for _, cmd := range commands {
		if cmd[0] == "core" {
			if after.Version == "" || after.Version == i.Version || after.Next != "" {
				return false
			}
			continue
		}
		beforeItems, afterItems := i.Plugins, after.Plugins
		if cmd[0] == "theme" {
			beforeItems, afterItems = i.Themes, after.Themes
		}
		versions := map[string]string{}
		for _, v := range beforeItems {
			versions[v.Name] = v.Version
		}
		for _, v := range afterItems {
			if v.Version != "" && v.Version != versions[v.Name] && v.Update != "available" {
				delete(versions, v.Name)
			}
		}
		for _, name := range cmd[2:] {
			if _, unchanged := versions[name]; unchanged {
				return false
			}
		}
	}
	return true
}
