package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"

	"golang.org/x/sys/unix"
	"sova/internal/fsop"
)

// The file watch looks for files that appeared or changed in owners' data
// since the last scan and could run code: PHP, scripts, programs, web server
// and PHP settings, and PHP hidden in images. Birth and change times come
// from the kernel: an owner can set a file's modification time, not these.

type FileScanParams struct {
	Owners      []FileScanOwner `json:"owners"`
	ExcludeExt  []string        `json:"exclude_ext"`  // not watched, lower case without the dot
	ExcludePath []string        `json:"exclude_path"` // a name anywhere ("cache"), or a path under data/ ("www/*/storage/framework")
}

type FileScanOwner struct {
	Name  string `json:"name"`
	Since int64  `json:"since"`           // unix seconds
	After string `json:"after,omitempty"` // resume: only paths after this one (walk order)
}

type FileHit struct {
	Path   string `json:"path"`   // under the owner's data/
	Kind   string `json:"kind"`   // php | binary | script | webconf | phpconf | php_in_image | autostart
	Change string `json:"change"` // new | modified
	Size   int64  `json:"size"`
	Time   int64  `json:"time"`
	// Official names the published package this very file is from.
	Official string `json:"official,omitempty"`
	// Own: the server's administrator told it is theirs (files.own).
	Own bool `json:"own,omitempty"`
}

type FileScanResult struct {
	Hits      []FileHit `json:"hits"`
	Truncated bool      `json:"truncated"`
	// Next: the walk stopped at a limit; the next scan resumes after this
	// path. Empty when the whole tree was walked.
	Next string `json:"next,omitempty"`
}

// pathCmp orders paths the way the walk visits them: by segments, each
// compared as a name.
func pathCmp(a, b string) int {
	as, bs := strings.Split(a, "/"), strings.Split(b, "/")
	for i := 0; i < len(as) && i < len(bs); i++ {
		if c := strings.Compare(as[i], bs[i]); c != 0 {
			return c
		}
	}
	return len(as) - len(bs)
}

const maxScanFiles = 300000
const maxHits = 2000

var phpExts = map[string]bool{"php": true, "phtml": true, "php3": true, "php4": true, "php5": true, "php7": true, "php8": true,
	"phps": true, "pht": true, "phar": true, "inc": true}
var scriptExts = map[string]bool{"cgi": true, "pl": true, "py": true, "sh": true, "bash": true, "rb": true, "jsp": true,
	"asp": true, "aspx": true, "so": true, "exe": true, "bin": true, "elf": true}
var imageExts = map[string]bool{"jpg": true, "jpeg": true, "png": true, "gif": true, "webp": true, "ico": true, "bmp": true, "avif": true}

func fileKind(name string) (kind string, dangerous bool) {
	lower := strings.ToLower(name)
	switch lower {
	case ".htaccess":
		return "webconf", true
	case ".user.ini", "php.ini":
		return "phpconf", true
	}
	ext := strings.TrimPrefix(filepath.Ext(lower), ".")
	switch {
	case phpExts[ext]:
		return "php", true
	case scriptExts[ext]:
		return "script", true
	}
	return "other", false
}

// startsItself: files of an owner's own folder that run something at sign-in
// or by themselves. No extension or content tells them apart.
func startsItself(rel string) bool {
	switch rel {
	case ".bashrc", ".bash_profile", ".bash_login", ".bash_logout", ".profile", ".zshrc", ".zshenv", ".zprofile", ".zlogin", ".pam_environment", ".forward", ".procmailrc":
		return true
	}
	for _, d := range []string{".config/systemd/", ".local/share/systemd/", ".config/autostart/", ".config/environment.d/", ".config/fish/"} {
		if strings.HasPrefix(rel, d) {
			return true
		}
	}
	return false
}

// silentPHP is a file that does nothing: the placeholder WordPress and others
// put into folders, "<?php // Silence is golden." One comment, no closing tag.
var silentPHP = regexp.MustCompile(`^<\?php\s*(?://[^\r\n?<]*)?\s*$`)

// sniff reads the start of a regular file. No component of the path may be
// a symlink (an owner could swap a folder for a link to /dev or another
// owner's files while the scan runs), and only a regular file is read.
func sniff(path string, n int) ([]byte, bool) {
	f := openPlain(path, 0)
	if f == nil {
		return nil, false
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return nil, false
	}
	b := make([]byte, n)
	m, _ := io.ReadFull(f, b)
	return b[:m], true
}

