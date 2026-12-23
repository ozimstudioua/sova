package panel

import (
	"cmp"
	"context"
	"database/sql"
	"math"
	"net/http"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"sova/internal/agent"
)

// Who loaded the server and when, for the module's page of an administrator.
// Processes are looked at every ten seconds and added up by site, service or
// container; once a minute the groups that mattered go to the database.

const (
	loadEvery = 10 * time.Second
	loadKeep  = 7 * 24 * time.Hour
	loadTop   = 8 // the largest groups of a minute by each measure
)

type loadGroup struct{ kind, name string }

var loadTotal = loadGroup{"total", ""}

type loadSum struct {
	cpu, mem, io float64 // times seconds
	procs        map[string]float64
}

// loadMinute collects the looks of one minute.
type loadMinute struct {
	ts      int64
	seconds float64
	groups  map[loadGroup]*loadSum
}

func (m *loadMinute) of(g loadGroup) *loadSum {
	if m.groups[g] == nil {
		m.groups[g] = &loadSum{procs: map[string]float64{}}
	}
	return m.groups[g]
}

// groupOf matches belongs() of the module's page.
func groupOf(p *processRow) loadGroup {
	switch {
	case p.Docker != "":
		return loadGroup{"docker", cmp.Or(p.App, p.Docker)}
	case p.Domain != "":
		return loadGroup{"site", p.Domain}
	case p.Owner != "":
		return loadGroup{"site", p.Owner}
	case p.Kind == "kernel":
		return loadGroup{"kernel", ""}
	case p.Kind == "user":
		return loadGroup{"user", p.User}
	}
	unit := strings.TrimSuffix(strings.TrimSuffix(p.Unit, ".service"), ".scope")
	if unit == "" || unit == "init" {
		return loadGroup{"system", ""}
	}
	return loadGroup{p.Kind, strings.ReplaceAll(unit, `\x2d`, "-")}
}

type loadLook struct {
	at    float64
	cores []agent.CPUTime
	mem   uint64
	list  []processRow
}

// add counts what was spent between two looks.
//
// A process that starts and ends between them is never seen, but its parent
// gets its CPU and disk on its end. So a parent's gain counts too, less what
// was already counted for its children while they lived.
func (m *loadMinute) add(was, now loadLook) {
	dt := now.at - was.at
	if dt <= 0 {
		return
	}
	type id struct {
		pid   int
		start uint64
	}
	before, parents := map[id]*processRow{}, map[int]*processRow{}
	for i := range was.list {
		p := &was.list[i]
		before[id{p.PID, p.Start}] = p
		parents[p.PID] = p
	}
	alive := map[id]bool{}
	for _, p := range now.list {
		alive[id{p.PID, p.Start}] = true
	}
	type lost struct {
		cpu, io float64
		group   loadGroup
		mixed   bool
	}
	ended := map[id]*lost{} // by the nearest ancestor still there
	for i := range was.list {
		p := &was.list[i]
		if alive[id{p.PID, p.Start}] {
			continue
		}
		up := parents[p.PPID]
		for n := 0; up != nil && !alive[id{up.PID, up.Start}] && n < 64; n++ {
			up = parents[up.PPID]
		}
		if up == nil {
			continue
		}
		key, g := id{up.PID, up.Start}, groupOf(p)
		l := ended[key]
		if l == nil {
			l = &lost{group: g}
			ended[key] = l
		}
		l.cpu += float64(p.CPU + p.Ended)
		l.io += float64(p.Read + p.Write)
		l.mixed = l.mixed || l.group != g
	}

	type share struct {
		own, common float64
	}
	mem := map[loadGroup]*share{}
	children := map[loadGroup]float64{}
	direct, short := 0.0, 0.0
	for i := range now.list {
		p := &now.list[i]
		g := groupOf(p)
		sum := m.of(g)
		if mem[g] == nil {
			mem[g] = &share{}
		}
		mem[g].own += float64(p.Mem - min(p.Mem, p.Shared))
		mem[g].common = max(mem[g].common, float64(p.Shared))

		old := before[id{p.PID, p.Start}]
		if old == nil {
			if float64(p.Start)/100 < was.at {
				continue // was not readable the last time
			}
			old = &processRow{}
		}
		cpu := max(0, float64(p.CPU)-float64(old.CPU))
		sum.cpu += cpu
		sum.procs[p.Name] += cpu
		direct += cpu
		if p.PID == 1 {
			// It takes over orphans from everywhere: not its own load.
			continue
		}
		l := ended[id{p.PID, p.Start}]
		if l == nil {
			l = &lost{group: g}
		}
		to := g
		if !l.mixed {
			to = l.group
		}
		if c := float64(p.Ended) - float64(old.Ended) - l.cpu; c > 0 {
			children[to] += c
			short += c
		}
		if io := float64(p.Read+p.Write) - float64(old.Read+old.Write) - l.io; io > 0 {
			m.of(to).io += io
			m.of(loadTotal).io += io
		}
	}
	busy := 0.0
	for i, c := range now.cores {
		if i < len(was.cores) {
			w := was.cores[i]
			busy += max(0, float64(c.User+c.System)-float64(w.User+w.System))
		}
	}
	// A child taken over by another parent could be counted twice: together
	// they cannot have spent more than the cores did.
	if short > 0 {
		part := min(1, max(0, busy-direct)/short)
		for g, c := range children {
			m.of(g).cpu += c * part
		}
	}
	for g, x := range mem {
		m.of(g).mem += (x.own + x.common) * dt
	}
	t := m.of(loadTotal)
	t.cpu += max(busy, direct)
	t.mem += float64(now.mem) * dt
	m.seconds += dt
}

