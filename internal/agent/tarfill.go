package agent

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// A tar kept in restic as one stream. restic cuts a stream by what is in it,
// so that after something is put in, the cuts soon fall in the same places
// again and the rest is not stored anew. But 64 zero bytes always make a cut,
// and a tar has them in every header and after every file: the cuts then come
// at nearly equal distances, and one new file moved all that follow it. (Of
// 80 MB a new file of 1 MB stored 41.)
//
// tarFill puts other bytes where a tar has room that is never read: after the
// NUL that ends a name, in the unused end of a header, and between a file's
// end and the end of its last block. It stays an ordinary tar with the same
// files, and the same file always gets the same bytes.
//
// It expects GNU tar's own format and fails on anything it does not know,
// rather than pass on what it may have cut in the wrong place.
func tarFill(w io.Writer, r io.Reader) error {
	br, bw := bufio.NewReaderSize(r, 1<<20), bufio.NewWriterSize(w, 1<<20)
	var h [512]byte
	var zero [512]byte
	for {
		if _, err := io.ReadFull(br, h[:]); err != nil {
			return fmt.Errorf("the archive is cut: %w", err)
		}
		if h == zero { // the end, and what the record is filled up with
			_, _ = bw.Write(h[:])
			if _, err := io.Copy(bw, br); err != nil {
				return err
			}
			return bw.Flush()
		}
		if tarSum(&h) != tarOctal(h[148:156]) {
			return errors.New("the archive is damaged: a header's checksum is wrong")
		}
		size, err := tarSize(h[124:136])
		if err != nil {
			return err
		}
		if t := h[156]; t >= '1' && t <= '6' { // links, devices, folders: nothing follows
			size = 0
		} else if t == 'S' || t == 'M' || t == 'V' || t == 'D' {
			return fmt.Errorf("the archive has an entry of kind %q, which is not expected", t)
		}
		fillHeader(&h)
		_, _ = bw.Write(h[:])
		if size == 0 {
			continue
		}
		whole := size &^ 511
		if _, err := io.CopyN(bw, br, whole); err != nil {
			return fmt.Errorf("the archive is cut: %w", err)
		}
		if n := int(size - whole); n > 0 {
			if _, err := io.ReadFull(br, h[:]); err != nil {
				return fmt.Errorf("the archive is cut: %w", err)
			}
			tarNoise(h[n:], h[:n])
			if _, err := bw.Write(h[:]); err != nil {
				return err
			}
		}
	}
}

func fillHeader(h *[512]byte) {
	key := *h
	any := false
	for _, f := range [][2]int{{0, 100}, {157, 257}, {265, 297}, {297, 329}} { // name, link, owner, group
		b := h[f[0]:f[1]]
		if i := bytes.IndexByte(b, 0); i >= 0 && i+1 < len(b) && len(bytes.Trim(b[i:], "\x00")) == 0 {
			tarNoise(b[i+1:], append(key[:], byte(f[0])))
			any = true
		}
	}
	// From 345 on it is another field in every kind of tar, and empty in most
	// entries. The start stays empty, which tells readers there is nothing.
	if len(bytes.Trim(h[345:], "\x00")) == 0 {
		tarNoise(h[386:482], append(key[:], 'e'))
		tarNoise(h[495:], append(key[:], 'z'))
		any = true
	}
	if any {
		copy(h[148:156], fmt.Sprintf("%06o\x00 ", tarSum(h)))
	}
}

// tarNoise fills b with bytes that depend on key alone: none is zero, and all
// are below 128, where old programs sum them up the same way.
func tarNoise(b, key []byte) {
	s := sha256.Sum256(key)
	for i := range b {
		if i > 0 && i%len(s) == 0 {
			s = sha256.Sum256(s[:])
		}
		b[i] = s[i%len(s)]%127 + 1
	}
}

func tarSum(h *[512]byte) int64 {
	n := int64(0)
	for i, c := range h {
		if i >= 148 && i < 156 {
			c = ' '
		}
		n += int64(c)
	}
	return n
}

func tarOctal(b []byte) int64 {
	n, err := strconv.ParseInt(strings.Trim(string(b), " \x00"), 8, 64)
	if err != nil {
		return -1
	}
	return n
}

func tarSize(b []byte) (int64, error) {
	n := int64(0)
	if b[0] == 0x80 { // a size octal digits have no room for
		for _, c := range b[1:] {
			if n > 1<<54 {
				return 0, errors.New("the archive is damaged: an impossible size")
			}
			n = n<<8 | int64(c)
		}
		return n, nil
	}
	if len(bytes.Trim(b, " \x00")) == 0 {
		return 0, nil
	}
	if n = tarOctal(b); n < 0 {
		return 0, errors.New("the archive is damaged: an impossible size")
	}
	return n, nil
}
