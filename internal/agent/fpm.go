package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Each site owner runs its own PHP-FPM master per PHP version, as a systemd
// service in the owner's slice: the slice carries the owner's CPU and memory
// limits. The pools keep their sockets in /run/php, so web server
// configuration does not depend on which master serves them.

const fpmRoot = "/etc/sova/php"

func ownerFPMDir(owner, v string) string { return fpmRoot + "/" + owner + "/" + v }
func ownerPoolConf(owner, v string, id int64) string {
	return fmt.Sprintf("%s/pool.d/sova-site-%d.conf", ownerFPMDir(owner, v), id)
}
func legacyPoolConf(v string, id int64) string {
	return fmt.Sprintf("/etc/php/%s/fpm/pool.d/sova-site-%d.conf", v, id)
}
func ownerFPMUnit(owner, v string) string { return "sova-php" + v + "-" + owner + ".service" }

// ownerSlice names the owner's slice under sova.slice; '-' nests slices, so
// it is escaped the way systemd-escape does.
func ownerSlice(owner string) string {
	return "sova-" + strings.ReplaceAll(owner, "-", `\x2d`) + ".slice"
}

const unitDir = "/etc/systemd/system"

type fpmTarget struct{ Owner, Version string }

// fpmTargets collects masters to test and reload: Owner "" is the
// distribution's own phpX-fpm service.
type fpmTargets map[fpmTarget]bool

func (t fpmTargets) system() map[string]bool {
	m := map[string]bool{}
	for k := range t {
		if k.Owner == "" {
			m[k.Version] = true
		}
	}
	return m
}

func ownerFPMConf(owner, v string) string {
	d := ownerFPMDir(owner, v)
	return fmt.Sprintf(`; Managed by SOVA: PHP %[2]s for %[1]s. Edits here are overwritten.
[global]
pid = /run/sova-php/%[1]s-%[2]s.pid
error_log = syslog
syslog.ident = sova-php%[2]s-%[1]s
include = %[3]s/pool.d/*.conf
`, owner, v, d)
}

func ownerFPMService(owner, v string) string {
	return fmt.Sprintf(`# Managed by SOVA.
[Unit]
Description=PHP %[2]s FPM for %[1]s
After=network.target

[Service]
Type=notify
RuntimeDirectory=sova-php
RuntimeDirectoryPreserve=yes
ExecStart=%[3]s --nodaemonize --fpm-config %[4]s/php-fpm.conf
ExecReload=/bin/kill -USR2 $MAINPID
Slice=%[5]s
Restart=on-failure
RestartSec=3

[Install]
WantedBy=multi-user.target
`, owner, v, fpmBinary(v), ownerFPMDir(owner, v), ownerSlice(owner))
}

func testOwnerFPM(ctx context.Context, owner, v string) error {
	conf := ownerFPMDir(owner, v) + "/php-fpm.conf"
	if pools, _ := filepath.Glob(ownerFPMDir(owner, v) + "/pool.d/*.conf"); len(pools) == 0 {
		return nil
	}
	if _, err := os.Stat(conf); err != nil {
		// Not written yet: test the pools under a temporary master file.
		if err := os.WriteFile(conf, []byte(ownerFPMConf(owner, v)), 0o644); err != nil {
			return err
		}
	}
	if out, err := run(ctx, time.Minute, fpmBinary(v), "-t", "--fpm-config", conf); err != nil {
		return fmt.Errorf("PHP %s FPM rejected the configuration: %s", v, strings.TrimSpace(string(out)))
	}
	return nil
}

// syncOwnerFPM starts, reloads or removes an owner's master to match its pools.
// ownerFPMStale tells whether an owner's master runs when it has no pools,
// or is down while it has some.
func ownerFPMStale(ctx context.Context, owner, v string) (hasPools, stale bool) {
	pools, _ := filepath.Glob(ownerFPMDir(owner, v) + "/pool.d/*.conf")
	unit := ownerFPMUnit(owner, v)
	_, err := os.Stat(unitDir + "/" + unit)
	if len(pools) == 0 {
		return false, err == nil
	}
	out, _ := run(ctx, 30*time.Second, "systemctl", "is-active", unit)
	return true, strings.TrimSpace(string(out)) != "active"
}

