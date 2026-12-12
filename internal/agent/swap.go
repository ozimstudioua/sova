package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// The panel manages one swap file. Swap the admin set up some other way (a
// partition, another file) is shown but left alone.
const (
	SwapFile = "/swapfile"
	// swapDecided exists once the size was chosen: by the admin, or by the
	// first start on a small server. Its absence alone allows the automatic
	// swap file, so one the admin removed is not made again.
	swapDecided    = "/etc/sova/swap-decided"
	swapSysctl     = "/etc/sysctl.d/90-sova-swap.conf"
	SwapMaxMB      = 16384
	LowMemoryMB    = 2048 // below this the server counts as small
	swapAutoMB     = 1024
	swapDiskSpare  = 2048 // MB left free on the disk after the swap file
	swapAutoDiskMB = 5120 // free space needed before the automatic file
)

var swapMu sync.Mutex

type SwapStatus struct {
	MemMB      int  `json:"mem_mb"`
	SwapMB     int  `json:"swap_mb"`      // all active swap
	SwapUsedMB int  `json:"swap_used_mb"` // all active swap
	FileMB     int  `json:"file_mb"`      // the panel's swap file, 0 if off
	OtherMB    int  `json:"other_mb"`     // swap set up outside the panel
	DiskFreeMB int  `json:"disk_free_mb"` // on the file's disk, the file not counted
	MaxMB      int  `json:"max_mb"`
	Low        bool `json:"low"` // a small server
}

type SwapSetParams struct {
	SizeMB int `json:"size_mb"` // 0 turns the swap file off
}

func meminfo() map[string]int {
	out := map[string]int{}
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		n, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimSpace(v), " kB"))
		out[k] = n / 1024
	}
	return out
}

// MemTotalMB is the server's memory, 0 if unknown.
func MemTotalMB() int { return meminfo()["MemTotal"] }

func lowMemory() bool {
	m := MemTotalMB()
	return m > 0 && m < LowMemoryMB
}

type swapArea struct {
	path         string
	sizeMB, used int
}

func activeSwaps() []swapArea {
	b, err := os.ReadFile("/proc/swaps")
	if err != nil {
		return nil
	}
	var out []swapArea
	for i, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if i == 0 || len(f) < 4 {
			continue
		}
		size, _ := strconv.Atoi(f[2])
		used, _ := strconv.Atoi(f[3])
		out = append(out, swapArea{strings.ReplaceAll(f[0], `\040`, " "), size / 1024, used / 1024})
	}
	return out
}

func diskFreeMB(dir string) int {
	var st syscall.Statfs_t
	if syscall.Statfs(dir, &st) != nil {
		return 0
	}
	return int(st.Bavail * uint64(st.Bsize) / (1 << 20))
}

func swapStatus() SwapStatus {
	st := SwapStatus{MemMB: MemTotalMB(), DiskFreeMB: diskFreeMB("/"), MaxMB: SwapMaxMB}
	st.Low = st.MemMB > 0 && st.MemMB < LowMemoryMB
	for _, a := range activeSwaps() {
		st.SwapMB += a.sizeMB
		st.SwapUsedMB += a.used
		if a.path == SwapFile {
			// The file's own size: /proc/swaps leaves out the header page.
			st.FileMB = a.sizeMB
			if fi, err := os.Stat(SwapFile); err == nil {
				st.FileMB = int(fi.Size() / (1 << 20))
			}
		} else {
			st.OtherMB += a.sizeMB
		}
	}
	if fi, err := os.Stat(SwapFile); err == nil {
		st.DiskFreeMB += int(fi.Size() / (1 << 20))
	}
	return st
}

func handleSwapStatus(_ context.Context, _ json.RawMessage) (any, error) {
	return swapStatus(), nil
}

