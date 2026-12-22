package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Folders of this server in the copies another SOVA takes by a key: any that
// the administrator here named, not only sites.

// RestoredRoot is where folders come back to. Not into their place: a folder
// like /etc is not to be replaced whole under a running server.
const RestoredRoot = "/var/backups/sova-restored"

type IncDirParams struct {
	IncRepo
	Path     string   `json:"path"`
	Excludes []string `json:"excludes"`
}

// CleanBackupDir is the folder's path as it is kept, or an error for one that
// cannot be copied.
func CleanBackupDir(p string) (string, error) {
	p = strings.TrimSpace(p)
	if !ValidPullPath(p) {
		return "", errors.New("invalid folder")
	}
	p = filepath.Clean(p)
	for _, no := range []string{"/proc", "/sys", "/dev", "/run", "/io", "/cache", BackupRoot, RestoredRoot, resticCache} {
		if p == "/" || InDir(p, no) {
			return "", errors.New("this folder cannot be copied")
		}
	}
	return p, nil
}

// InDir: p is dir or lies in it. Both are clean.
func InDir(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, "/")+"/")
}

// DirFile names the copy of a folder.
func DirFile(p string) string { return strings.TrimPrefix(pullFile(p), "pull-") }

// safeHome is the deepest folder on the way to p whose name only root can
// change. That one is shown to restic: whoever owns a folder further down may
// swap it for a link, and it will lead nowhere out of the home.
func safeHome(p string) string {
	parts := strings.Split(strings.TrimPrefix(p, "/"), "/")
	home := "/" + parts[0]
	for _, x := range parts[1:] {
		st, err := os.Lstat(home)
		if err != nil {
			break
		}
		sys, ok := st.Sys().(*syscall.Stat_t)
		if !ok || sys.Uid != 0 || st.Mode().Perm()&0o022 != 0 {
			break
		}
		home += "/" + x
	}
	return home
}

func handleIncDir(ctx context.Context, params json.RawMessage) (any, error) {
	var p IncDirParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	dir, err := CleanBackupDir(p.Path)
	if err != nil {
		return nil, err
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, fmt.Errorf("the folder %s is missing", dir)
	}
	if real != dir {
		return nil, fmt.Errorf("%s is a link: name the folder itself, %s", dir, real)
	}
	if st, err := os.Lstat(dir); err != nil || !st.IsDir() {
		return nil, fmt.Errorf("%s is not a folder", dir)
	}
	// Copies in copies would grow without end.
	args, err := excludeArgs(p.Excludes)
	if err != nil {
		return nil, err
	}
	args = append(args, copiesOut...)
	home := safeHome(dir)
	over, notes, live, done := quiet(ctx, dir, p.Excludes)
	defer done()
	res, err := excluded(p.Excludes)(incCopy(ctx, p.IncRepo, DirFile(dir), incRun{args: append(args, "--", dir), home: home, cwd: home, over: over}))
	if it, ok := res.(*BackupItem); ok && err == nil {
		it.Quiet, it.Live = notes, live
	}
	return res, err
}

var copiesOut = []string{"--exclude=" + BackupRoot, "--exclude=" + RestoredRoot, "--exclude=" + resticCache}

func excludeArgs(list []string) ([]string, error) {
	args := make([]string, 0, len(list)+4)
	for _, e := range list {
		if !ValidPullExclude(e) {
			return nil, fmt.Errorf("invalid exclusion %q", e)
		}
		args = append(args, "--exclude="+trimExclude(e))
	}
	return args, nil
}

func excluded(list []string) func(any, error) (any, error) {
	return func(res any, err error) (any, error) {
		if it, ok := res.(*BackupItem); ok && err == nil {
			it.Excluded = len(list) > 0
		}
		return res, err
	}
}

type DirSizesParams struct {
	Paths    []string `json:"paths"`
	Excludes []string `json:"excludes"`
}

