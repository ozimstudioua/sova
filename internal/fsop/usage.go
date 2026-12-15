package fsop

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"sort"
	"strings"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

type usageEntry struct {
	Name    string `json:"name"`
	Type    string `json:"type"`
	Size    int64  `json:"size"`
	Files   int    `json:"files"`
	Skipped int    `json:"skipped"`
}

type usageReport struct {
	Entries []usageEntry `json:"entries"`
	Size    int64        `json:"size"`
	Files   int          `json:"files"`
	Skipped int          `json:"skipped"`
	Count   int          `json:"count"`
}

// Like du in Run, measure logical file sizes. Never descend through a link.
// Read in batches and retain only the largest MaxList immediate children.
func usage(root *os.Root, p string, enc *json.Encoder) error {
	return scanUsage(context.Background(), root, p, enc, false)
}

// ServerUsage only returns metadata. Keep the privileged scanner separate
// from Run, which also handles writes.
func ServerUsage(ctx context.Context, root *os.Root, p string, enc *json.Encoder) error {
	clean, err := Clean(p)
	if err != nil || clean != p || virtualPath(p) {
		return errors.New("invalid path")
	}
	return scanUsage(ctx, root, p, enc, true)
}

func virtualPath(p string) bool {
	first, _, _ := strings.Cut(p, "/")
	switch first {
	case "proc", "sys", "dev", "run":
		return true
	}
	return false
}

// Each lookup is relative to an already open directory. No ancestor
// gets resolved again after it was checked, even during a rename.
func openUsageDir(parent *os.File, name string) (*os.File, error) {
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func scanUsage(ctx context.Context, root *os.Root, p string, enc *json.Encoder, server bool) error {
	if !server && InTrash(p) || len(p) > 4096 || strings.Count(p, "/") > 512 {
		return errors.New("invalid path")
	}
	start, err := root.Open(".")
	if err != nil {
		return err
	}
	depth := 0
	if p != "." {
		for _, part := range strings.Split(p, "/") {
			if part == "" || part == ".." || part == "." {
				start.Close()
				return errors.New("invalid path")
			}
			next, err := openUsageDir(start, part)
			start.Close()
			if err != nil {
				return err
			}
			start = next
			depth++
		}
	}
	defer start.Close()
	report := usageReport{Entries: []usageEntry{}}
	trim := func() {
		rows := report.Entries
		sort.Slice(rows, func(i, j int) bool {
			if rows[i].Size == rows[j].Size {
				return rows[i].Name < rows[j].Name
			}
			return rows[i].Size > rows[j].Size
		})
		report.Entries = rows[:min(len(rows), MaxList)]
	}
	// A bind mount can lead back to an ancestor. Only keep the current
	// stack, so memory use does not depend on the number of files.
	type dirID struct{ dev, ino uint64 }
	visiting := make(map[dirID]bool)
	var walk func(*os.File, int, *usageEntry) error
	walk = func(f *os.File, level int, parent *usageEntry) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if level > 513 {
			return errors.New("directory too deep")
		}
		var dir unix.Stat_t
		if err := unix.Fstat(int(f.Fd()), &dir); err != nil {
			return err
		}
		key := dirID{uint64(dir.Dev), dir.Ino}
		if visiting[key] {
			return errors.New("directory cycle")
		}
		visiting[key] = true
		defer delete(visiting, key)
		if server {
			var fs unix.Statfs_t
			if err := unix.Fstatfs(int(f.Fd()), &fs); err != nil {
				return err
			}
			switch fs.Type {
			case unix.PROC_SUPER_MAGIC, unix.SYSFS_MAGIC, unix.DEVPTS_SUPER_MAGIC, unix.CGROUP_SUPER_MAGIC, unix.CGROUP2_SUPER_MAGIC:
				return errors.New("virtual filesystem")
			}
		}
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			names, readErr := f.Readdirnames(256)
			for _, name := range names {
				if level == 0 && (server && virtualPath(name) || !server && name == TrashDir) {
					continue
				}
				var st unix.Stat_t
				if !utf8.ValidString(name) || unix.Fstatat(int(f.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW) != nil {
					report.Skipped++
					if parent != nil {
						parent.Skipped++
					}
					continue
				}
				row := parent
				if row == nil {
					row = &usageEntry{Name: name}
				}
				kind := "other"
				switch st.Mode & unix.S_IFMT {
				case unix.S_IFDIR:
					kind = "dir"
					next, err := openUsageDir(f, name)
					if err == nil {
						err = walk(next, level+1, row)
						next.Close()
					}
					if err != nil {
						if ctx.Err() != nil {
							return ctx.Err()
						}
						row.Skipped++
						report.Skipped++
					}
				case unix.S_IFREG:
					kind = "file"
					row.Files++
					row.Size += st.Size
				case unix.S_IFLNK:
					kind = "link"
				}
				if parent == nil {
					row.Type = kind
					report.Count++
					report.Size += row.Size
					report.Files += row.Files
					report.Entries = append(report.Entries, *row)
					if len(report.Entries) >= 2*MaxList {
						trim()
					}
				}
			}
			if readErr == io.EOF {
				return nil
			}
			if readErr != nil {
				return readErr
			}
		}
	}
	if err := walk(start, depth, nil); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	trim()
	return enc.Encode(report)
}
