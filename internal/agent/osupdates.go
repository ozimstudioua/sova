package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"
)

// System package updates: what apt would upgrade, which of it fixes
// security holes, and the automatic security upgrades of the distribution
// (unattended-upgrades).

type OSPackage struct {
	Name     string `json:"name"`
	From     string `json:"from"`
	To       string `json:"to"`
	Security bool   `json:"security"`
	Group    string `json:"group"` // php, db, web, mail, ssh, kernel, system
}

type OSUpdates struct {
	Packages       []OSPackage `json:"packages"`
	Security       int         `json:"security"`
	CheckedAt      int64       `json:"checked_at"`
	RebootRequired bool        `json:"reboot_required"`
	RebootFor      []string    `json:"reboot_for"` // packages that asked for it
	Auto           bool        `json:"auto"`       // unattended-upgrades on
	AutoInstalled  bool        `json:"auto_installed"`
}

type OSUpgradeParams struct {
	SecurityOnly bool     `json:"security_only"`
	Packages     []string `json:"packages"` // empty: all of the chosen kind
}

type OSAutoParams struct {
	On bool `json:"on"`
}

const autoUpgradesConf = "/etc/apt/apt.conf.d/20auto-upgrades"

var (
	// "php8.3-fpm/noble-updates,noble-security 8.3.6-0ubuntu0.24.04.5 amd64 [upgradable from: 8.3.6-0ubuntu0.24.04.4]"
	upgradableRe = regexp.MustCompile(`^([a-z0-9][a-z0-9.+-]*)/(\S+) (\S+) \S+ \[upgradable from: ([^\]]+)\]`)
	pkgNameRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9.+-]{0,99}$`)
)

func pkgGroup(name string) string {
	switch {
	case strings.HasPrefix(name, "php"):
		return "php"
	case strings.HasPrefix(name, "mariadb"), strings.HasPrefix(name, "mysql"), strings.HasPrefix(name, "postgresql"),
		strings.HasPrefix(name, "libpq"), strings.HasPrefix(name, "redis"), strings.HasPrefix(name, "galera"):
		return "db"
	case strings.HasPrefix(name, "nginx"), strings.HasPrefix(name, "apache2"), strings.HasPrefix(name, "libapache2"),
		strings.HasPrefix(name, "openssl"), strings.HasPrefix(name, "libssl"), strings.HasPrefix(name, "certbot"):
		return "web"
	case strings.HasPrefix(name, "postfix"), strings.HasPrefix(name, "dovecot"), strings.HasPrefix(name, "rspamd"),
		strings.HasPrefix(name, "roundcube"), strings.HasPrefix(name, "pure-ftpd"), strings.HasPrefix(name, "bind9"):
		return "mail"
	case strings.HasPrefix(name, "openssh"), name == "sudo", strings.HasPrefix(name, "libpam"):
		return "ssh"
	case strings.HasPrefix(name, "linux-"):
		return "kernel"
	}
	return "system"
}

func parseUpgradable(out string) []OSPackage {
	var list []OSPackage
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		m := upgradableRe.FindStringSubmatch(sc.Text())
		if m == nil {
			continue
		}
		list = append(list, OSPackage{
			Name: m[1], To: m[3], From: m[4],
			Security: strings.Contains(m[2], "-security"),
			Group:    pkgGroup(m[1]),
		})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Security != list[j].Security {
			return list[i].Security
		}
		return list[i].Name < list[j].Name
	})
	return list
}

func osUpdatesNow(ctx context.Context, refresh bool) (*OSUpdates, error) {
	if refresh {
		if out, err := runEnv(ctx, 10*time.Minute, aptEnv(), "apt-get", "-q", "-o", "DPkg::Lock::Timeout=120", "update"); err != nil {
			return nil, fmt.Errorf("apt-get update: %s", lastLines(strings.TrimSpace(string(out)), 3))
		}
	}
	out, err := runEnv(ctx, 2*time.Minute, aptEnv(), "apt", "list", "--upgradable")
	if err != nil {
		return nil, fmt.Errorf("apt list: %s", lastLines(strings.TrimSpace(string(out)), 3))
	}
	u := &OSUpdates{Packages: parseUpgradable(string(out)), CheckedAt: time.Now().Unix()}
	if u.Packages == nil {
		u.Packages = []OSPackage{}
	}
	for _, p := range u.Packages {
		if p.Security {
			u.Security++
		}
	}
	if fileExists("/var/run/reboot-required") {
		u.RebootRequired = true
		if b, err := os.ReadFile("/var/run/reboot-required.pkgs"); err == nil {
			seen := map[string]bool{}
			for _, l := range strings.Fields(string(b)) {
				if !seen[l] {
					seen[l] = true
					u.RebootFor = append(u.RebootFor, l)
				}
			}
		}
	}
	u.AutoInstalled = installed("unattended-upgrades")
	if b, err := os.ReadFile(autoUpgradesConf); err == nil && u.AutoInstalled {
		u.Auto = strings.Contains(string(b), `APT::Periodic::Unattended-Upgrade "1"`) && aptTimersOn(ctx)
	}
	return u, nil
}

// What runs the automatic updates: without the timers the setting is only text.
var aptTimers = []string{"apt-daily.timer", "apt-daily-upgrade.timer"}

func aptTimersOn(ctx context.Context) bool {
	for _, t := range aptTimers {
		if !unitActive(ctx, t) {
			return false
		}
	}
	return true
}

func handleOSUpdates(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Refresh bool `json:"refresh"`
	}
	_ = json.Unmarshal(raw, &p)
	return osUpdatesNow(ctx, p.Refresh)
}

// handleOSUpgrade installs the chosen updates. It never removes packages or
// pulls in new ones beyond what the upgrades depend on, and keeps the
// configuration files SOVA and the admin changed.
func handleOSUpgrade(ctx context.Context, raw json.RawMessage) (any, error) {
	var p OSUpgradeParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	cur, err := osUpdatesNow(ctx, true)
	if err != nil {
		return nil, err
	}
	want := map[string]bool{}
	for _, n := range p.Packages {
		if !pkgNameRe.MatchString(n) {
			return nil, fmt.Errorf("bad package name %q", n)
		}
		want[n] = true
	}
	var names []string
	for _, pk := range cur.Packages {
		if (len(want) == 0 || want[pk.Name]) && (!p.SecurityOnly || pk.Security) {
			names = append(names, pk.Name)
		}
	}
	if len(names) == 0 {
		return map[string]any{"upgraded": []string{}, "steps": []string{"nothing to upgrade"}}, nil
	}
	args := append([]string{"install", "--only-upgrade", "--no-install-recommends"}, names...)
	if err := aptGet(ctx, args...); err != nil {
		return nil, err
	}
	refreshConfigs(ctx) // a package may have put back a file SOVA manages
	after, _ := osUpdatesNow(ctx, false)
	res := map[string]any{"upgraded": names}
	if after != nil {
		res["reboot_required"] = after.RebootRequired
	}
	return res, nil
}

// handleOSAuto turns the distribution's automatic security upgrades on or
// off. Its default policy installs security updates only, daily.
func handleOSAuto(ctx context.Context, raw json.RawMessage) (any, error) {
	var p OSAutoParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.On && !installed("unattended-upgrades") {
		if err := aptGet(ctx, "install", "--no-install-recommends", "unattended-upgrades"); err != nil {
			return nil, err
		}
	}
	if !p.On && !fileExists(autoUpgradesConf) {
		return nil, nil
	}
	v := map[bool]string{true: "1", false: "0"}[p.On]
	conf := "// Written by SOVA: automatic security updates are " + map[bool]string{true: "on", false: "off"}[p.On] + " in the panel.\n" +
		`APT::Periodic::Update-Package-Lists "` + v + "\";\n" +
		`APT::Periodic::Unattended-Upgrade "` + v + "\";\n"
	if err := os.WriteFile(autoUpgradesConf, []byte(conf), 0o644); err != nil {
		return nil, err
	}
	if !p.On {
		return nil, nil
	}
	if out, err := run(ctx, 30*time.Second, "systemctl", append([]string{"enable", "--now"}, aptTimers...)...); err != nil {
		return nil, fmt.Errorf("the update timers did not start: %s", lastLines(strings.TrimSpace(string(out)), 3))
	}
	if !aptTimersOn(ctx) {
		return nil, errors.New("the update timers are not running")
	}
	if _, err := os.Stat(autoUpgradesConf); errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("could not write the setting")
	}
	return nil, nil
}