// handleDirSizes measures folders as a copy would take them.
func handleDirSizes(ctx context.Context, params json.RawMessage) (any, error) {
	var p DirSizesParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if len(p.Paths) == 0 || len(p.Paths) > 2000 {
		return nil, errors.New("choose what to measure")
	}
	args, err := excludeArgs(p.Excludes)
	if err != nil {
		return nil, err
	}
	args = append(append([]string{"-sb"}, args...), copiesOut...)
	args = append(args, "--")
	for _, d := range p.Paths {
		if clean, err := CleanBackupDir(d); err != nil || clean != d {
			return nil, fmt.Errorf("invalid folder %q", d)
		}
		args = append(args, d)
	}
	ctx, cancel := context.WithTimeout(ctx, 110*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "nice", append([]string{"-n", "15", "du"}, args...)...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
	msg := &limitedBuffer{max: 4 << 10}
	cmd.Stderr = msg
	out, err := cmd.Output() // fails when anything vanished on the way
	if ctx.Err() != nil {
		return nil, errors.New("the folders are too big to measure in two minutes")
	}
	sizes := map[string]int64{}
	for _, l := range strings.Split(string(out), "\n") {
		if n, path, ok := strings.Cut(l, "\t"); ok {
			sizes[path], _ = strconv.ParseInt(n, 10, 64)
		}
	}
	if len(sizes) == 0 && err != nil {
		return nil, fmt.Errorf("du: %s", firstLine(msg.String()))
	}
	return sizes, nil
}

type BackupRestoreDirParams struct {
	BackupFileParams
	Path string `json:"path"`
	Need int64  `json:"need"` // bytes it will take
}

type RestoredDir struct {
	Path string `json:"path"`
}

// handleRestoreDir unpacks a folder's copy into a new folder only root can
// enter: what is in it may be another's setuid program.
func handleRestoreDir(ctx context.Context, params json.RawMessage) (any, error) {
	var p BackupRestoreDirParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	dir, err := CleanBackupDir(p.Path)
	if err != nil {
		return nil, err
	}
	p.File = DirFile(dir)
	if err := os.MkdirAll(RestoredRoot, 0o700); err != nil {
		return nil, err
	}
	if st, err := os.Lstat(RestoredRoot); err != nil || !st.IsDir() {
		return nil, errors.New(RestoredRoot + " is not a folder")
	}
	if err := os.Chmod(RestoredRoot, 0o700); err != nil {
		return nil, err
	}
	if free := diskFree(RestoredRoot); p.Need > free-(1<<30) {
		return nil, fmt.Errorf("not enough space: %d MB is needed and %d MB is free", p.Need>>20, free>>20)
	}
	name := strings.TrimSuffix(strings.TrimPrefix(p.File, "dir-"), ".tar.gz")
	to, err := os.MkdirTemp(RestoredRoot, time.Now().Format("20060102-150405")+"-"+name+"-")
	if err != nil {
		return nil, err
	}
	if err := untarInto(ctx, to, func(w io.Writer) error { return incRead(ctx, p.BackupFileParams, w) }); err != nil {
		_ = os.RemoveAll(to)
		return nil, err
	}
	return RestoredDir{Path: to}, nil
}

// untarInto unpacks what feed writes, with owners and modes as they were.
func untarInto(ctx context.Context, dir string, feed func(io.Writer) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, "tar", "--extract", "--file=-", "--directory", dir, "--same-owner", "--preserve-permissions", "--xattrs", "--xattrs-include=*")
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
	cmd.Dir = "/"
	out := &limitedBuffer{max: 8 << 10}
	cmd.Stdout, cmd.Stderr = out, out
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	ferr := feed(in)
	if ferr != nil {
		cancel() // half a copy is not to look like a whole one
	}
	_ = in.Close()
	werr := cmd.Wait()
	if werr != nil && strings.TrimSpace(out.String()) != "" {
		return fmt.Errorf("tar: %s", strings.TrimSpace(out.String()))
	}
	if ferr != nil {
		return ferr
	}
	return werr
}

