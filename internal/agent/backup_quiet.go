package agent

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Databases of containers inside a copied folder.
//
// The files of a database that works, read one after another, are of different
// moments and may not start again. So such a folder is copied aside first, as
// it is; then its containers are paused, what has changed is copied over, and
// they go on. The pause is as long as the changes of the last seconds take.
// What lies aside is what a power cut would leave, and databases are made to
// come back from that. The backup is made from there.

const (
	quietPrefix = ".quiet-"
	quietPause  = time.Minute // the longest pause
	quietGuard  = 3 * time.Minute
	guardPrefix = "sova-unpause-"
)

// overlay: the folder aside is seen at the place of the real one.
type overlay struct{ aside, at string }

// bind is the pair for systemd: each name has its own quotes.
func (o overlay) bind() string { return `"` + o.aside + `":"` + o.at + `"` }

type quietDB struct {
	dir   string
	ids   []string // the running containers that write there
	names []string
}

type dockerMounts struct {
	ID    string `json:"Id"`
	Name  string
	State struct{ Running, Paused, Restarting bool }
	// Source is on the server.
	Mounts []struct {
		Source string
		RW     bool
	}
}

func under(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, strings.TrimRight(dir, "/")+"/")
}

// leftOut: restic would not take p for these exclusions.
func leftOut(p string, excludes []string) bool {
	for _, e := range excludes {
		e = trimExclude(e)
		for q := p; q != "/" && q != "."; q = path.Dir(q) {
			name := q
			if !strings.HasPrefix(e, "/") {
				name = path.Base(q)
			}
			if ok, _ := path.Match(e, name); ok {
				return true
			}
		}
	}
	return false
}

// isDBFile tells a database by a file it always has.
func isDBFile(file string) bool {
	name := filepath.Base(file)
	switch name {
	case "PG_VERSION", "ibdata1", "WiredTiger", "dump.rdb", "appendonlydir", "appendonly.aof":
		return true
	}
	switch filepath.Ext(name) {
	case ".db", ".db3", ".sqlite", ".sqlite3":
		f, err := os.OpenFile(file, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return false
		}
		defer f.Close()
		b := make([]byte, 16)
		_, _ = io.ReadFull(f, b)
		return string(b) == "SQLite format 3\x00"
	}
	return false
}

// dbFolders are the topmost folders with a database, not deep and not for long.
func dbFolders(root string, excludes []string) []string {
	var found []string
	var look func(dir string, deep int)
	left := 20000
	look = func(dir string, deep int) {
		list, err := os.ReadDir(dir)
		if err != nil || leftOut(dir, excludes) {
			return
		}
		for _, e := range list {
			if left--; left < 0 {
				return
			}
			if e.Type()&^fs.ModeDir == 0 && isDBFile(dir+"/"+e.Name()) {
				found = append(found, dir)
				return
			}
		}
		for _, e := range list {
			if e.IsDir() && deep > 0 {
				look(dir+"/"+e.Name(), deep-1)
			}
		}
	}
	look(root, 5)
	return found
}

// quietDBs are the databases of running containers within dir.
func quietDBs(all []dockerMounts, dir string, excludes []string) []quietDB {
	var dbs []quietDB
	for _, c := range all {
		for _, m := range c.Mounts {
			src, err := filepath.EvalSymlinks(m.Source)
			if err != nil || !m.RW || !c.State.Running {
				continue
			}
			if under(dir, src) {
				src = dir
			} else if !under(src, dir) {
				continue
			}
			for _, d := range dbFolders(src, excludes) {
				if !slices.ContainsFunc(dbs, func(x quietDB) bool { return under(d, x.dir) }) {
					dbs = slices.DeleteFunc(dbs, func(x quietDB) bool { return under(x.dir, d) })
					dbs = append(dbs, quietDB{dir: d})
				}
			}
		}
	}
	for i := range dbs {
		for _, c := range all {
			writes := false
			for _, m := range c.Mounts {
				if src, err := filepath.EvalSymlinks(m.Source); err == nil && m.RW && (under(dbs[i].dir, src) || under(src, dbs[i].dir)) {
					writes = true
				}
			}
			// One someone paused already is quiet, and is not ours to wake.
			if writes && c.State.Running && !c.State.Paused {
				dbs[i].ids = append(dbs[i].ids, c.ID)
				dbs[i].names = append(dbs[i].names, strings.TrimPrefix(c.Name, "/"))
			}
		}
	}
	return dbs
}

func runningMounts(ctx context.Context) ([]dockerMounts, error) {
	if _, err := exec.LookPath("docker"); err != nil {
		return nil, nil
	}
	out, err := dockerRun(ctx, 30*time.Second, nil, "ps", "-q", "--no-trunc")
	if err != nil {
		return nil, err
	}
	ids := strings.Fields(string(out))
	if len(ids) == 0 {
		return nil, nil
	}
	// One that ended meanwhile makes inspect fail, but the rest is printed.
	out, err = dockerRun(ctx, 30*time.Second, nil, append([]string{"inspect", "--type", "container"}, ids...)...)
	var all []dockerMounts
	if jerr := json.Unmarshal(out, &all); jerr != nil {
		if err == nil {
			err = jerr
		}
		return nil, err
	}
	return all, nil
}

