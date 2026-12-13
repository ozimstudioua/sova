package agent

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"strconv"
	"syscall"
)

// Read newest logs first, including SOVA's weekly delaycompress archives.
// Bound both compressed expansion and the amount sent over the agent socket.
func reportLogs(ctx context.Context, file string, history bool) (any, error) {
	const limit = 4 << 20
	var samples [][]byte
	remaining := limit
	partial := false
	for i := 0; i <= 8; i++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if i > 0 && !history {
			break
		}
		name := file
		if i > 0 {
			name += "." + strconv.Itoa(i)
		}
		f, err := os.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		compressed := false
		if i > 0 && errors.Is(err, os.ErrNotExist) {
			f, err = os.OpenFile(name+".gz", os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
			compressed = true
		}
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		st, err := f.Stat()
		if err != nil || !st.Mode().IsRegular() {
			f.Close()
			return nil, errors.New("invalid site log")
		}
		if remaining == 0 {
			f.Close()
			partial = true
			break
		}
		var b []byte
		if compressed {
			reader, e := gzip.NewReader(bufio.NewReader(f))
			if e != nil {
				f.Close()
				partial = true
				continue
			}
			b, err = io.ReadAll(io.LimitReader(reader, 16<<20))
			reader.Close()
			if len(b) == 16<<20 {
				partial = true
			}
		} else {
			start := max(int64(0), st.Size()-int64(remaining)-1)
			b, err = io.ReadAll(io.NewSectionReader(f, start, st.Size()-start))
		}
		f.Close()
		if err != nil {
			partial = true
			continue
		}
		if len(b) > remaining {
			partial = true
			b = b[len(b)-remaining:]
			if pos := bytes.IndexByte(b, '\n'); pos >= 0 {
				b = b[pos+1:]
			} else {
				b = nil
			}
		}
		remaining -= len(b)
		samples = append(samples, b)
		if !history {
			break
		}
	}
	var lines []string
	for i := len(samples) - 1; i >= 0; i-- {
		scanner := bufio.NewScanner(bytes.NewReader(samples[i]))
		for scanner.Scan() {
			lines = append(lines, scanner.Text())
			if len(lines) >= 80000 {
				partial = true
				lines = lines[len(lines)-40000:]
			}
		}
		if scanner.Err() != nil {
			partial = true
		}
	}
	if len(lines) > 40000 {
		lines = lines[len(lines)-40000:]
		partial = true
	}
	return map[string]any{"lines": lines, "truncated": partial}, nil
}