func handleSwapSet(ctx context.Context, raw json.RawMessage) (any, error) {
	var p SwapSetParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.SizeMB != 0 && (p.SizeMB < 256 || p.SizeMB > SwapMaxMB) {
		return nil, fmt.Errorf("swap size must be 256…%d MB, or 0 to turn it off", SwapMaxMB)
	}
	swapMu.Lock()
	defer swapMu.Unlock()
	if err := setSwap(ctx, p.SizeMB); err != nil {
		return nil, err
	}
	_ = os.MkdirAll("/etc/sova", 0o755)
	_ = os.WriteFile(swapDecided, []byte(strconv.Itoa(p.SizeMB)+"\n"), 0o644)
	return swapStatus(), nil
}

func setSwap(ctx context.Context, sizeMB int) error {
	st := swapStatus()
	if sizeMB == st.FileMB && (sizeMB == 0 || fileExists(SwapFile)) {
		return nil
	}
	if sizeMB > 0 && sizeMB > st.DiskFreeMB-swapDiskSpare {
		return fmt.Errorf("not enough disk space: %d MB free, the swap file needs %d MB and %d MB should stay free", st.DiskFreeMB, sizeMB, swapDiskSpare)
	}
	if st.FileMB > 0 {
		// What is swapped out has to fit back into memory.
		var fileUsed int
		for _, a := range activeSwaps() {
			if a.path == SwapFile {
				fileUsed = a.used
			}
		}
		if avail := meminfo()["MemAvailable"]; fileUsed > 0 && fileUsed+128 > avail {
			return fmt.Errorf("not enough free memory to empty the swap file: %d MB in use, %d MB of memory available", fileUsed, avail)
		}
		if out, err := run(ctx, 10*time.Minute, "swapoff", SwapFile); err != nil {
			return fmt.Errorf("swapoff: %s", strings.TrimSpace(string(out)))
		}
	}
	if fi, err := os.Lstat(SwapFile); err == nil && !fi.Mode().IsRegular() {
		return errors.New(SwapFile + " is not a regular file")
	}
	_ = os.Remove(SwapFile)
	if sizeMB == 0 {
		return fstabSwap(false)
	}
	if err := makeSwapFile(ctx, sizeMB); err != nil {
		_ = os.Remove(SwapFile)
		_ = fstabSwap(false)
		return err
	}
	if _, err := writeIfChanged(swapSysctl, []byte("# Written by SOVA: use the swap file only when memory runs short.\nvm.swappiness = 10\n"), 0o644); err == nil {
		_, _ = run(ctx, 30*time.Second, "sysctl", "-q", "-p", swapSysctl)
	}
	return fstabSwap(true)
}

// makeSwapFile tries a quick allocation first; file systems where swapon
// refuses such a file get one written out in full.
func makeSwapFile(ctx context.Context, sizeMB int) error {
	try := func(create func() error) error {
		_ = os.Remove(SwapFile)
		f, err := os.OpenFile(SwapFile, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		f.Close()
		// Copy-on-write file systems (btrfs) need this before any data.
		_, _ = run(ctx, 30*time.Second, "chattr", "+C", SwapFile)
		if err := create(); err != nil {
			return err
		}
		if out, err := run(ctx, time.Minute, "mkswap", SwapFile); err != nil {
			return fmt.Errorf("mkswap: %s", strings.TrimSpace(string(out)))
		}
		if out, err := run(ctx, time.Minute, "swapon", SwapFile); err != nil {
			return fmt.Errorf("swapon: %s", strings.TrimSpace(string(out)))
		}
		return nil
	}
	err := try(func() error {
		if out, err := run(ctx, time.Minute, "fallocate", "-l", strconv.Itoa(sizeMB)+"M", SwapFile); err != nil {
			return fmt.Errorf("fallocate: %s", strings.TrimSpace(string(out)))
		}
		return nil
	})
	if err == nil {
		return nil
	}
	return try(func() error {
		if out, err := run(ctx, 15*time.Minute, "dd", "if=/dev/zero", "of="+SwapFile, "bs=1M", "count="+strconv.Itoa(sizeMB), "status=none"); err != nil {
			return fmt.Errorf("dd: %s", strings.TrimSpace(string(out)))
		}
		return nil
	})
}

// fstabSwap adds or removes the swap file's line in /etc/fstab.
func fstabSwap(on bool) error {
	b, err := os.ReadFile("/etc/fstab")
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	var lines []string
	found := false
	for _, l := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		if f := strings.Fields(l); len(f) >= 3 && f[0] == SwapFile && f[2] == "swap" {
			if !on || found {
				continue
			}
			found = true
		}
		lines = append(lines, l)
	}
	if on && !found {
		lines = append(lines, SwapFile+" none swap sw 0 0")
	}
	_, err = writeIfChanged("/etc/fstab", []byte(strings.Join(lines, "\n")+"\n"), 0o644)
	return err
}

