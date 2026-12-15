package agent

import (
	"fmt"
	"os"
	"testing"
	"time"
)

func TestTraffic(t *testing.T) {
	trafficDir, trafficMax = t.TempDir(), 1000
	defer func() { trafficDir, trafficMax = "/var/log/sova-traffic", 32<<20 }()
	path := trafficLog(7)
	write := func(p, s string) {
		t.Helper()
		f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString(s)
		f.Close()
	}
	now := time.Date(2026, 12, 15, 23, 59, 59, 0, time.Local).Unix()
	p := TrafficPos{ID: 7}
	total := map[string]TrafficSum{}
	read := func(reopen bool) {
		t.Helper()
		x, again, err := readTraffic(p)
		if err != nil || again != reopen {
			t.Fatal(err, again)
		}
		for d, s := range x.Days {
			v := total[d]
			total[d] = TrafficSum{v.Out + s.Out, v.In + s.In, v.Hits + s.Hits}
		}
		p = x.TrafficPos
	}
	if _, _, err := readTraffic(p); err == nil {
		t.Fatal("no log, no error")
	}
	write(path, fmt.Sprintf("%d.100 1000 10\n%d.000 500 5\nrubbish\n%d.5 7", now, now+1, now+2))
	read(false)
	read(false)
	if total["2026-12-15"] != (TrafficSum{1000, 10, 1}) || total["2026-12-16"] != (TrafficSum{500, 5, 1}) {
		t.Fatal(total)
	}
	write(path, "0 1\n") // the rest of the line
	for range 60 {
		write(path, fmt.Sprintf("%d.000 1 1\n", now+3))
	}
	read(true) // long: put aside
	write(path+".1", fmt.Sprintf("%d.000 1 1\n", now+4))
	read(true) // nginx has not begun a new one
	write(path, fmt.Sprintf("%d.000 1 1\n", now+5))
	write(path+".1", fmt.Sprintf("%d.000 1 1\n", now+5))
	read(false)
	read(false)
	if _, err := os.Stat(path + ".1"); err == nil {
		t.Error("the old log stays")
	}
	if total["2026-12-16"] != (TrafficSum{500 + 70 + 63, 5 + 1 + 63, 1 + 1 + 63}) {
		t.Error(total)
	}
	_ = os.Truncate(path, 0)
	write(path, fmt.Sprintf("%d.0 9 9\n", now))
	read(false)
	if total["2026-12-15"].Out != 1009 {
		t.Error(total)
	}
}
