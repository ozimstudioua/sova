// Package fsop performs one file manager operation. It runs in a short-lived
// child process ("sova fsop") started by the agent with the site owner's
// uid/gid, and opens every path through an os.Root at the owner's data
// directory: a path can never leave it, symlinks included.
package fsop

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Op is one request. Paths are relative to the root, "/"-separated.
type Op struct {
	Op        string   `json:"op"`
	Path      string   `json:"path,omitempty"`
	Paths     []string `json:"paths,omitempty"`
	To        string   `json:"to,omitempty"`
	Mode      string   `json:"mode,omitempty"` // octal, for chmod and new files
	Recursive bool     `json:"recursive,omitempty"`
	Overwrite bool     `json:"overwrite,omitempty"`
	Dirs      bool     `json:"dirs,omitempty"` // write: make the folders of its path
	// Forever: delete without the trash. Read by the panel, not here.
	Forever bool `json:"forever,omitempty"`
	// Size of an upload: a stream that ends short of it (the sender broke
	// off) leaves the old file as it was.
	Size *int64 `json:"size,omitempty"`
	// Set by the panel for multi-file operations. Zero means no plan.
	MaxBytes int64 `json:"max_bytes,omitempty"`
	// Text to look for (grep).
	Text string `json:"text,omitempty"`
}

type Entry struct {
	Name    string `json:"name"`
	Type    string `json:"type"` // dir | file | link | other
	Size    int64  `json:"size"`
	Mode    string `json:"mode"`
	ModTime int64  `json:"mtime"`
	Target  string `json:"target,omitempty"`
}

const (
	MaxEdit    = 2 << 20  // text editor limit
	MaxExtract = 20 << 30 // total bytes an archive may unpack to
	MaxEntries = 200_000  // files an archive may hold
	maxUpload  = 10 << 30
)

var ErrExists = errors.New("already exists")

// Clean turns a user path into a root-relative one ("." for the root).
func Clean(p string) (string, error) {
	if strings.ContainsRune(p, 0) {
		return "", errors.New("invalid path")
	}
	c := path.Clean("/" + p)
	if c == "/" {
		return ".", nil
	}
	return c[1:], nil
}

