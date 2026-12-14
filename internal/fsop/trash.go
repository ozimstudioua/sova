package fsop

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strconv"
	"syscall"
)

// TrashDir, under the root, keeps what was deleted until it goes for good or
// is put back. Each deletion has a folder of its own there, named by a token
// the panel gives, with the n-th path's entry in the folder n.
const TrashDir = ".trash"

// ErrOtherDisk: the path is on a filesystem of its own, where moving it to
// the trash would mean copying it.
var ErrOtherDisk = errors.New("on another disk: cannot be moved to the trash")

var tokenRe = regexp.MustCompile(`^[0-9a-f]{8,64}$`)

// InTrash tells whether a clean path is the trash or inside it.
func InTrash(p string) bool {
	return p == TrashDir || len(p) > len(TrashDir) && p[:len(TrashDir)+1] == TrashDir+"/"
}

type move struct{ from, to string }

// moveAll renames every pair, or, when one fails, none.
func moveAll(root *os.Root, list []move) error {
	for i, m := range list {
		err := root.MkdirAll(path.Dir(m.to), 0o755)
		if err == nil {
			if _, lerr := root.Lstat(m.to); lerr == nil {
				err = ErrExists
			} else if !errors.Is(lerr, fs.ErrNotExist) {
				err = lerr
			}
		}
		if err == nil {
			err = root.Rename(m.from, m.to)
		}
		if err == nil {
			continue
		}
		for i--; i >= 0; i-- {
			_ = root.Rename(list[i].to, list[i].from)
		}
		if errors.Is(err, syscall.EXDEV) {
			return ErrOtherDisk
		}
		return err
	}
	return nil
}

func trashMoves(token string, paths []string, back bool) ([]move, error) {
	if !tokenRe.MatchString(token) || len(paths) == 0 {
		return nil, errors.New("invalid path")
	}
	var list []move
	for i, x := range paths {
		p, err := Clean(x)
		if err != nil || p == "." || InTrash(p) {
			return nil, errors.New("invalid path")
		}
		m := move{p, path.Join(TrashDir, token, strconv.Itoa(i), path.Base(p))}
		if back {
			m.from, m.to = m.to, m.from
		}
		list = append(list, m)
	}
	return list, nil
}

func trash(root *os.Root, token string, paths []string) error {
	list, err := trashMoves(token, paths, false)
	if err != nil {
		return err
	}
	if err := root.Mkdir(TrashDir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	if err := moveAll(root, list); err != nil {
		// Only the empty folders made for it: anything that could not be
		// moved back stays to be found.
		for i := range list {
			_ = root.Remove(path.Dir(list[i].to))
		}
		_ = root.Remove(path.Join(TrashDir, token))
		return err
	}
	return nil
}

// hollow tells whether p is a folder without a single file in it.
func hollow(root *os.Root, p string) bool {
	st, err := root.Lstat(p)
	if err != nil || !st.IsDir() {
		return false
	}
	list, err := fs.ReadDir(root.FS(), p)
	if err != nil {
		return false
	}
	for _, e := range list {
		if !hollow(root, path.Join(p, e.Name())) {
			return false
		}
	}
	return true
}

// dropHollow removes such a folder, one by one from the inside: a file that
// has just appeared there keeps its folder.
func dropHollow(root *os.Root, p string) {
	if st, err := root.Lstat(p); err != nil || !st.IsDir() {
		return
	}
	list, _ := fs.ReadDir(root.FS(), p)
	for _, e := range list {
		if e.IsDir() {
			dropHollow(root, path.Join(p, e.Name()))
		}
	}
	if st, err := root.Lstat(p); err == nil && st.IsDir() {
		_ = root.Remove(p)
	}
}

func untrash(root *os.Root, token string, paths []string) error {
	list, err := trashMoves(token, paths, true)
	if err != nil {
		return err
	}
	// Folders with nothing in them, such as a site's that the panel made
	// anew, give way. Only when all of it can go back.
	for _, m := range list {
		if _, err := root.Lstat(m.to); err == nil && !hollow(root, m.to) {
			return ErrExists
		}
	}
	for _, m := range list {
		dropHollow(root, m.to)
	}
	if err := moveAll(root, list); err != nil {
		return err
	}
	return root.RemoveAll(path.Join(TrashDir, token))
}
