// Package metrics samples system load from /proc every few seconds, keeps
// the last hour in memory and persists one averaged row per minute.
package metrics

import (
	"bufio"
	"context"
	"database/sql"
	"log/slog"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Sample is one measurement. Rates are per second.
type Sample struct {
	TS        int64   `json:"ts"`
	CPU       float64 `json:"cpu"` // percent of all cores, 0..100
	MemUsed   uint64  `json:"mem_used"`
	MemCache  uint64  `json:"mem_cache"`
	MemTotal  uint64  `json:"mem_total"`
	SwapUsed  uint64  `json:"swap_used"`
	SwapTotal uint64  `json:"swap_total"`
	Load1     float64 `json:"load1"`
	Load5     float64 `json:"load5"`
	Load15    float64 `json:"load15"`
	NetRx     float64 `json:"net_rx"` // bytes/s
	NetTx     float64 `json:"net_tx"`
	DiskRead  float64 `json:"disk_read"` // bytes/s
	DiskWrite float64 `json:"disk_write"`
}

const (
	Interval  = 10 * time.Second
	ringSize  = 360 // one hour at 10 s
	retention = 35 * 24 * time.Hour
)

type counters struct {
	at                  time.Time
	cpuIdle, cpuTotal   uint64
	netRx, netTx        uint64
	diskRead, diskWrite uint64
	// When each pair was last read: a failed read keeps the last good
	// values and time, so the next rate spans the real interval instead of
	// counting everything since boot as one tick.
	netAt, diskAt time.Time
}

// Collector samples the host. Root is the /proc mount (tests may point it elsewhere).
type Collector struct {
	Root string
	DB   *sql.DB
	Log  *slog.Logger

	mu   sync.RWMutex
	ring []Sample
	prev *counters
	min  []Sample // samples of the current minute
}

// Run samples until ctx is done.
func (c *Collector) Run(ctx context.Context) {
	if c.Root == "" {
		c.Root = "/proc"
	}
	c.sample() // prime the counters
	t := time.NewTicker(Interval)
	defer t.Stop()
	prune := time.NewTicker(time.Hour)
	defer prune.Stop()
	c.pruneOld()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.sample()
		case <-prune.C:
			c.pruneOld()
		}
	}
}

// Recent returns the in-memory samples (up to one hour), oldest first.
func (c *Collector) Recent() []Sample {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]Sample, len(c.ring))
	copy(out, c.ring)
	return out
}

// Latest returns the newest sample, if any.
func (c *Collector) Latest() (Sample, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if len(c.ring) == 0 {
		return Sample{}, false
	}
	return c.ring[len(c.ring)-1], true
}

func (c *Collector) sample() {
	now := time.Now()
	cur := counters{at: now}
	cur.cpuIdle, cur.cpuTotal = c.readCPU()
	var netOK, diskOK bool
	cur.netRx, cur.netTx, netOK = c.readNet()
	cur.diskRead, cur.diskWrite, diskOK = c.readDisk()
	if netOK {
		cur.netAt = now
	}
	if diskOK {
		cur.diskAt = now
	}

	s := Sample{TS: now.Unix()}
	c.readMem(&s)
	c.readLoad(&s)

	c.mu.Lock()
	defer c.mu.Unlock()
	prev := c.prev
	if prev != nil {
		if !netOK {
			cur.netRx, cur.netTx, cur.netAt = prev.netRx, prev.netTx, prev.netAt
		}
		if !diskOK {
			cur.diskRead, cur.diskWrite, cur.diskAt = prev.diskRead, prev.diskWrite, prev.diskAt
		}
	}
	c.prev = &cur
	if prev == nil {
		return
	}
	dt := now.Sub(prev.at).Seconds()
	if dt <= 0 {
		return
	}
	if dTotal := float64(cur.cpuTotal - prev.cpuTotal); dTotal > 0 && cur.cpuTotal >= prev.cpuTotal {
		s.CPU = clamp(100*(1-float64(cur.cpuIdle-prev.cpuIdle)/dTotal), 0, 100)
	}
	// Only between two good reads, over the time between them.
	if netOK && !prev.netAt.IsZero() {
		if d := now.Sub(prev.netAt).Seconds(); d > 0 {
			s.NetRx = rate(cur.netRx, prev.netRx, d)
			s.NetTx = rate(cur.netTx, prev.netTx, d)
		}
	}
	if diskOK && !prev.diskAt.IsZero() {
		if d := now.Sub(prev.diskAt).Seconds(); d > 0 {
			s.DiskRead = rate(cur.diskRead, prev.diskRead, d)
			s.DiskWrite = rate(cur.diskWrite, prev.diskWrite, d)
		}
	}

	c.ring = append(c.ring, s)
	if len(c.ring) > ringSize {
		c.ring = c.ring[len(c.ring)-ringSize:]
	}

	// Persist an average per wall-clock minute.
	if len(c.min) > 0 && c.min[0].TS/60 != s.TS/60 {
		c.persist(c.min)
		c.min = c.min[:0]
	}
	c.min = append(c.min, s)
}

