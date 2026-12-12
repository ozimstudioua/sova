package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// The system watch looks where an intruder who got in leaves a way back:
// what starts by itself (cron, systemd, init scripts), who may get in and
// become root (sudoers, sshd, PAM, authorized_keys, accounts), what every
// program loads (ld.so.preload) and shells read, programs in /usr/local, and
// programs or scripts left in the temporary folders. What packages bring is
// recognised by dpkg's log; what the panel writes itself, by its own record.

type SysScanParams struct {
	Since  int64    `json:"since"`
	Owners []string `json:"owners"` // the panel's owners: their crontabs are theirs
}

type SysAccount struct {
	Name  string `json:"name"`
	UID   int    `json:"uid"`
	Shell string `json:"shell"`
}

type SysScanResult struct {
	Hits      []FileHit         `json:"hits"`
	Truncated bool              `json:"truncated"`
	Accounts  []SysAccount      `json:"accounts"`
	Admins    map[string]string `json:"admins"` // group -> members, for groups that make root
}

type sysRoot struct {
	path string
	kind string // autostart | access | preload | startup | program | temp
}

var sysRoots = []sysRoot{
	{"/etc/crontab", "autostart"}, {"/etc/cron.d", "autostart"}, {"/etc/cron.hourly", "autostart"},
	{"/etc/cron.daily", "autostart"}, {"/etc/cron.weekly", "autostart"}, {"/etc/cron.monthly", "autostart"},
	{"/var/spool/cron", "autostart"}, {"/etc/systemd/system", "autostart"}, {"/lib/systemd/system", "autostart"},
	{"/usr/lib/systemd/system", "autostart"}, {"/etc/init.d", "autostart"}, {"/etc/rc.local", "autostart"},
	{"/etc/sudoers", "access"}, {"/etc/sudoers.d", "access"}, {"/etc/ssh/sshd_config", "access"},
	{"/etc/ssh/sshd_config.d", "access"}, {"/etc/pam.d", "access"}, {"/root/.ssh", "access"},
	{"/etc/ld.so.preload", "preload"}, {"/etc/ld.so.conf", "preload"}, {"/etc/ld.so.conf.d", "preload"},
	{"/etc/profile", "startup"}, {"/etc/profile.d", "startup"}, {"/etc/bash.bashrc", "startup"},
	{"/etc/environment", "startup"}, {"/root/.bashrc", "startup"}, {"/root/.profile", "startup"},
	{"/root/.bash_profile", "startup"},
	{"/usr/local/bin", "program"}, {"/usr/local/sbin", "program"}, {"/usr/local/lib", "program"},
	{"/tmp", "temp"}, {"/var/tmp", "temp"}, {"/dev/shm", "temp"},
}

// ---- what the agent wrote itself ----

const ownRecordFile = "/etc/sova/agent-own.json"

var own struct {
	sync.Mutex
	m map[string]int64 // path -> ctime in ns right after the agent wrote it
}

func ctimeNs(path string) int64 {
	var st unix.Statx_t
	if unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_CTIME, &st) != nil {
		return 0
	}
	return st.Ctime.Sec*1e9 + int64(st.Ctime.Nsec)
}

func loadOwn() {
	if own.m != nil {
		return
	}
	own.m = map[string]int64{}
	if b, err := os.ReadFile(ownRecordFile); err == nil {
		_ = json.Unmarshal(b, &own.m)
	}
}

// markOwn records that the agent wrote a file, as it is now.
func markOwn(paths ...string) {
	own.Lock()
	defer own.Unlock()
	loadOwn()
	for _, p := range paths {
		if c := ctimeNs(p); c != 0 {
			own.m[p] = c
		} else {
			delete(own.m, p)
		}
	}
	saveOwn()
}

func saveOwn() {
	for p, c := range own.m {
		if ctimeNs(p) != c {
			delete(own.m, p) // gone or changed since: no longer ours
		}
	}
	if b, err := json.Marshal(own.m); err == nil {
		_ = os.MkdirAll(filepath.Dir(ownRecordFile), 0o755)
		tmp := ownRecordFile + ".tmp"
		if os.WriteFile(tmp, b, 0o600) == nil {
			_ = os.Rename(tmp, ownRecordFile)
		}
	}
}

func isOwn(path string, c int64) bool {
	own.Lock()
	defer own.Unlock()
	loadOwn()
	return own.m[path] == c
}

// markInstalled records the panel's own files as the install left them.
func markInstalled() {
	markOwn("/usr/local/bin/sova", unitDir+"/sova-agent.service", unitDir+"/sova-panel.service")
}

// ---- packages ----

// dpkgRuns lists when dpkg worked since a moment, from its log: lines
// less than five minutes apart make one run.
func dpkgRuns(since int64) [][2]int64 {
	var times []int64
	files, _ := filepath.Glob("/var/log/dpkg.log*")
	for _, f := range files {
		if strings.HasSuffix(f, ".gz") {
			continue
		}
		if fi, err := os.Stat(f); err != nil || fi.ModTime().Unix() < since-600 {
			continue
		}
		fh, err := os.Open(f)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(fh)
		for sc.Scan() {
			l := sc.Text()
			if len(l) < 19 {
				continue
			}
			t, err := time.ParseInLocation("2006-01-02 15:04:05", l[:19], localZone())
			if err == nil && t.Unix() >= since-600 {
				times = append(times, t.Unix())
			}
		}
		fh.Close()
	}
	sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
	var runs [][2]int64
	for _, t := range times {
		if n := len(runs); n > 0 && t-runs[n-1][1] <= 300 {
			runs[n-1][1] = t
			continue
		}
		runs = append(runs, [2]int64{t, t})
	}
	return runs
}