// autoSwap gives a small server without any swap a swap file once, so that
// running short of memory slows it down instead of killing the database.
func autoSwap(ctx context.Context, log *slog.Logger) {
	if fileExists(swapDecided) {
		return
	}
	swapMu.Lock()
	defer swapMu.Unlock()
	decide := func(mb int) {
		_ = os.MkdirAll("/etc/sova", 0o755)
		_ = os.WriteFile(swapDecided, []byte(strconv.Itoa(mb)+"\n"), 0o644)
	}
	st := swapStatus()
	if !st.Low || st.SwapMB > 0 || fileExists(SwapFile) {
		decide(st.FileMB)
		return
	}
	if st.DiskFreeMB < swapAutoDiskMB {
		log.Warn("swap: little memory and no swap, but too little disk space for a swap file")
		decide(0)
		return
	}
	if err := setSwap(ctx, swapAutoMB); err != nil {
		log.Warn("swap: could not make a swap file", "err", err)
		decide(0)
		return
	}
	decide(swapAutoMB)
	log.Info("swap: little memory and no swap, made a swap file", "mb", swapAutoMB)
}

// ---- the spam filter on small servers ----

const (
	rspamdProxyLocal  = "/etc/rspamd/local.d/worker-proxy.inc"
	rspamdNormalLocal = "/etc/rspamd/local.d/worker-normal.inc"
)

// rspamdWorkers lets the milter proxy scan mail itself on a small server,
// so the separate scanner process (some 50–100 MB) is not needed. It
// reports whether the files changed; rspamd must restart to follow.
func rspamdWorkers() (bool, error) {
	if !lowMemory() {
		changed := false
		for _, p := range []string{rspamdProxyLocal, rspamdNormalLocal} {
			if b, err := os.ReadFile(p); err == nil && strings.HasPrefix(string(b), "# Managed by SOVA") {
				if os.Remove(p) == nil {
					changed = true
				}
			}
		}
		return changed, nil
	}
	c1, err := writeIfChanged(rspamdProxyLocal, []byte("# Managed by SOVA: a small server, the proxy scans mail itself.\nupstream \"local\" {\n  default = yes;\n  self_scan = yes;\n}\n"), 0o644)
	if err != nil {
		return false, err
	}
	c2, err := writeIfChanged(rspamdNormalLocal, []byte("# Managed by SOVA: a small server, the proxy scans mail instead.\nenabled = false;\n"), 0o644)
	return c1 || c2, err
}

// lowMemoryTune runs at the agent's start: it is where a server that has
// shrunk, or one installed before this existed, catches up.
func lowMemoryTune(ctx context.Context, log *slog.Logger) {
	autoSwap(ctx, log)
	if !mailInstalled() {
		return
	}
	if changed, err := rspamdWorkers(); err != nil {
		log.Warn("rspamd workers", "err", err)
	} else if changed {
		if out, err := run(ctx, time.Minute, "systemctl", "try-restart", "rspamd"); err != nil {
			log.Warn("rspamd restart", "err", err, "out", strings.TrimSpace(string(out)))
		}
	}
}
