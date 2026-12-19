package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
)

// SiteMoveParams moves the folder of a site from one owner's home to
// another's. Dir is the first part of the site's document root.
type SiteMoveParams struct {
	ID     int64  `json:"id"`
	Domain string `json:"domain"`
	From   string `json:"from"`
	To     string `json:"to"`
	Dir    string `json:"dir"`
}

func lookupOwner(name string) (*sysUser, error) {
	u, err := user.Lookup(name)
	if err != nil {
		return nil, err
	}
	if !ownerHome(name, u.HomeDir) {
		return nil, fmt.Errorf("the home of %s is %s, not %s/%s", name, u.HomeDir, WWWRoot, name)
	}
	su := &sysUser{Name: name}
	su.UID, _ = strconv.Atoi(u.Uid)
	su.GID, _ = strconv.Atoi(u.Gid)
	return su, nil
}

// handleSiteMove renames the folder into the new home and gives the new
// owner whatever the old one owned inside it. Files of anybody else (root,
// www-data) keep their owner, so a link planted inside cannot win root's
// files. Running it again after it is done changes nothing.
func handleSiteMove(ctx context.Context, params json.RawMessage) (any, error) {
	var p SiteMoveParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if p.ID <= 0 || !ValidDomain(p.Domain) || !ValidSysUser(p.From) || !ValidSysUser(p.To) || p.From == p.To ||
		!ValidDocRoot(p.Dir) || filepath.Base(p.Dir) != p.Dir || p.Dir == "." {
		return nil, errors.New("invalid move")
	}
	if KeptOwner(p.From) || KeptOwner(p.To) {
		return nil, errors.New("an account that was here before the panel keeps its sites")
	}
	from, err := lookupOwner(p.From)
	if err != nil {
		return nil, err
	}
	configMu.Lock()
	defer configMu.Unlock()
	to, err := ensureSysUser(ctx, p.To)
	if err != nil {
		return nil, err
	}
	src := WWWRoot + "/" + p.From + "/data/www/" + p.Dir
	dst := WWWRoot + "/" + p.To + "/data/www/" + p.Dir
	steps := []string{}
	if _, err := os.Lstat(src); errors.Is(err, os.ErrNotExist) {
		st, err := os.Lstat(dst)
		if err != nil || !st.IsDir() {
			// A site without files of its own: a redirect or a proxy.
			return map[string]any{"steps": []string{"no files to move"}}, nil
		}
		steps = append(steps, "files already moved")
	} else if err != nil {
		return nil, err
	} else {
		if _, err := os.Lstat(dst); err == nil {
			return nil, fmt.Errorf("%s already exists", dst)
		}
		if err := os.Rename(src, dst); err != nil {
			return nil, err
		}
		// Only a real folder may stay: a link put in its place goes back.
		if st, err := os.Lstat(dst); err != nil || !st.IsDir() {
			_ = os.Rename(dst, src)
			return nil, fmt.Errorf("%s is not a folder", src)
		}
		steps = append(steps, "files moved to "+dst)
	}
	n := 0
	err = filepath.WalkDir(dst, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return nil
		}
		uid, gid := -1, -1
		if int(st.Uid) == from.UID {
			uid = to.UID
		}
		if int(st.Gid) == from.GID {
			gid = to.GID
		}
		if uid == -1 && gid == -1 {
			return nil
		}
		n++
		return os.Lchown(path, uid, gid)
	})
	if err != nil {
		return nil, fmt.Errorf("owner of the files: %w", err)
	}
	steps = append(steps, fmt.Sprintf("%d files given to %s", n, p.To))
	// The logs follow; the WebP copies are made again.
	logs, _ := filepath.Glob(WWWRoot + "/" + p.From + "/data/logs/" + p.Domain + "-*.log*")
	for _, l := range logs {
		_ = os.Rename(l, WWWRoot+"/"+p.To+"/data/logs/"+filepath.Base(l))
	}
	if err := clearWebP(ctx, p.From, p.ID); err != nil {
		steps = append(steps, "WebP copies left: "+err.Error())
	}
	return map[string]any{"steps": steps}, nil
}