// quiet prepares the databases within dir. Those it could not are named in
// live, and are copied as they are.
func quiet(ctx context.Context, dir string, excludes []string) (over []overlay, notes, live []string, done func()) {
	done = func() {}
	all, err := runningMounts(ctx)
	if err != nil {
		return nil, nil, []string{dir + ": docker: " + err.Error()}, done
	}
	dbs := quietDBs(all, dir, excludes)
	if len(dbs) == 0 {
		return nil, nil, nil, done
	}
	if err := os.MkdirAll(BackupRoot, 0o700); err != nil {
		return nil, nil, []string{dir + ": " + err.Error()}, done
	}
	tmp, err := os.MkdirTemp(BackupRoot, quietPrefix)
	if err != nil {
		return nil, nil, []string{dir + ": " + err.Error()}, done
	}
	done = func() { _ = os.RemoveAll(tmp) }
	for i, d := range dbs {
		aside := fmt.Sprintf("%s/%d", tmp, i)
		pause, err := standstill(ctx, d, aside)
		if err != nil {
			_ = os.RemoveAll(aside)
			live = append(live, d.dir+": "+err.Error())
			continue
		}
		over = append(over, overlay{aside, d.dir})
		notes = append(notes, fmt.Sprintf("%s (%s, %.1f s)", d.dir, strings.Join(d.names, ", "), pause.Seconds()))
	}
	return over, notes, live, done
}

type quietFile struct {
	mode fs.FileMode
	size int64
	mod  time.Time
}

func quietList(root string) (map[string]quietFile, int64, error) {
	list, total := map[string]quietFile{}, int64(0)
	err := filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err == nil {
			var st fs.FileInfo
			if st, err = e.Info(); err == nil {
				rel, _ := filepath.Rel(root, p)
				list[rel] = quietFile{st.Mode(), st.Size(), st.ModTime()}
				if st.Mode().IsRegular() {
					total += st.Size()
				}
			}
		}
		if errors.Is(err, fs.ErrNotExist) && p != root {
			return nil // it lives
		}
		return err
	})
	return list, total, err
}

// changedSince are the files to copy again and those to remove aside. since
// is before the first copy began: anything written later is taken anew.
func changedSince(now, was map[string]quietFile, since time.Time) (again, gone []string) {
	for p, a := range now {
		b, ok := was[p]
		if ok && a.mode.Type() != b.mode.Type() {
			gone, ok = append(gone, p), false
		}
		if a.mode.IsDir() || !ok || a.mode != b.mode || a.size != b.size || !a.mod.Equal(b.mod) || !a.mod.Before(since) {
			again = append(again, p)
		}
	}
	for p := range was {
		if _, ok := now[p]; !ok {
			gone = append(gone, p)
		}
	}
	slices.Sort(again) // a folder before what is in it
	return again, gone
}

func standstill(ctx context.Context, d quietDB, aside string) (pause time.Duration, err error) {
	if strings.ContainsAny(d.dir, ":\"\\\n") {
		return 0, errors.New("a name that cannot be used")
	}
	_, size, err := quietList(d.dir)
	if err != nil {
		return 0, err
	}
	if free, reserve := takeReserve(BackupRoot); free-size-size/10 < reserve {
		return 0, fmt.Errorf("no room on the disk to copy %d MB aside", size>>20)
	}
	if err := os.Mkdir(aside, 0o700); err != nil {
		return 0, err
	}
	// After this, whatever is written to a file moves its time, also through
	// memory. A clock tick is coarser than a write: two seconds to spare.
	mark := func() time.Time {
		t := time.Now().Add(-2 * time.Second)
		_ = exec.CommandContext(ctx, "sync", "-f", d.dir).Run()
		return t
	}
	since := mark()
	// What vanished or broke on the way is seen below.
	if err := quietBox(ctx, d.dir, aside, nil, "cp", "-a", "-T", "/s", "/d"); err != nil && ctx.Err() != nil {
		return 0, err
	}
	// Much may have changed in a long copy: less of it is left for the pause.
	if time.Since(since) > 5*time.Second && len(d.ids) > 0 {
		next := mark()
		if err := catchUp(ctx, d.dir, aside, since); err == nil {
			since = next
		} else if ctx.Err() != nil {
			return 0, err
		}
	}

	ctx, cancel := context.WithTimeout(ctx, quietPause)
	defer cancel()
	if len(d.ids) > 0 {
		wake, err := pauseAll(ctx, d.ids)
		if err != nil {
			return 0, err
		}
		began := time.Now()
		defer func() {
			werr := wake()
			pause = time.Since(began)
			if err == nil {
				err = werr
			}
		}()
	}
	return 0, catchUp(ctx, d.dir, aside, since)
}

