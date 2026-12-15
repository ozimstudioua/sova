package agent

import (
	"encoding/binary"
	"errors"
	"io"
	"time"
)

// A stream whose length nobody knows beforehand goes in frames: a length of
// four bytes, then so many bytes; a length of zero ends it. One that stops
// without that end was cut off, and must not pass for a whole file.

const frameMax = 256 << 10

// frameIdle: how long the other side may take over one frame.
const frameIdle = 15 * time.Minute

type frameWriter struct{ w io.Writer }

func (f frameWriter) frame(b []byte) error {
	if c, ok := f.w.(interface{ SetDeadline(time.Time) error }); ok {
		_ = c.SetDeadline(time.Now().Add(frameIdle))
	}
	head := binary.BigEndian.AppendUint32(make([]byte, 0, 4+len(b)), uint32(len(b)))
	_, err := f.w.Write(append(head, b...))
	return err
}

func (f frameWriter) Write(b []byte) (int, error) {
	n := 0
	for len(b) > 0 {
		k := min(len(b), frameMax)
		if err := f.frame(b[:k]); err != nil {
			return n, err
		}
		n, b = n+k, b[k:]
	}
	return n, nil
}

// Close says that everything was sent.
func (f frameWriter) Close() error { return f.frame(nil) }

// ErrCutStream: the agent stopped before the end.
var ErrCutStream = errors.New("the stream was cut off")

// FrameReader gives back what a frameWriter was given.
type FrameReader struct {
	R    io.Reader
	left uint32
	end  bool
}

func (f *FrameReader) Read(b []byte) (int, error) {
	if f.end {
		return 0, io.EOF
	}
	if len(b) == 0 {
		return 0, nil
	}
	if f.left == 0 {
		var head [4]byte
		if _, err := io.ReadFull(f.R, head[:]); err != nil {
			return 0, ErrCutStream
		}
		f.left = binary.BigEndian.Uint32(head[:])
		if f.left == 0 {
			f.end = true
			return 0, io.EOF
		}
		if f.left > frameMax {
			return 0, ErrCutStream
		}
	}
	n, err := f.R.Read(b[:min(len(b), int(f.left))])
	f.left -= uint32(n)
	if err != nil && (n == 0 || err != io.EOF) {
		return n, ErrCutStream
	}
	return n, nil
}
