package panel

import (
	"testing"
	"time"

	"sova/internal/agent"
)

func TestLoadMinute(t *testing.T) {
	row := func(pid, ppid int, start, cpu, ended, io uint64, unit, domain string) processRow {
		return processRow{Domain: domain, Process: agent.Process{PID: pid, PPID: ppid, Start: start, CPU: cpu, Ended: ended, Read: io, Mem: 100, Shared: 40, Unit: unit, Kind: "system", Name: "p" + unit}}
	}
	cores := func(n uint64) []agent.CPUTime { return []agent.CPUTime{{User: n}} }
	was := loadLook{at: 100, cores: cores(0), list: []processRow{
		row(1, 0, 1, 10, 1000, 0, "init.scope", ""),
		row(10, 1, 5, 100, 50, 1000, "fpm.service", ""),
		row(11, 10, 6, 200, 0, 500, "fpm.service", "a.com"), // ends, reaped by 10
		row(12, 10, 7, 300, 0, 0, "fpm.service", "a.com"),
	}}
	now := loadLook{at: 110, mem: 777, cores: cores(1000), list: []processRow{
		row(1, 0, 1, 10, 9000, 0, "init.scope", ""),             // took over orphans: not its load
		row(10, 1, 5, 110, 50+230, 1000+800, "fpm.service", ""), // the child spent 30 more and read 300 more before its end
		row(12, 10, 7, 700, 0, 0, "fpm.service", "a.com"),
		row(20, 1, 10500, 100, 0, 0, "new.service", ""), // started between the looks
		row(21, 1, 50, 9999, 0, 0, "old.service", ""),   // only now readable
	}}
	m := loadMinute{groups: map[loadGroup]*loadSum{}}
	m.add(was, now)
	got := map[loadGroup]loadRow{}
	for _, r := range m.rows() {
		got[r.group] = r
	}
	site, fpm, total := got[loadGroup{"site", "a.com"}], got[loadGroup{"system", "fpm"}], got[loadTotal]
	if site.cpu != 43 || site.io != 30 || fpm.cpu != 1 || fpm.io != 0 || got[loadGroup{"system", "new"}].cpu != 10 || total.cpu != 100 || total.mem != 777 || total.io != 30 {
		t.Fatalf("%+v", got)
	}
	if got[loadGroup{"system", ""}].cpu != 0 || got[loadGroup{"system", "old"}].cpu != 0 {
		t.Fatalf("%+v", got)
	}
	if site.mem != 100 { // one process now, shared memory once
		t.Fatal(site.mem)
	}
	// Children cannot have spent more than the cores had left.
	now.cores = cores(510)
	m = loadMinute{groups: map[loadGroup]*loadSum{}}
	m.add(was, now)
	for _, r := range m.rows() {
		if r.group == (loadGroup{"site", "a.com"}) && r.cpu != 40 {
			t.Fatal(r.cpu)
		}
	}
}

func TestLoadHistoryDrawsPeaks(t *testing.T) {
	s := testServer(t)
	base := time.Now().Unix()/3600*3600 - 7200
	for i := range int64(60) {
		rows := []loadRow{{group: loadTotal, cpu: 100}}
		for n := range 8 {
			rows = append(rows, loadRow{group: loadGroup{"site", string(rune('a' + n))}, cpu: float64(20 - n)})
		}
		if i == 30 {
			rows = append(rows, loadRow{group: loadGroup{"panel", "night"}, cpu: 90})
		}
		if err := s.saveLoad(base+i*60, rows); err != nil {
			t.Fatal(err)
		}
	}
	out, err := s.loadHistory(base, base+3600, "cpu")
	if err != nil {
		t.Fatal(err)
	}
	drawn := ""
	for _, g := range out.Groups {
		if g.Values != nil {
			drawn += g.Name + " "
		}
	}
	if drawn != "a b c d e night " || len(out.Groups) != 9 {
		t.Fatal(drawn, len(out.Groups))
	}
}

func TestLoadHistoryStored(t *testing.T) {
	s := testServer(t)
	base := time.Now().Unix() / 60 * 60
	site := loadGroup{"site", "a.com"}
	for i, cpu := range []float64{10, 50, 30} {
		if err := s.saveLoad(base-int64(i)*60, []loadRow{{group: loadTotal, cpu: 100}, {group: site, cpu: cpu, top: "php"}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.saveLoad(base-8*86400, []loadRow{{group: loadTotal}, {group: loadGroup{"site", "gone.com"}, top: "x"}}); err != nil {
		t.Fatal(err)
	}
	s.pruneLoad(time.Now())
	var rows, names int
	if err := s.db.QueryRow(`SELECT (SELECT COUNT(*) FROM load_history), (SELECT COUNT(*) FROM load_names)`).Scan(&rows, &names); err != nil || rows != 6 || names != 3 {
		t.Fatal(rows, names, err)
	}
}