func inRun(t int64, runs [][2]int64) bool {
	for _, r := range runs {
		if t >= r[0]-5 && t <= r[1]+5 {
			return true
		}
	}
	return false
}

// packageFiles lists the files packages own, and the configuration files
// their scripts keep through ucf.
func packageFiles() map[string]bool {
	m := map[string]bool{}
	lists, _ := filepath.Glob("/var/lib/dpkg/info/*.list")
	for _, f := range lists {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		for _, l := range strings.Split(string(b), "\n") {
			if l != "" {
				m[l] = true
			}
		}
	}
	if b, err := os.ReadFile("/var/lib/ucf/hashfile"); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			if f := strings.Fields(l); len(f) == 2 {
				m[f[1]] = true
			}
		}
	}
	return m
}

// ---- accounts ----

func readAccounts() ([]SysAccount, map[string]string) {
	var accts []SysAccount
	if b, err := os.ReadFile("/etc/passwd"); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			f := strings.Split(l, ":")
			if len(f) < 7 {
				continue
			}
			uid, err := strconv.Atoi(f[2])
			if err != nil {
				continue
			}
			accts = append(accts, SysAccount{Name: f[0], UID: uid, Shell: f[6]})
		}
	}
	admins := map[string]string{}
	if b, err := os.ReadFile("/etc/group"); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			f := strings.Split(l, ":")
			if len(f) < 4 {
				continue
			}
			switch f[0] {
			case "root", "sudo", "wheel", "admin":
				admins[f[0]] = f[3]
			}
		}
	}
	return accts, admins
}

// ---- the scan ----

func handleSysScan(ctx context.Context, params json.RawMessage) (any, error) {
	var p SysScanParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	res := &SysScanResult{Hits: []FileHit{}}
	res.Accounts, res.Admins = readAccounts()
	if p.Since == 0 {
		return res, nil
	}
	ownerTabs := map[string]bool{}
	for _, o := range p.Owners {
		ownerTabs[o] = true
	}
	runs := dpkgRuns(p.Since)
	var pkgFiles map[string]bool
	// Temporary folders last, each root with its own count: anyone can fill
	// /tmp, and that must not end the scan before root's keys are checked.
	var roots, temps []sysRoot
	for _, r := range sysRoots {
		if r.kind == "temp" {
			temps = append(temps, r)
		} else {
			roots = append(roots, r)
		}
	}
	homes, _ := filepath.Glob("/home/*/.ssh")
	for _, h := range homes {
		roots = append(roots, sysRoot{h, "access"})
	}
	roots = append(roots, temps...)
	for _, r := range roots {
		seen, hits := 0, 0
		_ = filepath.WalkDir(r.path, func(path string, d fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil || !d.Type().IsRegular() {
				return nil
			}
			if seen++; seen > maxScanFiles {
				res.Truncated = true
				return filepath.SkipAll
			}
			var st unix.Statx_t
			if unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_BTIME|unix.STATX_CTIME|unix.STATX_SIZE, &st) != nil {
				return nil
			}
			ctime := st.Ctime.Sec
			if ctime < p.Since {
				return nil
			}
			if r.path == "/var/spool/cron" && ownerTabs[filepath.Base(path)] {
				return nil // an owner's crontab: the panel's or their own
			}
			if isOwn(path, st.Ctime.Sec*1e9+int64(st.Ctime.Nsec)) {
				return nil
			}
			// A package's own file, written while dpkg worked.
			if inRun(ctime, runs) {
				if pkgFiles == nil {
					pkgFiles = packageFiles()
				}
				if pkgFiles[path] || pkgFiles[strings.Replace(path, "/lib/", "/usr/lib/", 1)] || pkgFiles[strings.Replace(path, "/usr/lib/", "/lib/", 1)] {
					return nil
				}
			}
			head, ok := sniff(path, 64<<10)
			if !ok {
				return nil // reached through a link swapped in, or not a file
			}
			kind := r.kind
			if kind == "program" || kind == "temp" {
				switch {
				case bytes.HasPrefix(head, []byte("\x7fELF")):
					kind = "binary"
				case bytes.HasPrefix(head, []byte("#!")):
					kind = "script"
				case bytes.Contains(head, []byte("<?php")):
					kind = "php"
				case r.kind == "temp":
					return nil // ordinary temporary files
				default:
					kind = "script"
				}
			}
			change := "modified"
			born := st.Btime.Sec
			if st.Mask&unix.STATX_BTIME == 0 {
				born = ctime
			}
			if born >= p.Since {
				change = "new"
			}
			if hits++; hits > maxHits/10 || len(res.Hits) >= maxHits {
				res.Truncated = true
				return filepath.SkipAll
			}
			res.Hits = append(res.Hits, FileHit{Path: path, Kind: kind, Change: change, Size: int64(st.Size), Time: ctime})
			return nil
		})
	}
	return res, nil
}
