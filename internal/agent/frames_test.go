package agent

import (
	"bytes"
	"errors"
	"io"
	"testing"
	"testing/iotest"
)

func TestFrames(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789"), 70_000)
	var b bytes.Buffer
	w := frameWriter{&b}
	_, _ = w.Write(data[:5])
	_, _ = w.Write(data[5:])
	cut := b.Len()
	_ = w.Close()
	got, err := io.ReadAll(&FrameReader{R: iotest.HalfReader(bytes.NewReader(b.Bytes()))})
	if err != nil || !bytes.Equal(got, data) {
		t.Fatal(len(got), err)
	}
	for _, n := range []int{0, 2, 7, 100, cut - 1, cut, cut + 3} {
		if _, err := io.ReadAll(&FrameReader{R: bytes.NewReader(b.Bytes()[:n])}); !errors.Is(err, ErrCutStream) {
			t.Errorf("cut at %d: %v", n, err)
		}
	}
}
