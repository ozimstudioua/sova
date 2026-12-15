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
	"time"
)

// reportDay returns the records of [start, end) from a log and its archives,
// the newest of them when there are more than fit. Those before whole are only
// for comparison: the answer is not called truncated for the lack of them.
func reportDay(ctx context.Context, file string, start, whole, end int64) (any, error) {
	// The module takes 100000 lines and 48 MB of JSON.
	const maxBytes, maxLines = 24 << 20, 100000
	// Two days and the two before them, with an hour for the change of clocks.
	if end <= start || end-start > 4*86400+2*3600 {
		return nil, errors.New("invalid period")
	}
	var parts [][]string // the newest file first
	size, count, partial := 0, 0, false
	for i := 0; i <= 8; i++ {
		f, compressed, err := openLog(file, i)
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
		if st.ModTime().Unix() < start {
			f.Close()
			break // it ended before the day, and the older ones did too
		}
		var r io.Reader = bufio.NewReaderSize(f, 256<<10)
		if compressed {
			if r, err = gzip.NewReader(r); err != nil {
				f.Close()
				partial = true
				continue
			}
		}
		var lines []string
		own, oldest := 0, int64(0)
		scan := bufio.NewScanner(r)
		scan.Buffer(make([]byte, 64<<10), 1<<20)
		for n := 0; scan.Scan(); n++ {
			if n%4096 == 0 && ctx.Err() != nil {
				f.Close()
				return nil, ctx.Err()
			}
			at := logTime(scan.Bytes())
			if at == 0 {
				continue
			}
			if oldest == 0 {
				oldest = at
			}
			if at < start || at >= end {
				continue
			}
			lines = append(lines, scan.Text())
			own += len(scan.Bytes())
			for size+own > maxBytes || count+len(lines) > maxLines {
				drop := min(len(lines), maxLines/10)
				if drop == 0 {
					break
				}
				for _, l := range lines[:drop] {
					own -= len(l)
				}
				if logTime([]byte(lines[drop-1])) >= whole {
					partial = true
				}
				lines = append([]string(nil), lines[drop:]...)
			}
		}
		if scan.Err() != nil {
			partial = true
		}
		f.Close()
		parts = append(parts, lines)
		size, count = size+own, count+len(lines)
		if oldest != 0 && oldest < start {
			break
		}
	}
	lines := make([]string, 0, count)
	for i := len(parts) - 1; i >= 0; i-- {
		lines = append(lines, parts[i]...)
	}
	return map[string]any{"lines": lines, "truncated": partial}, nil
}

// logTime is the time in brackets of a log line, 0 when there is none.
func logTime(line []byte) int64 {
	const layout = "02/Jan/2006:15:04:05 -0700"
	i := bytes.IndexByte(line, '[')
	if i < 0 || len(line) < i+1+len(layout) {
		return 0
	}
	t, err := time.Parse(layout, string(line[i+1:i+1+len(layout)]))
	if err != nil {
		return 0
	}
	return t.Unix()
}

// openLog opens the log or its n-th archive, which may be compressed.
func openLog(file string, n int) (*os.File, bool, error) {
	const flags = os.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_NONBLOCK
	if n == 0 {
		f, err := os.OpenFile(file, flags, 0)
		return f, false, err
	}
	name := file + "." + strconv.Itoa(n)
	f, err := os.OpenFile(name, flags, 0)
	if errors.Is(err, os.ErrNotExist) {
		f, err = os.OpenFile(name+".gz", flags, 0)
		return f, true, err
	}
	return f, false, err
}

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