type loadRow struct {
	group   loadGroup
	top     string
	cpu     float64
	mem, io int64
}

// rows are the minute's averages, only of groups that mattered.
func (m *loadMinute) rows() []loadRow {
	if m.seconds <= 0 {
		return nil
	}
	all := []loadRow{}
	var total loadRow
	for g, x := range m.groups {
		r := loadRow{group: g, cpu: math.Round(x.cpu/m.seconds*100) / 100, mem: int64(x.mem / m.seconds), io: int64(x.io / m.seconds)}
		if g == loadTotal {
			total = r
			continue
		}
		most := -1.0
		for name, v := range x.procs {
			if v > most || v == most && name < r.top {
				r.top, most = name, v
			}
		}
		all = append(all, r)
	}
	keep := map[loadGroup]bool{}
	pick := func(value func(loadRow) float64, least float64) {
		slices.SortFunc(all, func(a, b loadRow) int { return cmp.Compare(value(b), value(a)) })
		for i, r := range all {
			if i == loadTop || value(r) < least {
				break
			}
			keep[r.group] = true
		}
	}
	pick(func(r loadRow) float64 { return r.cpu }, .5)
	pick(func(r loadRow) float64 { return float64(r.mem) }, float64(total.mem)/50)
	pick(func(r loadRow) float64 { return float64(r.io) }, 50<<10)
	out := []loadRow{total}
	out[0].group = loadTotal
	for _, r := range all {
		if keep[r.group] {
			out = append(out, r)
		}
	}
	return out
}

func (s *Server) loadLoop(ctx context.Context) {
	t := time.NewTicker(loadEvery)
	defer t.Stop()
	var was *loadLook
	var minute *loadMinute
	var checked, pruned time.Time
	on := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		now := time.Now()
		if now.Sub(checked) >= time.Minute {
			checked = now
			on = s.moduleAllowed(&User{Role: "admin"}, "diskanalyzer")
		}
		if now.Sub(pruned) >= time.Hour {
			pruned = now
			s.pruneLoad(now)
		}
		if !on {
			was, minute = nil, nil
			continue
		}
		look, err := s.lookAtLoad(ctx)
		if err != nil {
			was = nil
			continue
		}
		if ts := now.Unix() / 60 * 60; minute == nil || minute.ts != ts {
			if minute != nil {
				if err := s.saveLoad(minute.ts, minute.rows()); err != nil {
					s.log.Error("load history", "err", err)
				}
			}
			minute = &loadMinute{ts: ts, groups: map[loadGroup]*loadSum{}}
		}
		// After a pause the average would be put on a wrong minute.
		if was != nil && look.at-was.at < 45 {
			minute.add(*was, *look)
		}
		was = look
	}
}