func syncOwnerFPM(ctx context.Context, owner, v string) error {
	dir := ownerFPMDir(owner, v)
	unit := ownerFPMUnit(owner, v)
	unitPath := unitDir + "/" + unit
	pools, _ := filepath.Glob(dir + "/pool.d/*.conf")
	if len(pools) == 0 {
		if _, err := os.Stat(unitPath); err == nil {
			_, _ = run(ctx, 2*time.Minute, "systemctl", "disable", "--now", "--quiet", unit)
			_ = os.Remove(unitPath)
			_, _ = run(ctx, time.Minute, "systemctl", "daemon-reload")
		}
		_ = os.RemoveAll(dir)
		_ = os.Remove(filepath.Dir(dir))
		return nil
	}
	if err := os.WriteFile(dir+"/php-fpm.conf", []byte(ownerFPMConf(owner, v)), 0o644); err != nil {
		return err
	}
	svc := ownerFPMService(owner, v)
	if old, _ := os.ReadFile(unitPath); string(old) != svc {
		if err := os.WriteFile(unitPath, []byte(svc), 0o644); err != nil {
			return err
		}
		markOwn(unitPath)
		if out, err := run(ctx, time.Minute, "systemctl", "daemon-reload"); err != nil {
			return fmt.Errorf("daemon-reload: %s", strings.TrimSpace(string(out)))
		}
		// A changed unit (slice, binary) needs a restart, not a reload.
		_, _ = run(ctx, 2*time.Minute, "systemctl", "stop", unit)
	}
	// Settings that change how scripts compile: a reload keeps the opcache
	// with scripts compiled the old way (short tags off showing code as
	// text), so a change of them restarts the master.
	compile := compileSettings(pools)
	if old, err := os.ReadFile(dir + "/compile.state"); (err == nil && string(old) != compile) || (err != nil && compile != "") {
		_, _ = run(ctx, 2*time.Minute, "systemctl", "stop", unit)
	}
	_ = os.WriteFile(dir+"/compile.state", []byte(compile), 0o644)
	_, _ = run(ctx, time.Minute, "systemctl", "enable", "--quiet", unit)
	if out, err := run(ctx, 2*time.Minute, "systemctl", "reload-or-restart", unit); err != nil {
		return fmt.Errorf("start %s: %s", unit, strings.TrimSpace(string(out)))
	}
	return nil
}

// compileSettings: the pools' lines that change how PHP compiles a script.
func compileSettings(pools []string) string {
	var out []string
	for _, p := range pools {
		b, _ := os.ReadFile(p)
		for _, l := range strings.Split(string(b), "\n") {
			if strings.Contains(l, "short_open_tag") || strings.Contains(l, "asp_tags") {
				out = append(out, filepath.Base(p)+" "+strings.TrimSpace(l))
			}
		}
	}
	sort.Strings(out)
	return strings.Join(out, "\n")
}

// ownerFPMUnits lists the owner masters of version v ("" for all versions).
func ownerFPMUnits(v string) []fpmTarget {
	var out []fpmTarget
	dirs, _ := filepath.Glob(fpmRoot + "/*/*/pool.d")
	for _, d := range dirs {
		ver := filepath.Base(filepath.Dir(d))
		owner := filepath.Base(filepath.Dir(filepath.Dir(d)))
		if v == "" || v == ver {
			out = append(out, fpmTarget{owner, ver})
		}
	}
	return out
}

// restartPHP restarts the distribution's master of version v and every
// owner's master of it, after its extensions or php.ini changed.
func restartPHP(ctx context.Context, v string) error {
	unit := "php" + v + "-fpm"
	if out, err := run(ctx, 2*time.Minute, "systemctl", "restart", unit); err != nil {
		return fmt.Errorf("restart %s: %s", unit, strings.TrimSpace(string(out)))
	}
	for _, t := range ownerFPMUnits(v) {
		if _, err := os.Stat(unitDir + "/" + ownerFPMUnit(t.Owner, t.Version)); err == nil {
			_, _ = run(ctx, 2*time.Minute, "systemctl", "restart", ownerFPMUnit(t.Owner, t.Version))
		}
	}
	return nil
}

var poolUserRe = regexp.MustCompile(`(?m)^user = ([a-z_][a-z0-9_-]{0,30})$`)

