package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
)

// The server's own settings: its time zone (for logs, cron, PHP and the
// panel's dates), time sync, and its name.

type SystemSettings struct {
	Timezone string   `json:"timezone"`
	Zones    []string `json:"zones,omitempty"`
	NTP      bool     `json:"ntp"`
	Synced   bool     `json:"synced"`
	Hostname string   `json:"hostname"`
	Now      int64    `json:"now"`
	// Warnings: what of a change did not take (a PHP version, cron).
	Warnings []string `json:"warnings,omitempty"`
}

type SystemSetParams struct {
	Timezone string `json:"timezone,omitempty"`
	Hostname string `json:"hostname,omitempty"`
	NTP      *bool  `json:"ntp,omitempty"`
}

var (
	zoneRe     = regexp.MustCompile(`^[A-Za-z]+(/[A-Za-z0-9_+-]+){0,2}$|^UTC$`)
	hostnameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)
)

// PHP's own default zone, for every installed version.
const phpZoneIni = "99-sova-timezone.ini"

// serverZone is the zone set while the agent runs; time.Local is read all
// over and must not be written to.
var serverZone atomic.Pointer[time.Location]

func localZone() *time.Location {
	if l := serverZone.Load(); l != nil {
		return l
	}
	return time.Local
}

func ValidTimezone(z string) bool {
	if !zoneRe.MatchString(z) || strings.Contains(z, "..") {
		return false
	}
	_, err := time.LoadLocation(z)
	return err == nil
}

func ValidHostname(h string) bool { return len(h) <= 253 && hostnameRe.MatchString(h) }

func systemSettings(ctx context.Context, zones bool) (*SystemSettings, error) {
	out, err := run(ctx, 30*time.Second, "timedatectl", "show")
	if err != nil {
		return nil, fmt.Errorf("timedatectl: %s", strings.TrimSpace(string(out)))
	}
	st := &SystemSettings{Now: time.Now().Unix()}
	for _, l := range strings.Split(string(out), "\n") {
		k, v, _ := strings.Cut(l, "=")
		switch k {
		case "Timezone":
			st.Timezone = v
		case "NTP":
			st.NTP = v == "yes"
		case "NTPSynchronized":
			st.Synced = v == "yes"
		}
	}
	st.Hostname, _ = os.Hostname()
	if zones {
		if out, err := run(ctx, 30*time.Second, "timedatectl", "list-timezones"); err == nil {
			for _, z := range strings.Fields(string(out)) {
				if zoneRe.MatchString(z) {
					st.Zones = append(st.Zones, z)
				}
			}
		}
	}
	return st, nil
}

func handleSystemSettings(ctx context.Context, _ json.RawMessage) (any, error) {
	return systemSettings(ctx, true)
}

func handleSystemSet(ctx context.Context, params json.RawMessage) (any, error) {
	var p SystemSetParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if p.Timezone != "" && !ValidTimezone(p.Timezone) {
		return nil, errors.New("unknown time zone")
	}
	if p.Hostname != "" && !ValidHostname(p.Hostname) {
		return nil, errors.New("invalid server name")
	}
	var warn []string
	if p.Timezone != "" {
		if out, err := run(ctx, time.Minute, "timedatectl", "set-timezone", p.Timezone); err != nil {
			return nil, fmt.Errorf("set the time zone: %s", strings.TrimSpace(string(out)))
		}
		if loc, err := time.LoadLocation(p.Timezone); err == nil {
			serverZone.Store(loc)
		}
		warn = setPHPZone(ctx, p.Timezone)
		// cron reads the zone when it starts.
		if unitActive(ctx, "cron.service") {
			if out, err := run(ctx, time.Minute, "systemctl", "restart", "cron.service"); err != nil {
				warn = append(warn, "cron: "+firstOf(lastLines(strings.TrimSpace(string(out)), 1), err.Error()))
			}
		}
	}
	if p.NTP != nil {
		v := "false"
		if *p.NTP {
			v = "true"
		}
		if out, err := run(ctx, time.Minute, "timedatectl", "set-ntp", v); err != nil {
			return nil, fmt.Errorf("time sync: %s", strings.TrimSpace(string(out)))
		}
	}
	if p.Hostname != "" {
		if err := setHostname(ctx, p.Hostname); err != nil {
			return nil, err
		}
	}
	st, err := systemSettings(ctx, false)
	if err != nil {
		return nil, err
	}
	st.Warnings = warn
	return st, nil
}