func (s *Server) lookAtLoad(ctx context.Context) (*loadLook, error) {
	var in agent.Processes
	if err := s.agent.CallTimeout(ctx, loadEvery, "process.list", agent.ProcessesParams{Kernel: true}, &in); err != nil {
		return nil, err
	}
	list, err := s.processRows(in.List)
	if err != nil {
		return nil, err
	}
	return &loadLook{at: in.At, cores: in.Cores, mem: in.MemTotal - min(in.MemTotal, in.MemFree+in.MemCache), list: list}, nil
}

func (s *Server) saveLoad(ts int64, rows []loadRow) error {
	if len(rows) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	name := func(kind, name string) (id int64, err error) {
		err = tx.QueryRow(`SELECT id FROM load_names WHERE kind = ? AND name = ?`, kind, name).Scan(&id)
		if err == sql.ErrNoRows {
			err = tx.QueryRow(`INSERT INTO load_names(kind, name) VALUES(?, ?) RETURNING id`, kind, name).Scan(&id)
		}
		return id, err
	}
	for _, r := range rows {
		id, err := name(r.group.kind, r.group.name)
		if err != nil {
			return err
		}
		var top int64
		if r.top != "" {
			if top, err = name("process", r.top); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT OR REPLACE INTO load_history(ts, name_id, cpu, mem, io, top_id) VALUES(?,?,?,?,?,?)`, ts, id, r.cpu, r.mem, r.io, top); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Server) pruneLoad(now time.Time) {
	res, err := s.db.Exec(`DELETE FROM load_history WHERE ts < ?`, now.Add(-loadKeep).Unix())
	if err != nil {
		return
	}
	if n, _ := res.RowsAffected(); n > 0 {
		_, _ = s.db.Exec(`DELETE FROM load_names WHERE id NOT IN (SELECT name_id FROM load_history UNION SELECT top_id FROM load_history)`)
	}
}

type loadSeries struct {
	Kind   string     `json:"kind"`
	Name   string     `json:"name"`
	Top    string     `json:"top,omitempty"` // the busiest process of its peak
	Avg    float64    `json:"avg"`
	Peak   float64    `json:"peak"`
	PeakAt int64      `json:"peak_at"`
	Values []*float64 `json:"values,omitempty"` // null: nothing was recorded
	sums   map[int]float64
}

const (
	loadPoints = 300
	loadDrawn  = 6
)

func (s *Server) handleLoadHistory(w http.ResponseWriter, r *http.Request) {
	if !s.processesAllowed(w, r) {
		return
	}
	q := r.URL.Query()
	from, err := strconv.ParseInt(q.Get("from"), 10, 64)
	to, err2 := strconv.ParseInt(q.Get("to"), 10, 64)
	column := map[string]string{"cpu": "cpu", "mem": "mem", "io": "io"}[q.Get("by")]
	if err != nil || err2 != nil || column == "" || from < 0 || to <= from || to-from > int64(loadKeep/time.Second)+3600 {
		apiError(w, 400, "bad_request")
		return
	}
	out, err := s.loadHistory(from, to, column)
	if err != nil {
		s.log.Error("load history", "err", err)
		apiError(w, 500, "internal")
		return
	}
	writeJSON(w, 200, out)
}

type loadReport struct {
	From   int64         `json:"from"`
	Step   int64         `json:"step"`
	Since  int64         `json:"since"` // the first recorded minute, 0 for none
	Cores  int           `json:"cores"`
	Total  *loadSeries   `json:"total"`
	Groups []*loadSeries `json:"groups"`
}

// loadHistory reads a period; column is one of the table's own.
func (s *Server) loadHistory(from, to int64, column string) (*loadReport, error) {
	step := int64(3600)
	for _, x := range []int64{60, 120, 300, 600, 900, 1800} {
		if (to-from)/x <= loadPoints {
			step = x
			break
		}
	}
	from = from / step * step
	to = (to + step - 1) / step * step
	out := &loadReport{From: from, Step: step, Cores: runtime.NumCPU(), Groups: []*loadSeries{}}
	if err := s.db.QueryRow(`SELECT COALESCE(MIN(ts), 0) FROM load_history`).Scan(&out.Since); err != nil {
		return nil, err
	}
	names := map[int64]loadGroup{}
	rows, err := s.db.Query(`SELECT id, kind, name FROM load_names`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var g loadGroup
		if err := rows.Scan(&id, &g.kind, &g.name); err != nil {
			return nil, err
		}
		names[id] = g
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	data, err := s.db.Query(`SELECT ts, name_id, `+column+`, top_id FROM load_history WHERE ts >= ? AND ts < ?`, from, to)
	if err != nil {
		return nil, err
	}
	defer data.Close()
	all, minutes, recorded := map[int64]*loadSeries{}, map[int]float64{}, 0.0
	for data.Next() {
		var ts, id, top int64
		var v float64
		if err := data.Scan(&ts, &id, &v, &top); err != nil {
			return nil, err
		}
		x, at := all[id], int((ts-from)/step)
		if x == nil {
			x = &loadSeries{Kind: names[id].kind, Name: names[id].name, Peak: -1, sums: map[int]float64{}}
			all[id] = x
		}
		x.sums[at] += v
		x.Avg += v
		if v > x.Peak {
			x.Peak, x.PeakAt, x.Top = v, ts, names[top].name
		}
		if x.Kind == loadTotal.kind {
			minutes[at]++
			recorded++
		}
	}
	if err := data.Err(); err != nil {
		return nil, err
	}
	round := func(v float64) float64 { return math.Round(v*100) / 100 }
	values := func(x *loadSeries) {
		x.Values = make([]*float64, (to-from)/step)
		for i := range x.Values {
			if n := minutes[i]; n > 0 {
				v := round(x.sums[i] / n)
				x.Values[i] = &v
			}
		}
	}
	for _, x := range all {
		x.Avg = round(x.Avg / max(1, recorded))
		if x.Kind == loadTotal.kind {
			values(x)
			out.Total = x
		} else if x.Peak > 0 {
			out.Groups = append(out.Groups, x)
		}
	}
	slices.SortFunc(out.Groups, func(a, b *loadSeries) int {
		return cmp.Or(cmp.Compare(b.Avg, a.Avg), cmp.Compare(b.Peak, a.Peak), cmp.Compare(a.Kind+a.Name, b.Kind+b.Name))
	})
	// The chart has room for a few: half are the largest on the average, the
	// rest made the highest peaks. A short night job is small on the average,
	// but it is what people come here to find.
	drawn := slices.Clone(out.Groups[:min(len(out.Groups), loadDrawn/2)])
	rest := slices.Clone(out.Groups[len(drawn):])
	highest := func(x *loadSeries) (v float64) {
		for i, sum := range x.sums {
			v = max(v, sum/max(1, minutes[i]))
		}
		return v
	}
	slices.SortStableFunc(rest, func(a, b *loadSeries) int { return cmp.Compare(highest(b), highest(a)) })
	drawn = append(drawn, rest[:min(len(rest), loadDrawn-len(drawn))]...)
	for _, x := range drawn {
		values(x)
	}
	n := 0
	out.Groups = slices.DeleteFunc(out.Groups, func(x *loadSeries) bool {
		n++
		return n > 30 && x.Values == nil
	})
	return out, nil
}