// migrateSitePools moves site pools from the distribution's masters to the
// owners' own ones. It runs when the agent starts and is a no-op afterwards.
func migrateSitePools(ctx context.Context, log *slog.Logger) {
	old, _ := filepath.Glob("/etc/php/*/fpm/pool.d/sova-site-*.conf")
	if len(old) == 0 {
		return
	}
	configMu.Lock()
	defer configMu.Unlock()
	system := map[string]bool{}
	owners := map[fpmTarget]bool{}
	for _, path := range old {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		m := poolUserRe.FindSubmatch(data)
		if m == nil || !ValidSysUser(string(m[1])) {
			continue
		}
		v := filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(path))))
		owner := string(m[1])
		dst := ownerFPMDir(owner, v) + "/pool.d/" + filepath.Base(path)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			continue
		}
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			continue
		}
		_ = os.Remove(path)
		system[v] = true
		owners[fpmTarget{owner, v}] = true
	}
	// The old master lets go of the sockets before the new ones take them.
	for v := range system {
		_, _ = run(ctx, 2*time.Minute, "systemctl", "reload-or-restart", "php"+v+"-fpm")
	}
	for t := range owners {
		if err := syncOwnerFPM(ctx, t.Owner, t.Version); err != nil {
			log.Warn("php pools", "owner", t.Owner, "err", err)
		}
	}
}

// ---------------------------------------------------------------- limits

type LimitsParams struct {
	Owner      string `json:"owner"`
	CPUPercent int    `json:"cpu_percent"` // 100 = one core; 0 = no limit
	MemoryMB   int    `json:"memory_mb"`   // 0 = no limit
}

func (p *LimitsParams) Validate() error {
	if !ValidSysUser(p.Owner) {
		return errors.New("invalid owner")
	}
	if p.CPUPercent < 0 || p.CPUPercent > 100*1024 || p.MemoryMB < 0 || p.MemoryMB > 1<<24 {
		return errors.New("invalid limits")
	}
	return nil
}

func sliceBody(p *LimitsParams) string {
	var b strings.Builder
	b.WriteString("[Slice]\nCPUAccounting=yes\nMemoryAccounting=yes\n")
	if p.CPUPercent > 0 {
		fmt.Fprintf(&b, "CPUQuota=%d%%\n", p.CPUPercent)
	}
	if p.MemoryMB > 0 {
		// Reclaim first, then the hard limit; no swap past it.
		fmt.Fprintf(&b, "MemoryHigh=%dM\nMemoryMax=%dM\nMemorySwapMax=0\n", p.MemoryMB*9/10, p.MemoryMB)
	}
	return b.String()
}

const cronPAM = "/etc/pam.d/cron"
const cronPAMLine = "session optional pam_systemd.so # SOVA: cron jobs run in their owner's slice, under its limits"

// ensureCronSessions makes cron register its jobs with logind, so a job runs
// in its owner's user slice and under the same limits as SSH logins.
func ensureCronSessions() {
	data, err := os.ReadFile(cronPAM)
	if err != nil || strings.Contains(string(data), "pam_systemd.so") {
		return
	}
	s := strings.TrimRight(string(data), "\n") + "\n" + cronPAMLine + "\n"
	_ = os.WriteFile(cronPAM, []byte(s), 0o644)
	markOwn(cronPAM)
}

// limitsPendingDir marks owners whose limit files systemd has not taken yet
// (runtime only: after a reboot systemd reads the files anyway).
const limitsPendingDir = "/run/sova-limits-pending"