// ---- how much space there is

type BackupSpaceParams struct {
	Target BackupTarget `json:"target"`
	// Repos: repositories to measure.
	Repos []string `json:"repos"`
}

// BackupSpace: Total 0 is unknown (S3 has no bounds, some servers do not say).
type BackupSpace struct {
	Total int64            `json:"total"`
	Free  int64            `json:"free"`
	Repos map[string]int64 `json:"repos"`
}

type spacer interface {
	Space(ctx context.Context) (total, free int64, err error)
}

func handleBackupSpace(ctx context.Context, params json.RawMessage) (any, error) {
	var p BackupSpaceParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	for _, r := range p.Repos {
		if !ValidIncRepo(r) {
			return nil, errors.New("invalid repository")
		}
	}
	res := BackupSpace{Repos: map[string]int64{}}
	var store any
	if p.Target.Type == "local" {
		store = localBlobs{BackupRoot}
		var st syscall.Statfs_t
		dir := BackupRoot
		if _, err := os.Stat(dir); err != nil { // no copies yet
			dir = "/var"
		}
		if err := syscall.Statfs(dir, &st); err != nil {
			return nil, err
		}
		// What root keeps for itself is not free and not anyone's.
		res.Free = int64(st.Bavail) * int64(st.Bsize)
		res.Total = int64(st.Blocks-st.Bfree)*int64(st.Bsize) + res.Free
	} else {
		rm, err := openRemote(ctx, p.Target)
		if err != nil {
			return nil, err
		}
		defer rm.Close()
		store = rm
		if s, ok := rm.(spacer); ok {
			if res.Total, res.Free, err = s.Space(ctx); err != nil && len(p.Repos) == 0 {
				return nil, err
			} else if err != nil {
				res.Total, res.Free = 0, 0
			}
		}
	}
	for _, r := range p.Repos {
		s, ok := store.(blobs)
		if !ok {
			break
		}
		var n int64
		for _, d := range []string{"data", "index", "snapshots"} {
			list, err := s.Files(ctx, r+"/"+d)
			if err != nil {
				return nil, err
			}
			for _, f := range list {
				n += f.Size
			}
		}
		res.Repos[r] = n
	}
	return res, nil
}

func (s *sftpRemote) Space(context.Context) (total, free int64, err error) {
	st, err := s.c.StatVFS(s.base)
	if err != nil {
		return 0, 0, nil // many servers do not know the question
	}
	free = int64(st.Bavail * st.Frsize)
	return int64((st.Blocks-st.Bfree)*st.Frsize) + free, free, nil
}

func (d *dropbox) Space(ctx context.Context) (total, free int64, err error) {
	var a struct {
		Used       int64 `json:"used"`
		Allocation struct {
			Tag       string `json:".tag"`
			Allocated int64  `json:"allocated"`
			Used      int64  `json:"used"` // by the whole team
		} `json:"allocation"`
	}
	if err := d.json(ctx, http.MethodPost, dropboxAPI+"/2/users/get_space_usage", json.RawMessage("null"), &a); err != nil {
		return 0, 0, err
	}
	used := a.Used
	if a.Allocation.Tag == "team" {
		used = a.Allocation.Used
	}
	return a.Allocation.Allocated, max(0, a.Allocation.Allocated-used), nil
}

func (g *gdrive) Space(ctx context.Context) (total, free int64, err error) {
	var a struct {
		Quota struct {
			Limit string `json:"limit"` // absent when there is none
			Usage string `json:"usage"`
		} `json:"storageQuota"`
	}
	if err := g.json(ctx, http.MethodGet, googleAPI+"/drive/v3/about?fields=storageQuota(limit,usage)", nil, &a); err != nil {
		return 0, 0, err
	}
	limit, _ := strconv.ParseInt(a.Quota.Limit, 10, 64)
	usage, _ := strconv.ParseInt(a.Quota.Usage, 10, 64)
	return limit, max(0, limit-usage), nil
}