func pathExcluded(rel string, isDir bool, names map[string]bool, prefixes [][]string) bool {
	segs := strings.Split(rel, "/")
	for _, s := range segs {
		if names[s] {
			return true
		}
		for n := range names {
			if strings.ContainsAny(n, "*?[") {
				if ok, _ := filepath.Match(n, s); ok {
					return true
				}
			}
		}
	}
	for _, p := range prefixes {
		if len(segs) < len(p) {
			continue
		}
		match := true
		for i, ps := range p {
			if ok, _ := filepath.Match(ps, segs[i]); !ok {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

// beforeResume: the walk already covered rel in an earlier part. A folder
// counts only when it lies wholly before the resume point.
func beforeResume(rel, after string, dir bool) bool {
	if after == "" {
		return false
	}
	if dir {
		return !strings.HasPrefix(after, rel+"/") && pathCmp(rel, after) < 0
	}
	return pathCmp(rel, after) <= 0
}

func handleFileScan(ctx context.Context, params json.RawMessage) (any, error) {
	var p FileScanParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	skipExt := map[string]bool{}
	for _, e := range p.ExcludeExt {
		skipExt[strings.ToLower(strings.TrimPrefix(e, "."))] = true
	}
	names := map[string]bool{}
	var prefixes [][]string
	for _, x := range p.ExcludePath {
		x = strings.Trim(x, "/ ")
		if x == "" || strings.Contains(x, "..") {
			continue
		}
		if strings.Contains(x, "/") {
			prefixes = append(prefixes, strings.Split(x, "/"))
		} else {
			names[x] = true
		}
	}
	out := map[string]*FileScanResult{}
	for _, o := range p.Owners {
		if !ValidSysUser(o.Name) {
			return nil, errors.New("invalid owner")
		}
		_, _, home, err := ownerAccount(o.Name)
		if err != nil {
			continue
		}
		root := home + "/data"
		res := &FileScanResult{Hits: []FileHit{}}
		out[o.Name] = res
		seen := 0
		last := "" // the last file fully looked at
		err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil || path == root {
				return nil
			}
			rel := strings.TrimPrefix(path, root+"/")
			if d.IsDir() {
				if rel == fsop.TrashDir {
					return filepath.SkipDir // deleted in the file manager
				}
				// Resuming: skip folders wholly before the resume point.
				if beforeResume(rel, o.After, true) {
					return filepath.SkipDir
				}
				if pathExcluded(rel, true, names, prefixes) {
					return filepath.SkipDir
				}
				return nil
			}
			if beforeResume(rel, o.After, false) {
				return nil
			}
			if !d.Type().IsRegular() {
				return nil
			}
			if seen++; seen > maxScanFiles {
				res.Truncated, res.Next = true, last
				return filepath.SkipAll
			}
			defer func() { last = rel }()
			var st unix.Statx_t
			if unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_BTIME|unix.STATX_CTIME|unix.STATX_SIZE, &st) != nil {
				return nil
			}
			ctime := st.Ctime.Sec
			if ctime < o.Since {
				return nil // untouched since the last scan
			}
			change := "modified"
			born := st.Btime.Sec
			if st.Mask&unix.STATX_BTIME == 0 {
				born = ctime
			}
			if born >= o.Since {
				change = "new"
			}
			kind, dangerous := fileKind(d.Name())
			ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(d.Name())), ".")
			if pathExcluded(rel, false, names, prefixes) {
				return nil
			}
			// What the content shows counts even for excluded extensions.
			head, ok := sniff(path, 64<<10)
			if !ok {
				return nil // not a regular file reached without links: not this owner's
			}
			byContent := true
			switch {
			case bytes.HasPrefix(head, []byte("\x7fELF")):
				kind = "binary"
			case imageExts[ext] && (bytes.Contains(head, []byte("<?php")) || bytes.Contains(head, []byte("<?="))):
				kind = "php_in_image"
			case kind == "other" && bytes.HasPrefix(head, []byte("#!")):
				kind = "script"
			case kind == "other" && (bytes.Contains(head, []byte("<?php")) || bytes.Contains(head, []byte("<?="))):
				kind = "php"
			default:
				byContent = false
			}
			if st.Size < 200 && silentPHP.Match(head) {
				return nil
			}
			if kind == "other" && startsItself(rel) {
				kind, byContent = "autostart", true
			}
			dangerous = dangerous || byContent
			if skipExt[ext] && !byContent {
				return nil
			}
			// What cannot run is no news: data, checksums, settings and state
			// of programs come and go all the time.
			if !dangerous {
				return nil
			}
			res.Hits = append(res.Hits, FileHit{Path: rel, Kind: kind, Change: change, Size: int64(st.Size), Time: ctime, Own: isOwn(path, st.Ctime.Sec*1e9+int64(st.Ctime.Nsec))})
			if len(res.Hits) >= maxHits {
				res.Truncated, res.Next = true, rel
				return filepath.SkipAll
			}
			return nil
		})
		if err != nil {
			return nil, err // cancelled: a part of the tree is no result
		}
		if res.Truncated && res.Next == "" {
			res.Next = last
		}
		res.Hits = wpOfficial.markOfficial(ctx, root, res.Hits)
	}
	return out, nil
}