// handleLimitsSet applies an owner's CPU and memory limits: to its PHP
// masters' slice and to its logins (SSH, SFTP, cron), each its own budget.
func handleLimitsSet(ctx context.Context, params json.RawMessage) (any, error) {
	var p LimitsParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	u, err := user.Lookup(p.Owner)
	if err != nil {
		return map[string]string{"status": "absent"}, nil
	}
	uid, _ := strconv.Atoi(u.Uid)
	if uid < 1000 {
		return nil, errors.New("not a site owner account")
	}
	body := sliceBody(&p)
	slice := unitDir + "/" + ownerSlice(p.Owner)
	dropIn := fmt.Sprintf("%s/user-%d.slice.d/50-sova.conf", unitDir, uid)
	limited := p.CPUPercent > 0 || p.MemoryMB > 0
	c1, err := writeIfChanged(slice, []byte("# Managed by SOVA.\n[Unit]\nDescription=Limits of "+p.Owner+"\n\n"+body), 0o644)
	if err != nil {
		return nil, err
	}
	var c2 bool
	if limited {
		if err := os.MkdirAll(filepath.Dir(dropIn), 0o755); err != nil {
			return nil, err
		}
		if c2, err = writeIfChanged(dropIn, []byte("# Managed by SOVA.\n"+body), 0o644); err != nil {
			return nil, err
		}
		ensureCronSessions()
	} else if os.Remove(dropIn) == nil {
		c2 = true
	}
	_ = os.Remove(filepath.Dir(dropIn)) // only when empty
	// Files written by a call that did not get through to systemd: the same
	// files next time are not "unchanged" until it does.
	pending := filepath.Join(limitsPendingDir, p.Owner)
	if !c1 && !c2 {
		if _, err := os.Stat(pending); err != nil {
			return map[string]string{"status": "unchanged"}, nil
		}
	}
	_ = os.MkdirAll(limitsPendingDir, 0o700)
	if err := os.WriteFile(pending, nil, 0o600); err != nil {
		return nil, err
	}
	if out, err := run(ctx, time.Minute, "systemctl", "daemon-reload"); err != nil {
		return nil, fmt.Errorf("daemon-reload: %s", strings.TrimSpace(string(out)))
	}
	// Running slices take the new values at once.
	props := []string{"CPUQuota=", "MemoryHigh=infinity", "MemoryMax=infinity", "MemorySwapMax=infinity"}
	if p.CPUPercent > 0 {
		props[0] = fmt.Sprintf("CPUQuota=%d%%", p.CPUPercent)
	}
	if p.MemoryMB > 0 {
		props[1] = fmt.Sprintf("MemoryHigh=%dM", p.MemoryMB*9/10)
		props[2] = fmt.Sprintf("MemoryMax=%dM", p.MemoryMB)
		props[3] = "MemorySwapMax=0"
	}
	for _, unit := range []string{ownerSlice(p.Owner), fmt.Sprintf("user-%d.slice", uid)} {
		if out, _ := run(ctx, time.Minute, "systemctl", "is-active", unit); strings.TrimSpace(string(out)) == "active" {
			if out, err := run(ctx, time.Minute, "systemctl", append([]string{"set-property", "--runtime", unit}, props...)...); err != nil {
				return nil, fmt.Errorf("%s: %s", unit, strings.TrimSpace(string(out)))
			}
		}
	}
	_ = os.Remove(pending)
	return map[string]string{"status": "applied"}, nil
}

// removeOwnerLimits drops an owner's slice and login limits.
func removeOwnerLimits(ctx context.Context, owner string, uid string) {
	for _, t := range ownerFPMUnits("") {
		if t.Owner == owner {
			_ = os.RemoveAll(ownerFPMDir(owner, t.Version) + "/pool.d")
			_ = syncOwnerFPM(ctx, owner, t.Version)
		}
	}
	_ = os.RemoveAll(fpmRoot + "/" + owner)
	_ = os.Remove(unitDir + "/" + ownerSlice(owner))
	if uid != "" {
		_ = os.RemoveAll(unitDir + "/user-" + uid + ".slice.d/50-sova.conf")
		_ = os.Remove(unitDir + "/user-" + uid + ".slice.d")
	}
	_, _ = run(ctx, time.Minute, "systemctl", "daemon-reload")
}

// ---------------------------------------------------------------- usage

type OwnerUsage struct {
	CPUUsec  int64 `json:"cpu_usec"` // PHP, total since its slice started
	MemBytes int64 `json:"mem_bytes"`
}

// handleLimitsUsage reports what each owner's PHP uses now.
func handleLimitsUsage(_ context.Context, params json.RawMessage) (any, error) {
	var p struct {
		Owners []string `json:"owners"`
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	out := map[string]OwnerUsage{}
	for _, o := range p.Owners {
		if !ValidSysUser(o) {
			continue
		}
		dir := "/sys/fs/cgroup/sova.slice/" + ownerSlice(o)
		var u OwnerUsage
		if b, err := os.ReadFile(dir + "/memory.current"); err == nil {
			u.MemBytes, _ = strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
		}
		if b, err := os.ReadFile(dir + "/cpu.stat"); err == nil {
			for _, l := range strings.Split(string(b), "\n") {
				if f := strings.Fields(l); len(f) == 2 && f[0] == "usage_usec" {
					u.CPUUsec, _ = strconv.ParseInt(f[1], 10, 64)
				}
			}
		}
		out[o] = u
	}
	return out, nil
}
