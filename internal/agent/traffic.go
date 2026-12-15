package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Nginx writes a second log for every site: a time and two sizes a request,
// nothing about the visitor. It lies outside the owner's folder, so a client
// cannot shorten it, and the panel adds it up every ten minutes.

// A var for the tests.
var trafficDir = "/var/log/sova-traffic"

// trafficMax: a log this long is put aside and a new one begun.
var trafficMax int64 = 32 << 20

// ensureTrafficDir: nginx's workers open the logs themselves after a
// rotation, so their group may enter; nobody else.
func ensureTrafficDir() error {
	if err := os.MkdirAll(trafficDir, 0o750); err != nil {
		return err
	}
	if g, err := user.LookupGroup("www-data"); err == nil {
		gid, _ := strconv.Atoi(g.Gid)
		_ = os.Chown(trafficDir, 0, gid)
	}
	return os.Chmod(trafficDir, 0o750)
}

func trafficLog(id int64) string { return fmt.Sprintf("%s/%d.log", trafficDir, id) }

// TrafficPos is how far a site's log was read: which file, and where in it.
type TrafficPos struct {
	ID    int64  `json:"id"`
	Inode uint64 `json:"inode"`
	Pos   int64  `json:"pos"`
}

type TrafficSum struct {
	Out  int64 `json:"out"`
	In   int64 `json:"in"`
	Hits int64 `json:"hits"`
}

type SiteTraffic struct {
	TrafficPos
	Days map[string]*TrafficSum `json:"days"`
}

// handleTraffic adds up what came since the given positions. It remembers
// nothing itself: the panel keeps the sums and the positions together, so
// nothing is counted twice or lost when either of them stops.
func handleTraffic(ctx context.Context, params json.RawMessage) (any, error) {
	var sites []TrafficPos
	if err := decode(params, &sites); err != nil {
		return nil, err
	}
	out := []SiteTraffic{}
	reopen := false
	for _, p := range sites {
		if p.ID <= 0 || ctx.Err() != nil {
			continue
		}
		x, again, err := readTraffic(p)
		reopen = reopen || again
		if err == nil && x != nil {
			out = append(out, *x)
		}
	}
	if reopen {
		if msg, err := run(ctx, time.Minute, "nginx", "-s", "reopen"); err != nil {
			return out, fmt.Errorf("nginx: %s", strings.TrimSpace(string(msg)))
		}
	}
	return out, nil
}

func inodeOf(fi os.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return st.Ino
	}
	return 0
}

// readTraffic counts one site; reopen: its log was put aside, and nginx has
// to begin a new one.
func readTraffic(p TrafficPos) (x *SiteTraffic, reopen bool, err error) {
	path, aside := trafficLog(p.ID), trafficLog(p.ID)+".1"
	x = &SiteTraffic{TrafficPos: p, Days: map[string]*TrafficSum{}}
	cur, curErr := os.Stat(path)
	old, oldErr := os.Stat(aside)
	if oldErr == nil {
		if curErr == nil && p.Inode == inodeOf(cur) {
			_ = os.Remove(aside) // read to its end last time
		} else {
			from := int64(0)
			if p.Inode == inodeOf(old) {
				from = p.Pos
			}
			end, err := sumTraffic(aside, from, x.Days)
			if err != nil {
				return nil, false, err
			}
			x.Inode, x.Pos = inodeOf(old), end
		}
	}
	if curErr != nil {
		if oldErr == nil {
			return x, true, nil // nginx was not told, or did not hear
		}
		return nil, false, curErr
	}
	from := int64(0)
	if p.Inode == inodeOf(cur) && p.Pos <= cur.Size() {
		from = p.Pos
	}
	end, err := sumTraffic(path, from, x.Days)
	if err != nil {
		return nil, false, err
	}
	x.Inode, x.Pos = inodeOf(cur), end
	if end > trafficMax {
		if _, err := os.Stat(aside); errors.Is(err, os.ErrNotExist) && os.Rename(path, aside) == nil {
			reopen = true
		}
	}
	return x, reopen, nil
}

// sumTraffic adds the whole lines after from; end is where they stop.
func sumTraffic(path string, from int64, days map[string]*TrafficSum) (end int64, err error) {
	f, err := os.Open(path)
	if err != nil {
		return from, err
	}
	defer f.Close()
	if _, err := f.Seek(from, io.SeekStart); err != nil {
		return from, err
	}
	end = from
	r := bufio.NewReaderSize(f, 256<<10)
	var day string
	var dayFrom, dayTo int64
	for {
		line, err := r.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			end += int64(len(line)) // garbage
			continue
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return end, nil // a line still being written waits
			}
			return end, err
		}
		end += int64(len(line))
		w := strings.Fields(string(line))
		if len(w) != 3 {
			continue
		}
		sec, _, _ := strings.Cut(w[0], ".")
		at, err1 := strconv.ParseInt(sec, 10, 64)
		sent, err2 := strconv.ParseInt(w[1], 10, 64)
		got, err3 := strconv.ParseInt(w[2], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || sent < 0 || got < 0 {
			continue
		}
		if at < dayFrom || at >= dayTo {
			t := time.Unix(at, 0)
			day = t.Format("2006-01-02")
			start := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
			dayFrom, dayTo = start.Unix(), start.AddDate(0, 0, 1).Unix()
		}
		d := days[day]
		if d == nil {
			d = &TrafficSum{}
			days[day] = d
		}
		d.Out, d.In, d.Hits = d.Out+sent, d.In+got, d.Hits+1
	}
}

func dropTraffic(id int64) {
	_ = os.Remove(trafficLog(id))
	_ = os.Remove(trafficLog(id) + ".1")
}