// catchUp makes aside the same as dir, which nobody changes now.
func catchUp(ctx context.Context, dir, aside string, since time.Time) error {
	now, _, err := quietList(dir)
	if err != nil {
		return err
	}
	was, _, err := quietList(aside)
	if err != nil {
		return err
	}
	again, gone := changedSince(now, was, since)
	for _, p := range gone {
		if err := os.RemoveAll(filepath.Join(aside, p)); err != nil {
			return err
		}
	}
	names := []byte(strings.Join(again, "\x00") + "\x00")
	return quietBox(ctx, dir, aside, names, "bash", "-c", `set -o pipefail
tar -C /s --null --no-recursion --verbatim-files-from -T - -S --format=posix --numeric-owner --acls --xattrs -cf - | tar -C /d --numeric-owner --acls --xattrs -xpf -`)
}

// quietBox runs a program that sees dir as /s, to read, and aside as /d:
// whoever owns the files cannot lead it elsewhere by a link.
var quietBox = func(ctx context.Context, dir, aside string, in []byte, args ...string) error {
	var id [8]byte
	_, _ = rand.Read(id[:])
	unit := "sova-quiet-" + hex.EncodeToString(id[:])
	cmd := exec.Command("systemd-run", append([]string{"--quiet", "--wait", "--pipe", "--collect", "--unit=" + unit,
		"--property=TemporaryFileSystem=/:ro", "--property=PrivateDevices=yes", "--property=PrivateNetwork=yes", "--property=NoNewPrivileges=yes",
		"--property=CapabilityBoundingSet=CAP_DAC_READ_SEARCH CAP_DAC_OVERRIDE CAP_CHOWN CAP_FOWNER CAP_FSETID CAP_MKNOD",
		"--property=BindReadOnlyPaths=/usr -/bin -/lib -/lib64",
		"--property=BindReadOnlyPaths=\"" + dir + "\":/s", "--property=BindPaths=\"" + aside + "\":/d", "--"}, args...)...)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	cmd.Stdin = bytes.NewReader(in)
	msg := &limitedBuffer{max: 4 << 10}
	cmd.Stderr = msg
	if err := cmd.Start(); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() {
		_ = exec.Command("systemctl", "kill", "--signal=KILL", unit+".service").Run()
		_ = cmd.Process.Kill()
	})
	defer stop()
	err := cmd.Wait()
	if ctx.Err() != nil {
		return errors.New("it took too long")
	}
	if err != nil {
		return fmt.Errorf("%s: %w: %s", args[0], err, firstLine(msg.String()))
	}
	return nil
}

// wakeLeft lets go at once the containers a stopped agent left paused, not
// waiting for their timers.
func wakeLeft() {
	out, _ := exec.Command("systemctl", "list-units", "--all", "--plain", "--no-legend", guardPrefix+"*.timer").Output()
	for l := range strings.Lines(string(out)) {
		if f := strings.Fields(l); len(f) > 0 && strings.HasPrefix(f[0], guardPrefix) {
			_ = exec.Command("systemctl", "start", strings.TrimSuffix(f[0], ".timer")+".service").Run()
			_ = exec.Command("systemctl", "stop", f[0]).Run()
		}
	}
}

// pauseAll pauses containers. They go on by wake, and also by a timer of
// systemd, should this program end before that.
func pauseAll(ctx context.Context, ids []string) (wake func() error, err error) {
	docker, err := exec.LookPath("docker")
	if err != nil {
		return nil, err
	}
	var id [8]byte
	_, _ = rand.Read(id[:])
	guard := guardPrefix + hex.EncodeToString(id[:])
	// Each on its own: one that is gone must not leave the others asleep.
	script := `d=$1; shift; for c; do "$d" unpause "$c"; done; :`
	if out, err := exec.CommandContext(ctx, "systemd-run", append([]string{"--quiet", "--collect", "--unit=" + guard,
		fmt.Sprintf("--on-active=%d", int(quietGuard.Seconds())), "--timer-property=AccuracySec=1s",
		"/bin/sh", "-c", script, "sh", docker}, ids...)...).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("systemd-run: %w: %s", err, firstLine(string(out)))
	}
	wake = func() error {
		var failed error
		for _, c := range ids {
			for try := 0; ; try++ {
				_, err := dockerRun(context.Background(), 20*time.Second, nil, "unpause", c)
				if err == nil || strings.Contains(err.Error(), "not paused") || strings.Contains(err.Error(), "No such container") || strings.Contains(err.Error(), "is not running") {
					break
				}
				if try == 2 {
					failed = fmt.Errorf("a container stays paused for up to %s: %w", quietGuard, err)
					break
				}
				time.Sleep(time.Second)
			}
		}
		if failed == nil { // otherwise the timer tries once more
			_ = exec.Command("systemctl", "stop", guard+".timer").Run()
		}
		return failed
	}
	if _, err := dockerRun(ctx, 20*time.Second, nil, append([]string{"pause"}, ids...)...); err != nil {
		_ = wake()
		return nil, err
	}
	return wake, nil
}