// Run executes op against root, reading data from in and writing results to out.
func Run(root *os.Root, op Op, in io.Reader, out io.Writer) error {
	p, err := Clean(op.Path)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(out)
	switch op.Op {
	case "list":
		return list(root, p, enc)
	case "stat":
		st, err := root.Lstat(p)
		if err != nil {
			return err
		}
		return enc.Encode(entry(root, p, st))
	case "read":
		return readText(root, p, enc)
	case "write":
		return write(root, p, in, op, MaxEdit+1)
	case "upload":
		limit := int64(maxUpload)
		if op.Size != nil {
			if *op.Size < 0 || *op.Size > limit {
				return errors.New("file too large")
			}
			limit = *op.Size
		}
		return write(root, p, in, op, limit)
	case "download":
		f, err := root.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
			return errors.New("not a regular file")
		}
		_, err = io.Copy(out, f)
		return err
	case "mkdir":
		return root.Mkdir(p, 0o755)
	case "rename":
		to, err := Clean(op.To)
		if err != nil || p == "." || to == "." {
			return errors.New("invalid path")
		}
		if _, err := root.Lstat(to); err == nil {
			return ErrExists
		}
		return root.Rename(p, to)
	case "copy":
		to, err := Clean(op.To)
		if err != nil || p == "." || to == "." {
			return errors.New("invalid path")
		}
		if to == p || strings.HasPrefix(to+"/", p+"/") {
			return errors.New("cannot copy a folder into itself")
		}
		if _, err := root.Lstat(to); err == nil {
			return ErrExists
		}
		return copyTree(root, p, to, planLimit(op.MaxBytes))
	case "delete":
		list := make([]string, 0, len(op.Paths))
		for _, x := range op.Paths {
			c, err := Clean(x)
			if err != nil || c == "." {
				return errors.New("invalid path")
			}
			list = append(list, c)
		}
		for _, c := range list {
			if err := root.RemoveAll(c); err != nil {
				return err
			}
		}
		return nil
	case "trash":
		return trash(root, op.To, op.Paths)
	case "untrash":
		return untrash(root, op.To, op.Paths)
	case "chmod":
		mode, err := parseMode(op.Mode)
		if err != nil {
			return err
		}
		for _, x := range op.Paths {
			c, err := Clean(x)
			if err != nil {
				return err
			}
			if err := chmod(root, c, mode, op.Recursive); err != nil {
				return err
			}
		}
		return nil
	case "extract":
		dest, err := Clean(op.To)
		if err != nil {
			return err
		}
		skipped, err := extract(root, p, dest, planLimit(op.MaxBytes))
		if err != nil {
			return err
		}
		return enc.Encode(map[string]int{"skipped": skipped})
	case "compress":
		to, err := Clean(op.To)
		if err != nil || to == "." {
			return errors.New("invalid path")
		}
		return compress(root, op.Paths, to, planLimit(op.MaxBytes))
	case "usage":
		return usage(root, p, enc)
	case "grep":
		return grep(root, p, op.Text, enc)
	case "du":
		var n int64
		err := fs.WalkDir(root.FS(), p, func(_ string, d fs.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() {
				if i, e := d.Info(); e == nil {
					n += i.Size()
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		return enc.Encode(map[string]int64{"size": n})
	}
	return fmt.Errorf("unknown operation %q", op.Op)
}

func typeOf(m fs.FileMode) string {
	switch {
	case m.IsDir():
		return "dir"
	case m.IsRegular():
		return "file"
	case m&fs.ModeSymlink != 0:
		return "link"
	}
	return "other"
}

func entry(root *os.Root, p string, st fs.FileInfo) Entry {
	e := Entry{Name: st.Name(), Type: typeOf(st.Mode()), Size: st.Size(), Mode: fmt.Sprintf("%04o", st.Mode().Perm()), ModTime: st.ModTime().Unix()}
	if e.Type == "link" {
		e.Target, _ = root.Readlink(p)
		// A link to a directory inside the root behaves as one.
		if t, err := root.Stat(p); err == nil && t.IsDir() {
			e.Type = "dir"
		}
	}
	if e.Type == "dir" {
		e.Size = 0
	}
	return e
}

// MaxList is the most entries a listing shows.
const MaxList = 20000

func list(root *os.Root, p string, enc *json.Encoder) error {
	f, err := root.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	// A folder of millions of files is listed in part: the listing passes
	// through the root agent's memory.
	names, err := f.Readdirnames(MaxList)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	out := make([]Entry, 0, len(names))
	for _, n := range names {
		cp := path.Join(p, n)
		if cp == TrashDir {
			continue // the panel's trash page shows it
		}
		st, err := root.Lstat(cp)
		if err != nil {
			continue
		}
		out = append(out, entry(root, cp, st))
	}
	sort.Slice(out, func(i, j int) bool {
		if (out[i].Type == "dir") != (out[j].Type == "dir") {
			return out[i].Type == "dir"
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return enc.Encode(out)
}

func readText(root *os.Root, p string, enc *json.Encoder) error {
	f, err := root.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return errors.New("not a regular file")
	}
	if st.Size() > MaxEdit {
		return errors.New("file too large to edit")
	}
	b, err := io.ReadAll(io.LimitReader(f, MaxEdit+1))
	if err != nil {
		return err
	}
	if !utf8.Valid(b) || strings.ContainsRune(string(b), 0) {
		return errors.New("binary file")
	}
	return enc.Encode(map[string]any{"content": string(b), "mtime": st.ModTime().Unix(), "mode": fmt.Sprintf("%04o", st.Mode().Perm())})
}

// write replaces a file atomically: a temporary file in the same directory,
// renamed over the target, keeping the old file's mode.
func write(root *os.Root, p string, in io.Reader, op Op, limit int64) error {
	if p == "." {
		return errors.New("invalid path")
	}
	mode := fs.FileMode(0o644)
	if st, err := root.Lstat(p); err == nil {
		if !op.Overwrite {
			return ErrExists
		}
		if !st.Mode().IsRegular() {
			return errors.New("not a regular file")
		}
		mode = st.Mode().Perm()
	}
	if op.Mode != "" {
		m, err := parseMode(op.Mode)
		if err != nil {
			return err
		}
		mode = m
	}
	if op.Dirs {
		if err := root.MkdirAll(path.Dir(p), 0o755); err != nil {
			return err
		}
	}
	tmp := path.Join(path.Dir(p), fmt.Sprintf(".sova-%d-%d.tmp", os.Getpid(), time.Now().UnixNano()))
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	n, err := io.Copy(&spaceWriter{file: f, left: planLimit(op.MaxBytes)}, io.LimitReader(in, limit+1))
	if err == nil && n > limit {
		err = errors.New("file too large")
	}
	if err == nil && op.Size != nil && n != *op.Size {
		err = fmt.Errorf("the upload broke off: got %d of %d bytes", n, *op.Size)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = root.Chmod(tmp, mode)
	}
	if err == nil {
		err = root.Rename(tmp, p)
	}
	if err != nil {
		_ = root.Remove(tmp)
	}
	return err
}

func parseMode(s string) (fs.FileMode, error) {
	m, err := strconv.ParseUint(s, 8, 9)
	if err != nil || len(s) > 4 {
		return 0, errors.New("invalid mode")
	}
	return fs.FileMode(m), nil
}

func chmod(root *os.Root, p string, mode fs.FileMode, recursive bool) error {
	st, err := root.Lstat(p)
	if err != nil {
		return err
	}
	if st.Mode()&fs.ModeSymlink != 0 {
		return nil
	}
	if !recursive || !st.IsDir() {
		return root.Chmod(p, mode)
	}
	// Recursive: directories keep their execute bits so they stay enterable.
	return fs.WalkDir(root.FS(), p, func(x string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			return nil
		case d.IsDir():
			return root.Chmod(x, mode|((mode&0o444)>>2))
		default:
			return root.Chmod(x, mode)
		}
	})
}

func copyFile(root *os.Root, from, to string, mode fs.FileMode, left *int64) error {
	src, err := root.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := root.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode.Perm())
	if err != nil {
		return err
	}
	_, err = io.Copy(&spaceWriter{file: dst, left: left}, src)
	if cerr := dst.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = root.Remove(to)
	}
	return err
}

func copyTree(root *os.Root, from, to string, left *int64) error {
	st, err := root.Lstat(from)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		if st.Mode()&fs.ModeSymlink != 0 {
			t, err := root.Readlink(from)
			if err != nil {
				return err
			}
			return root.Symlink(t, to)
		}
		return copyFile(root, from, to, st.Mode(), left)
	}
	return fs.WalkDir(root.FS(), from, func(x string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := strings.TrimPrefix(strings.TrimPrefix(x, from), "/")
		target := path.Join(to, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return root.Mkdir(target, info.Mode().Perm()|0o700)
		case d.Type()&fs.ModeSymlink != 0:
			t, err := root.Readlink(x)
			if err != nil {
				return err
			}
			return root.Symlink(t, target)
		case d.Type().IsRegular():
			return copyFile(root, x, target, info.Mode(), left)
		}
		return nil
	})
}

// ---------------------------------------------------------------- archives

// safeName maps an archive member to a root-relative path inside dest.
func safeName(dest, name string) (string, error) {
	name = strings.ReplaceAll(name, `\`, "/")
	c := path.Clean("/" + name)
	if c == "/" || strings.Contains(name, "\x00") {
		return "", errors.New("bad name")
	}
	if dest == "." {
		return c[1:], nil
	}
	return dest + c, nil
}

type budget struct {
	bytes, files int64
	left         *int64
}

func (b *budget) take(n int64) error {
	b.files++
	b.bytes += n
	if b.files > MaxEntries || b.bytes > MaxExtract {
		return errors.New("archive too large")
	}
	return nil
}

func writeMember(root *os.Root, target string, r io.Reader, mode fs.FileMode, b *budget) error {
	if err := root.MkdirAll(path.Dir(target), 0o755); err != nil {
		return err
	}
	tmp := path.Join(path.Dir(target), fmt.Sprintf(".sova-%d-%d.tmp", os.Getpid(), time.Now().UnixNano()))
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode.Perm()&0o777|0o600)
	if err != nil {
		return err
	}
	n, err := io.Copy(&spaceWriter{file: f, left: b.left}, io.LimitReader(r, MaxExtract-b.bytes+1))
	b.bytes += n
	if b.bytes > MaxExtract && err == nil {
		err = errors.New("archive too large")
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = root.Rename(tmp, target)
	}
	if err != nil {
		_ = root.Remove(tmp)
	}
	return err
}

// extract unpacks regular files and folders. Links, devices and other
// special members are never created from an archive; their count is
// returned so the user knows the result is not the whole archive.
func extract(root *os.Root, archive, dest string, left *int64) (skipped int, err error) {
	if err := root.MkdirAll(dest, 0o755); err != nil {
		return 0, err
	}
	lower := strings.ToLower(archive)
	b := &budget{left: left}
	if strings.HasSuffix(lower, ".zip") {
		f, err := root.Open(archive)
		if err != nil {
			return skipped, err
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			return skipped, err
		}
		zr, err := zip.NewReader(f, st.Size())
		if err != nil {
			return skipped, err
		}
		for _, m := range zr.File {
			target, err := safeName(dest, m.Name)
			if err != nil {
				skipped++ // a path that would leave the folder
				continue
			}
			if err := b.take(0); err != nil {
				return skipped, err
			}
			if m.FileInfo().IsDir() {
				if err := root.MkdirAll(target, 0o755); err != nil {
					return skipped, err
				}
				continue
			}
			if !m.Mode().IsRegular() {
				skipped++ // no symlinks or devices from archives
				continue
			}
			rc, err := m.Open()
			if err != nil {
				return skipped, err
			}
			err = writeMember(root, target, rc, m.Mode(), b)
			rc.Close()
			if err != nil {
				return skipped, err
			}
		}
		return skipped, nil
	}
	f, err := root.Open(archive)
	if err != nil {
		return skipped, err
	}
	defer f.Close()
	var r io.Reader = f
	switch {
	case strings.HasSuffix(lower, ".tar.gz"), strings.HasSuffix(lower, ".tgz"):
		gz, err := gzip.NewReader(f)
		if err != nil {
			return skipped, err
		}
		defer gz.Close()
		r = gz
	case strings.HasSuffix(lower, ".tar"):
	case strings.HasSuffix(lower, ".gz"):
		gz, err := gzip.NewReader(f)
		if err != nil {
			return skipped, err
		}
		defer gz.Close()
		target, err := safeName(dest, strings.TrimSuffix(path.Base(archive), path.Ext(archive)))
		if err != nil {
			return skipped, err
		}
		return 0, writeMember(root, target, gz, 0o644, b)
	default:
		return 0, errors.New("unsupported archive: zip, tar, tar.gz and gz are supported")
	}
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return skipped, nil
		}
		if err != nil {
			return skipped, err
		}
		target, err := safeName(dest, h.Name)
		if err != nil {
			skipped++ // a path that would leave the folder
			continue
		}
		if err := b.take(0); err != nil {
			return skipped, err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(target, 0o755); err != nil {
				return skipped, err
			}
		case tar.TypeReg:
			if err := writeMember(root, target, tr, fs.FileMode(h.Mode), b); err != nil {
				return skipped, err
			}
		case tar.TypeXGlobalHeader:
		default:
			skipped++ // links, devices, fifos
		}
	}
}

func compress(root *os.Root, paths []string, to string, left *int64) error {
	if !strings.HasSuffix(strings.ToLower(to), ".zip") {
		to += ".zip"
	}
	if _, err := root.Lstat(to); err == nil {
		return ErrExists
	}
	f, err := root.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	zw := zip.NewWriter(&spaceWriter{file: f, left: left})
	addFile := func(x, name string, info fs.FileInfo) error {
		h, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}
		h.Name = name
		h.Method = zip.Deflate
		w, err := zw.CreateHeader(h)
		if err != nil {
			return err
		}
		src, err := root.Open(x)
		if err != nil {
			return err
		}
		defer src.Close()
		_, err = io.Copy(w, src)
		return err
	}
	for _, raw := range paths {
		p, err := Clean(raw)
		if err != nil || p == "." {
			err = errors.New("invalid path")
			zw.Close()
			f.Close()
			_ = root.Remove(to)
			return err
		}
		base := path.Dir(p)
		err = fs.WalkDir(root.FS(), p, func(x string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if x == to {
				return nil
			}
			name := strings.TrimPrefix(x, base+"/")
			if base == "." {
				name = x
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			if d.IsDir() {
				_, err := zw.Create(name + "/")
				return err
			}
			if !d.Type().IsRegular() {
				return nil
			}
			return addFile(x, name, info)
		})
		if err != nil {
			zw.Close()
			f.Close()
			_ = root.Remove(to)
			return err
		}
	}
	if err := zw.Close(); err != nil {
		f.Close()
		_ = root.Remove(to)
		return err
	}
	return f.Close()
}

// Main is "sova fsop BASE OPJSON": run as the owner by the agent.
func Main(args []string) int {
	if len(args) != 2 || os.Geteuid() == 0 {
		fmt.Fprintln(os.Stderr, "fsop: must run as a site owner")
		return 2
	}
	var op Op
	if err := json.Unmarshal([]byte(args[1]), &op); err != nil {
		fmt.Fprintln(os.Stderr, "fsop: bad operation")
		return 2
	}
	root, err := os.OpenRoot(args[0])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer root.Close()
	if err := Run(root, op, os.Stdin, os.Stdout); err != nil {
		msg := err.Error()
		var pe *fs.PathError
		if errors.As(err, &pe) {
			msg = pe.Err.Error() // hide the absolute base path
		}
		fmt.Fprintln(os.Stderr, msg)
		return 1
	}
	return 0
}