func rate(cur, prev uint64, dt float64) float64 {
	if cur < prev { // counter reset (interface gone, reboot)
		return 0
	}
	return float64(cur-prev) / dt
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func (c *Collector) persist(list []Sample) {
	if c.DB == nil || len(list) == 0 {
		return
	}
	var a Sample
	n := float64(len(list))
	for _, s := range list {
		a.CPU += s.CPU / n
		a.MemUsed += s.MemUsed / uint64(len(list))
		a.MemCache += s.MemCache / uint64(len(list))
		a.SwapUsed += s.SwapUsed / uint64(len(list))
		a.Load1 += s.Load1 / n
		a.NetRx += s.NetRx / n
		a.NetTx += s.NetTx / n
		a.DiskRead += s.DiskRead / n
		a.DiskWrite += s.DiskWrite / n
	}
	last := list[len(list)-1]
	ts := last.TS / 60 * 60
	_, err := c.DB.Exec(`INSERT OR REPLACE INTO metrics (ts, cpu, mem_used, mem_cache, mem_total, swap_used, load1, net_rx, net_tx, disk_read, disk_write)
		VALUES (?,?,?,?,?,?,?,?,?,?,?)`, ts, a.CPU, a.MemUsed, a.MemCache, last.MemTotal, a.SwapUsed, a.Load1, a.NetRx, a.NetTx, a.DiskRead, a.DiskWrite)
	if err != nil && c.Log != nil {
		c.Log.Error("persist metrics", "err", err)
	}
}

func (c *Collector) pruneOld() {
	if c.DB == nil {
		return
	}
	_, _ = c.DB.Exec(`DELETE FROM metrics WHERE ts < ?`, time.Now().Add(-retention).Unix())
}

func (c *Collector) readCPU() (idle, total uint64) {
	f, err := os.Open(c.Root + "/stat")
	if err != nil {
		return 0, 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 5 || fields[0] != "cpu" {
			continue
		}
		// user nice system idle iowait irq softirq steal (guest is already in user)
		for i, v := range fields[1:] {
			if i >= 8 {
				break
			}
			n, _ := strconv.ParseUint(v, 10, 64)
			total += n
			if i == 3 || i == 4 {
				idle += n
			}
		}
		return idle, total
	}
	return 0, 0
}

func (c *Collector) readMem(s *Sample) {
	f, err := os.Open(c.Root + "/meminfo")
	if err != nil {
		return
	}
	defer f.Close()
	m := map[string]uint64{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		f := strings.Fields(v)
		if len(f) == 0 {
			continue
		}
		n, _ := strconv.ParseUint(f[0], 10, 64)
		m[k] = n * 1024
	}
	s.MemTotal = m["MemTotal"]
	avail := m["MemAvailable"]
	if avail > s.MemTotal {
		avail = s.MemTotal
	}
	s.MemUsed = s.MemTotal - avail
	cache := m["Buffers"] + m["Cached"] + m["SReclaimable"]
	if s.MemUsed+cache > s.MemTotal {
		cache = s.MemTotal - s.MemUsed
	}
	s.MemCache = cache
	s.SwapTotal = m["SwapTotal"]
	if m["SwapFree"] <= s.SwapTotal {
		s.SwapUsed = s.SwapTotal - m["SwapFree"]
	}
}

func (c *Collector) readLoad(s *Sample) {
	b, err := os.ReadFile(c.Root + "/loadavg")
	if err != nil {
		return
	}
	f := strings.Fields(string(b))
	if len(f) >= 3 {
		s.Load1, _ = strconv.ParseFloat(f[0], 64)
		s.Load5, _ = strconv.ParseFloat(f[1], 64)
		s.Load15, _ = strconv.ParseFloat(f[2], 64)
	}
}

var virtualIface = regexp.MustCompile(`^(lo|docker\d*|veth.*|br-.*|virbr.*|cni.*|flannel.*|tun\d*|tap\d*)$`)

func (c *Collector) readNet() (rx, tx uint64, ok bool) {
	f, err := os.Open(c.Root + "/net/dev")
	if err != nil {
		return 0, 0, false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		name, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		if virtualIface.MatchString(name) {
			continue
		}
		f := strings.Fields(rest)
		if len(f) < 9 {
			continue
		}
		r, _ := strconv.ParseUint(f[0], 10, 64)
		t, _ := strconv.ParseUint(f[8], 10, 64)
		rx += r
		tx += t
	}
	return rx, tx, sc.Err() == nil
}

// Whole disks only, so partitions are not counted twice.
var wholeDisk = regexp.MustCompile(`^(sd[a-z]+|vd[a-z]+|xvd[a-z]+|hd[a-z]+|nvme\d+n\d+|mmcblk\d+)$`)

func (c *Collector) readDisk() (read, write uint64, ok bool) {
	f, err := os.Open(c.Root + "/diskstats")
	if err != nil {
		return 0, 0, false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 10 || !wholeDisk.MatchString(f[2]) {
			continue
		}
		r, _ := strconv.ParseUint(f[5], 10, 64)
		w, _ := strconv.ParseUint(f[9], 10, 64)
		read += r * 512
		write += w * 512
	}
	return read, write, sc.Err() == nil
}
