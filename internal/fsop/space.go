package fsop

import (
	"errors"
	"os"
	"syscall"
)

// A single limit follows every output file of an operation. Check space
// on the open file, including when its destination is a separate mount.
var ErrPlan = errors.New("disk quota exceeded")

type spaceWriter struct {
	file    *os.File
	left    *int64 // zero initially means no plan; nil for an unlimited writer
	checked int64
}

func planLimit(n int64) *int64 {
	if n == 0 {
		return nil
	}
	return &n
}

func (w *spaceWriter) Write(p []byte) (int, error) {
	n := int64(len(p))
	if w.left != nil && n > *w.left {
		return 0, ErrPlan
	}
	if n > w.checked {
		var st syscall.Statfs_t
		if err := syscall.Fstatfs(int(w.file.Fd()), &st); err != nil {
			return 0, err
		}
		const reserve = 512 << 20
		free := int64(st.Bavail) * int64(st.Bsize)
		if free < n+reserve {
			return 0, syscall.ENOSPC
		}
		w.checked = min(free-reserve, 4<<20)
	}
	count, err := w.file.Write(p)
	if w.left != nil {
		*w.left -= int64(count)
	}
	w.checked -= int64(count)
	return count, err
}
