package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ClamAV over the files of one owner. The scanner takes apart whatever
// clients upload, so it runs as that owner and not as root: what breaks it
// gets no further than the files it came from, and no link leads it out.

var (
	ErrNoClamAV     = errors.New("ClamAV is not installed")
	ErrNoVirusBase  = errors.New("the virus database is not downloaded yet")
	ErrVirusMemory  = errors.New("not enough free memory")
	ErrVirusStopped = errors.New("the check was stopped")
)

const (
	virusMemoryMB = 1400 // the signatures alone take over a gigabyte
	virusMaxHits  = 1000
)

type VirusParams struct {
	Owner string `json:"owner"`
}

type VirusHit struct {
	Path      string `json:"path"` // under data/
	Signature string `json:"signature"`
}

type VirusResult struct {
	Files int64      `json:"files"`
	Hits  []VirusHit `json:"hits"`
}

type VirusStatus struct {
	Installed bool             `json:"installed"`
	BaseAt    int64            `json:"base_at"` // when the signatures were last updated
	Running   map[string]int64 `json:"running"` // owners being checked: files so far
}

type virusRun struct {
	cancel context.CancelFunc
	files  int64
	done   chan struct{}
}

var viruses = struct {
	sync.Mutex
	runs map[string]*virusRun
}{runs: map[string]*virusRun{}}

// virusBase is the time of the newest signatures, 0 without any.
func virusBase() int64 {
	var at int64
	main := false
	files, _ := filepath.Glob("/var/lib/clamav/*.c[vl]d")
	for _, f := range files {
		fi, err := os.Stat(f)
		if err != nil {
			continue
		}
		name := filepath.Base(f)
		main = main || strings.HasPrefix(name, "main.")
		if strings.HasPrefix(name, "daily.") {
			at = max(at, fi.ModTime().Unix())
		}
	}
	if !main {
		return 0
	}
	return at
}

func handleVirusStatus(context.Context, json.RawMessage) (any, error) {
	_, err := exec.LookPath("clamscan")
	st := VirusStatus{Installed: err == nil, BaseAt: virusBase(), Running: map[string]int64{}}
	viruses.Lock()
	defer viruses.Unlock()
	for o, r := range viruses.runs {
		st.Running[o] = r.files
	}
	return st, nil
}

func handleVirusCancel(_ context.Context, params json.RawMessage) (any, error) {
	var p VirusParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	viruses.Lock()
	defer viruses.Unlock()
	if r := viruses.runs[p.Owner]; r != nil {
		r.cancel()
	}
	return nil, nil
}

func handleVirusScan(ctx context.Context, params json.RawMessage) (any, error) {
	var p VirusParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	uid, gid, home, err := ownerAccount(p.Owner)
	if err != nil {
		return nil, err
	}
	if _, err := exec.LookPath("clamscan"); err != nil {
		return nil, ErrNoClamAV
	}
	if virusBase() == 0 {
		return nil, ErrNoVirusBase
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Hour)
	defer cancel()
	me := &virusRun{cancel: cancel, done: make(chan struct{})}
	for {
		viruses.Lock()
		old := viruses.runs[p.Owner]
		if old == nil {
			viruses.runs[p.Owner] = me
			viruses.Unlock()
			break
		}
		// The panel restarted and asks again: nobody waits for the first.
		old.cancel()
		viruses.Unlock()
		select {
		case <-old.done:
		case <-ctx.Done():
			return nil, ErrVirusStopped
		}
	}
	defer func() {
		viruses.Lock()
		delete(viruses.runs, p.Owner)
		viruses.Unlock()
		close(me.done)
	}()
	if m := meminfo(); m["MemAvailable"]+m["SwapFree"] < virusMemoryMB {
		return nil, ErrVirusMemory
	}

	root := home + "/data"
	// The first to be ended when memory runs out, the last to get the CPU.
	cmd := exec.CommandContext(ctx, "choom", "-n", "900", "--", "nice", "-n", "15", "ionice", "-c", "3",
		"clamscan", "--recursive", "--stdout", "--follow-dir-symlinks=0", "--follow-file-symlinks=0", "--cross-fs=no",
		"--max-filesize=50M", "--max-scansize=150M", "--max-dir-recursion=60",
		"--exclude-dir=^"+regexp.QuoteMeta(root)+"/(\\.trash|logs)(/|$)", "--", root)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C", "HOME=" + home}
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid), Groups: []uint32{uint32(gid)}}}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 10 * time.Second
	stderr := &tailBuffer{max: 4 << 10}
	cmd.Stderr = stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	res, whole := readClamScan(out, root, func() {
		viruses.Lock()
		me.files++
		viruses.Unlock()
	})
	err = cmd.Wait()
	if ctx.Err() != nil {
		return nil, ErrVirusStopped
	}
	// 1: something was found; 2: some file could not be read, and the rest
	// was checked. Without the summary at the end it did not finish.
	if !whole {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" && err != nil {
			msg = err.Error()
		}
		return nil, fmt.Errorf("clamscan: %s", msg)
	}
	return res, nil
}

// readClamScan reads "path: OK", "path: Name FOUND" and the summary. A file
// can be named to look like any of these lines; a path that is not inside
// the root is not taken.
func readClamScan(r io.Reader, root string, tick func()) (res VirusResult, whole bool) {
	res.Hits = []VirusHit{}
	in := bufio.NewReaderSize(r, 64<<10)
	seen := map[string]bool{}
	summary := false
	for {
		line, err := in.ReadString('\n')
		line = strings.TrimRight(line, "\r\n")
		switch {
		case strings.Contains(line, "- SCAN SUMMARY -"):
			summary = true
		case summary && strings.HasPrefix(line, "Scanned files: "):
			res.Files, _ = strconv.ParseInt(strings.TrimPrefix(line, "Scanned files: "), 10, 64)
			whole = true
		case strings.HasSuffix(line, " FOUND"):
			tick()
			path, sig, ok := cutLast(strings.TrimSuffix(line, " FOUND"), ": ")
			rel, inside := strings.CutPrefix(path, root+"/")
			if ok && inside && rel != "" && filepath.Clean("/"+rel) == "/"+rel && !seen[rel] && len(res.Hits) < virusMaxHits {
				seen[rel] = true
				res.Hits = append(res.Hits, VirusHit{Path: rel, Signature: sig})
			}
		case strings.HasPrefix(line, root+"/"):
			tick()
		}
		if err != nil {
			return res, whole
		}
	}
}

func cutLast(s, sep string) (before, after string, ok bool) {
	if i := strings.LastIndex(s, sep); i >= 0 {
		return s[:i], s[i+len(sep):], true
	}
	return s, "", false
}
