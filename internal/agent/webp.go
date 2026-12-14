package agent

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// WebP copies of a site's images live beside the site, in data/webp/ID, with
// the same paths. Nginx gives a copy to browsers that take WebP; the site's
// own files and addresses stay as they are.

//go:embed templates/webp.sh
var webpScript string

//go:embed templates/webp-list.sh
var webpListScript string

var webpMu sync.Mutex // one site at a time: it is heavy work

type WebPParams struct {
	ID      int64  `json:"id"`
	User    string `json:"user"`
	DocRoot string `json:"doc_root"`
	Remove  bool   `json:"remove"`
}

type WebPResult struct {
	Missing bool  `json:"missing"` // cwebp is not installed
	Files   int   `json:"files"`
	Saved   int64 `json:"saved"`
	Waiting int   `json:"waiting"` // left for the next run
}

func webpDir(owner string, id int64) string {
	return fmt.Sprintf("%s/%s/data/webp/%d", WWWRoot, owner, id)
}

// WebPDir is where the copies of this site's images are, under data/.
func (s *SiteSpec) WebPDir() string { return fmt.Sprintf("webp/%d", s.ID) }

// WebP reports whether nginx looks for the copies.
func (s SiteSpec) WebP() bool {
	return s.Enabled && s.SpeedWebP && (s.Mode == "static" || s.Mode == "php_fpm" || s.Mode == "apache")
}

func webpOwner(name string) (*sysUser, error) {
	u, err := user.Lookup(name)
	if err != nil {
		return nil, err
	}
	if !ownerHome(name, u.HomeDir) {
		return nil, errors.New("not a site owner")
	}
	su := &sysUser{Name: name}
	su.UID, _ = strconv.Atoi(u.Uid)
	su.GID, _ = strconv.Atoi(u.Gid)
	return su, nil
}

func clearWebP(ctx context.Context, owner string, id int64) error {
	if _, err := os.Lstat(webpDir(owner, id)); err != nil {
		return nil
	}
	su, err := webpOwner(owner)
	if err != nil {
		return err
	}
	if out, err := asUser(ctx, su, nil, "rm", "-rf", "--", webpDir(owner, id)); err != nil {
		return errors.New(strings.TrimSpace(string(out)))
	}
	return nil
}

func handleWebP(ctx context.Context, raw json.RawMessage) (any, error) {
	var p WebPParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if p.ID <= 0 || !ValidSysUser(p.User) || !ValidDocRoot(p.DocRoot) {
		return nil, errors.New("invalid site")
	}
	webpMu.Lock()
	defer webpMu.Unlock()
	if p.Remove {
		return WebPResult{}, clearWebP(ctx, p.User, p.ID)
	}
	if _, err := exec.LookPath("cwebp"); err != nil {
		return WebPResult{Missing: true}, nil
	}
	su, err := webpOwner(p.User)
	if err != nil {
		return nil, err
	}
	dir := webpDir(p.User, p.ID)
	// data/ belongs to root, so nobody can put a link in the first one's place.
	if err := ensureRealDir(WWWRoot+"/"+p.User+"/data/webp", su.UID, su.GID, 0o750); err != nil {
		return nil, err
	}
	if out, err := asUser(ctx, su, nil, "mkdir", "-p", "-m", "0750", "--", dir); err != nil {
		return nil, errors.New(strings.TrimSpace(string(out)))
	}
	site := SiteSpec{User: p.User, DocRoot: p.DocRoot}
	out, err := asUserFor(ctx, 40*time.Minute, su, []byte(webpScript), "bash", "-s", "--", site.DocRootPath(), dir)
	text := strings.TrimSpace(string(out))
	if err != nil {
		return nil, fmt.Errorf("WebP: %v: %s", err, text)
	}
	var r WebPResult
	if _, err := fmt.Sscan(text[strings.LastIndexByte(text, '\n')+1:], &r.Files, &r.Saved, &r.Waiting); err != nil {
		return nil, fmt.Errorf("WebP: %s", text)
	}
	return r, nil
}

// WebPCopy is one image that has a lighter copy.
type WebPCopy struct {
	Path string `json:"path"` // under the site's folder: its address on the site
	Was  int64  `json:"was"`
	Now  int64  `json:"now"`
	At   int64  `json:"at"`
}

const webpListMax = 300

func parseWebPList(out string) []WebPCopy {
	list := []WebPCopy{}
	for _, rec := range strings.Split(out, "\x00") {
		f := strings.SplitN(rec, " ", 4)
		if len(f) != 4 || f[3] == "" || !utf8.ValidString(f[3]) {
			continue
		}
		var c WebPCopy
		var e1, e2, e3 error
		c.At, e1 = strconv.ParseInt(f[0], 10, 64)
		c.Now, e2 = strconv.ParseInt(f[1], 10, 64)
		c.Was, e3 = strconv.ParseInt(f[2], 10, 64)
		if e1 != nil || e2 != nil || e3 != nil {
			continue
		}
		c.Path = f[3]
		list = append(list, c)
	}
	return list
}

// handleWebPList names the newest copies. It does not wait for a round that
// is being made.
func handleWebPList(ctx context.Context, raw json.RawMessage) (any, error) {
	var p WebPParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if p.ID <= 0 || !ValidSysUser(p.User) || !ValidDocRoot(p.DocRoot) {
		return nil, errors.New("invalid site")
	}
	su, err := webpOwner(p.User)
	if err != nil {
		return nil, err
	}
	site := SiteSpec{User: p.User, DocRoot: p.DocRoot}
	out, err := asUser(ctx, su, []byte(webpListScript), "bash", "-s", "--", site.DocRootPath(), webpDir(p.User, p.ID), strconv.Itoa(webpListMax))
	if err != nil {
		return nil, fmt.Errorf("WebP: %v", err)
	}
	return parseWebPList(string(out)), nil
}
