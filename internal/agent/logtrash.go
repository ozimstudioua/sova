package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

// LogTrashParams is deliberately separate from FSParams. Never run an
// arbitrary file manager operation as root, or trust an owner's .trash.
type LogTrashParams struct {
	Owner  string `json:"owner"`
	Path   string `json:"path"`
	Token  string `json:"token"`
	Action string `json:"action"`
}

var logToken = regexp.MustCompile("^[0-9a-f]{24}$")
var logName = regexp.MustCompile(`^logs/[^/]+\.log(\.[0-9]+(\.gz)?)?(\.restored-[a-f0-9]{8})*$`)
var logTrashMu sync.Mutex

func handleLogTrash(ctx context.Context, params json.RawMessage) (any, error) {
	var p LogTrashParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	uid, gid, home, err := ownerAccount(p.Owner)
	if err != nil {
		return nil, err
	}
	if KeptOwner(p.Owner) {
		return nil, os.ErrPermission
	}
	return nil, logTrash(ctx, home, uid, gid, p)
}

func logTrash(ctx context.Context, home string, uid, gid int, p LogTrashParams) error {
	if !logToken.MatchString(p.Token) || !logName.MatchString(p.Path) {
		return errors.New("invalid log path")
	}
	logTrashMu.Lock()
	defer logTrashMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	vault := home + "/.sova-log-trash"
	// Managed homes and their upper levels are owned by root and cannot be
	// swapped by a site. Check each level before going on to the next.
	dirs := []string{home}
	if p.Action != "purge" {
		dirs = append(dirs, home+"/data", home+"/data/logs")
	}
	for _, dir := range append(dirs, vault) {
		if dir == vault && p.Action == "trash" {
			if err := os.Mkdir(dir, 0700); err != nil && !os.IsExist(err) {
				return err
			}
		}
		st, err := os.Lstat(dir)
		if err != nil {
			if os.IsNotExist(err) && p.Action == "purge" {
				return nil
			}
			return err
		}
		if !st.IsDir() || int(st.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() || st.Mode().Perm()&0022 != 0 || dir == vault && st.Mode().Perm()&0077 != 0 {
			return os.ErrPermission
		}
	}
	src := home + "/data/" + p.Path
	saved := vault + "/" + p.Token
	switch p.Action {
	case "purge":
		if err := os.Remove(saved); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	case "restore":
		st, err := os.Lstat(saved)
		if err != nil {
			return err
		}
		if !safeLog(st, uid) {
			return os.ErrPermission
		}
		// Test and rename in a single operation, including when logrotate
		// creates a new log at the original name during a restore.
		err = moveLog(saved, src)
		if errors.Is(err, unix.EEXIST) {
			err = moveLog(saved, src+".restored-"+p.Token[:8])
			if errors.Is(err, unix.EEXIST) {
				return errors.New("restore destination occupied")
			}
		}
		return err
	case "trash":
		if _, err := os.Lstat(saved); !os.IsNotExist(err) {
			return errors.New("log already saved")
		}
	default:
		return errors.New("unknown log action")
	}
	st, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if !safeLog(st, uid) {
		return os.ErrPermission
	}
	if filepath.Ext(src) != ".log" {
		return moveLog(src, saved)
	}
	// Same copy-and-truncate approach as the panel's logrotate configuration.
	// Keep the inode open for nginx, Apache and PHP. Sync before truncation.
	f, err := os.OpenFile(src, os.O_RDWR|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	current, err := f.Stat()
	if err != nil || !os.SameFile(st, current) || !safeLog(current, uid) {
		return errors.New("log changed")
	}
	out, err := os.OpenFile(saved, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0640)
	if err != nil {
		return err
	}
	done := false
	defer func() {
		out.Close()
		if !done {
			os.Remove(saved)
		}
	}()
	if err := out.Chown(os.Geteuid(), gid); err != nil {
		return err
	}
	if err := out.Chmod(0640); err != nil {
		return err
	}
	// Catch up with writers, but bound the work for a perpetually busy log.
	var copied int64
	for range 5 {
		if err := ctx.Err(); err != nil {
			return err
		}
		// A sparse source may require far more space than it occupies.
		// Do not consume filesystem blocks reserved for the system.
		var space unix.Statfs_t
		if err := unix.Fstatfs(int(out.Fd()), &space); err != nil {
			return err
		}
		remaining := current.Size() - copied
		if space.Bsize <= 0 || uint64(remaining)/uint64(space.Bsize) >= space.Bavail {
			return unix.ENOSPC
		}
		n, err := io.CopyN(out, f, remaining)
		if err != nil {
			return err
		}
		copied += n
		if err := out.Sync(); err != nil {
			return err
		}
		next, err := os.Lstat(src)
		if err != nil || !os.SameFile(st, next) || !safeLog(next, uid) || next.Size() < copied {
			break
		}
		if next.Size() == copied {
			if !next.ModTime().Equal(current.ModTime()) {
				break
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := out.Close(); err != nil {
				return err
			}
			if err := f.Truncate(0); err != nil {
				return err
			}
			done = true
			return nil
		}
		current = next
	}
	return errors.New("log changed")
}

func safeLog(st os.FileInfo, uid int) bool {
	stat := st.Sys().(*syscall.Stat_t)
	return st.Mode().IsRegular() && stat.Nlink == 1 && (int(stat.Uid) == os.Geteuid() || int(stat.Uid) == uid)
}

func moveLog(from, to string) error {
	return unix.Renameat2(unix.AT_FDCWD, from, unix.AT_FDCWD, to, unix.RENAME_NOREPLACE)
}