// setPHPZone makes the zone PHP's default for every version (a site's own
// date.timezone still wins) and reloads the PHP masters. It returns what
// did not take the zone.
func setPHPZone(ctx context.Context, zone string) (warn []string) {
	dirs, _ := filepath.Glob("/etc/php/*/*/conf.d")
	for _, d := range dirs {
		sapi := filepath.Base(filepath.Dir(d))
		if sapi != "fpm" && sapi != "cli" {
			continue
		}
		if err := writeFileAtomic(filepath.Join(d, phpZoneIni), []byte("; Managed by SOVA: the server's time zone.\ndate.timezone = "+zone+"\n"), 0o644); err != nil {
			warn = append(warn, "PHP: "+err.Error())
		}
	}
	return append(warn, reloadPHP(ctx)...)
}

// reloadPHP has every running PHP, also those of single clients, read its
// settings again.
func reloadPHP(ctx context.Context) (warn []string) {
	out, err := run(ctx, 30*time.Second, "systemctl", "list-units", "--type=service", "--state=active", "--plain", "--no-legend", "php*-fpm.service", "sova-php*.service")
	if err != nil {
		return append(warn, "PHP services: "+err.Error())
	}
	for _, l := range strings.Split(string(out), "\n") {
		if f := strings.Fields(l); len(f) > 0 {
			if out, err := run(ctx, 2*time.Minute, "systemctl", "reload-or-restart", f[0]); err != nil {
				warn = append(warn, f[0]+": "+firstOf(lastLines(strings.TrimSpace(string(out)), 1), err.Error()))
			}
		}
	}
	return warn
}

func firstOf(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func setHostname(ctx context.Context, name string) error {
	old, _ := os.Hostname()
	if out, err := run(ctx, time.Minute, "hostnamectl", "set-hostname", name); err != nil {
		return fmt.Errorf("set the server name: %s", strings.TrimSpace(string(out)))
	}
	b, err := os.ReadFile("/etc/hosts")
	if err != nil {
		return nil
	}
	return writeFileAtomic("/etc/hosts", []byte(hostsRenamed(string(b), old, name)), 0o644)
}

// hostsRenamed puts the new name where the old one was in /etc/hosts, and
// makes sure the name resolves on the server itself (sudo, mail and others
// ask for it).
func hostsRenamed(hosts, old, name string) string {
	short, _, _ := strings.Cut(name, ".")
	oldShort, _, _ := strings.Cut(old, ".")
	var lines []string
	has := false
	for _, l := range strings.Split(strings.TrimRight(hosts, "\n"), "\n") {
		f := strings.Fields(l)
		if len(f) < 2 || strings.HasPrefix(f[0], "#") {
			lines = append(lines, l)
			continue
		}
		changed := false
		for i := 1; i < len(f) && !strings.HasPrefix(f[i], "#"); i++ {
			switch {
			case old != "" && f[i] == old:
				f[i], changed = name, true
			case oldShort != "" && oldShort != old && f[i] == oldShort && short != name:
				f[i], changed = short, true
			}
			if f[i] == name {
				has = true
			}
		}
		if changed {
			l = f[0] + "\t" + strings.Join(f[1:], " ")
		}
		lines = append(lines, l)
	}
	if !has {
		entry := "127.0.1.1\t" + name
		if short != name {
			entry += " " + short
		}
		lines = append(lines, entry)
	}
	return strings.Join(lines, "\n") + "\n"
}

// writeFileAtomic replaces path whole, with mode exactly (the agent's
// umask is 027).
func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	tmp := path + ".sova-tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}
