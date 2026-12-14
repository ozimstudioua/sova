package panel

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"time"

	"sova/internal/agent"
	"sova/internal/update"
)

// SOVA Analytics past the life of the logs: every finished day of a site is
// counted once by the module and its sums are kept here.

const (
	analyticsKeep = 2 * 366 // days: a year and the one before, to compare
	analyticsBack = 55      // days the logs may still have

	// From this version the module counts the visitors of a day by the hour too.
	analyticsHours = "0.1.3"
)

// daySample is what the module counts one day from.
type daySample struct {
	Domain    string   `json:"domain"`
	Start     int64    `json:"start"`
	End       int64    `json:"end"`
	Step      int64    `json:"step"`
	Meter     bool     `json:"meter"`
	Wide      bool     `json:"wide"` // longer lists: they will be added up
	Lines     []string `json:"lines"`
	Truncated bool     `json:"truncated"`
}

func midnight(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}

// countDay reads one day of the site's log and has the module count it, from
// the log itself and, with a counter on the site, from the counter.
func (s *Server) countDay(ctx context.Context, u *User, x *Site, start, end time.Time, meters []bool) ([]json.RawMessage, error) {
	select {
	case reportSlots <- struct{}{}:
		defer func() { <-reportSlots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	d := daySample{Domain: x.Domain, Start: start.Unix(), End: end.Unix(), Step: 3600, Wide: true}
	if err := s.agent.CallTimeout(ctx, 5*time.Minute, "site.log", agent.SiteLogParams{Domain: x.Domain, User: x.Owner, Log: "frontend.access", Report: true, Start: d.Start, End: d.End}, &d); err != nil {
		return nil, err
	}
	var out []json.RawMessage
	for _, meter := range meters {
		d.Meter = meter
		r, err := s.moduleReport(ctx, u, "analytics", "/report", d)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// analyticsLoop counts finished days, the latest first.
func (s *Server) analyticsLoop(ctx context.Context) {
	t := time.NewTimer(2 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		next := time.Hour
		if s.countDays(ctx, nowLocal()) {
			next = 45 * time.Second
		} else {
			s.mailMonths(ctx, nowLocal())
		}
		t.Reset(next)
	}
}

// countDays counts a few days of every site and reports whether some are left.
func (s *Server) countDays(ctx context.Context, now time.Time) bool {
	module, ok := installedModules()["analytics"]
	if !ok {
		return false
	}
	hourly := !update.Newer(analyticsHours, module.Version)
	if l, _ := s.license(); !l.allows("analytics", time.Now()) {
		return false
	}
	today := midnight(now)
	_, _ = s.db.Exec("DELETE FROM analytics_days WHERE day < ?", today.AddDate(0, 0, -analyticsKeep).Format("2006-01-02"))
	rows, err := s.db.Query("SELECT " + siteCols + siteFrom + "WHERE s.status != 'deleting' AND s.mode IN ('static','php_fpm','apache','proxy') ORDER BY s.id")
	if err != nil {
		return false
	}
	var sites []*Site
	for rows.Next() {
		if x, err := scanSite(rows); err == nil {
			sites = append(sites, x)
		}
	}
	rows.Close()
	more := false
	for _, x := range sites {
		have := s.countedDays(x.ID, today.AddDate(0, 0, -analyticsBack))
		done := 0
		for i := 1; i <= analyticsBack; i++ {
			start := today.AddDate(0, 0, -i)
			day := start.Format("2006-01-02")
			kept := have[day]
			if len(kept) > 0 && (!hourly || !slices.Contains(slices.Collect(maps.Values(kept)), false)) {
				continue
			}
			if done == 10 {
				more = true
				break
			}
			done++
			meters := []bool{false}
			if len(kept) > 0 {
				// Only what is there: the counter may not have been on that day.
				meters = slices.Collect(maps.Keys(kept))
			} else if x.AnalyticsMeter {
				meters = append(meters, true)
			}
			reports, err := s.countDay(ctx, nil, x, start, start.AddDate(0, 0, 1), meters)
			if err != nil {
				if ctx.Err() != nil {
					return false
				}
				s.log.Warn("analytics: day not counted", "site", x.Domain, "day", day, "err", err)
				break // the next hour tries again
			}
			for k, r := range reports {
				if len(kept) > 0 {
					// The log may have lost a part of the day since.
					old := s.storedDays(x.ID, meters[k], start, start.AddDate(0, 0, 1))
					if requestsIn(r) < requestsIn(old[day]) {
						_, _ = s.db.Exec("UPDATE analytics_days SET hours=1 WHERE site_id=? AND day=? AND meter=?", x.ID, day, meters[k])
						continue
					}
				}
				var b bytes.Buffer
				gz := gzip.NewWriter(&b)
				_, _ = gz.Write(r)
				_ = gz.Close()
				_, _ = s.db.Exec("INSERT OR REPLACE INTO analytics_days(site_id,day,meter,report,hours) SELECT id,?,?,?,? FROM sites WHERE id=?", day, meters[k], b.Bytes(), hourly, x.ID)
			}
		}
	}
	return more
}

// countedDays says which days from the given one are kept, from the log (false)
// and from the counter (true), and whether with the visitors of every hour.
func (s *Server) countedDays(site int64, from time.Time) map[string]map[bool]bool {
	out := map[string]map[bool]bool{}
	rows, err := s.db.Query("SELECT day,meter,hours FROM analytics_days WHERE site_id=? AND day>=?", site, from.Format("2006-01-02"))
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var day string
		var meter, hours bool
		if rows.Scan(&day, &meter, &hours) == nil {
			if out[day] == nil {
				out[day] = map[bool]bool{}
			}
			out[day][meter] = hours
		}
	}
	return out
}

func requestsIn(report json.RawMessage) int {
	var r struct {
		Requests int `json:"requests"`
	}
	_ = json.Unmarshal(report, &r)
	return r.Requests
}

// storedDays returns the counted days of [from, to).
func (s *Server) storedDays(site int64, meter bool, from, to time.Time) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	rows, err := s.db.Query("SELECT day,report FROM analytics_days WHERE site_id=? AND meter=? AND day>=? AND day<?", site, meter, from.Format("2006-01-02"), to.Format("2006-01-02"))
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var day string
		var b []byte
		if rows.Scan(&day, &b) != nil {
			continue
		}
		gz, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			continue
		}
		if text, err := io.ReadAll(io.LimitReader(gz, 1<<20)); err == nil && json.Valid(text) {
			out[day] = text
		}
	}
	return out
}

// analyticsDays answers for a long period: the counted days, today from the
// log, and the same number of days before to compare with.
func (s *Server) analyticsDays(w http.ResponseWriter, r *http.Request, u *User, x *Site) {
	n, _ := strconv.Atoi(r.URL.Query().Get("days"))
	group := map[int]int{7: 1, 30: 1, 91: 1, 364: 7}[n]
	if group == 0 {
		apiError(w, 400, "bad_request")
		return
	}
	meter := r.URL.Query().Get("meter") == "1"
	now := nowLocal()
	today := midnight(now)
	live, err := s.countDay(r.Context(), u, x, today, now.Add(time.Second), []bool{meter})
	if err != nil {
		apiError(w, 502, "module_down")
		return
	}
	from := today.AddDate(0, 0, 1-2*n)
	stored := s.storedDays(x.ID, meter, from, today)
	in := struct {
		Start int64             `json:"start"`
		Group int               `json:"group"`
		Days  []json.RawMessage `json:"days"` // null: not counted
	}{Start: today.AddDate(0, 0, 1-n).Unix(), Group: group, Days: make([]json.RawMessage, 2*n)}
	for i := range in.Days[:2*n-1] {
		in.Days[i] = stored[from.AddDate(0, 0, i).Format("2006-01-02")]
	}
	in.Days[2*n-1] = live[0]
	report, err := s.moduleReport(r.Context(), u, "analytics", "/days", in)
	if err != nil {
		apiError(w, 502, "module_down")
		return
	}
	s.writeReport(w, u, x, "analytics", report)
}

type curveDay struct {
	Until  int             `json:"until"` // hours of today so far
	Report json.RawMessage `json:"report"`
}

// analyticsCurve answers for the attendance curve: any days that are kept, one
// by one and, for two weeks or less, by the hour. ?curve=2026-12-08&days=7&hours=1
func (s *Server) analyticsCurve(w http.ResponseWriter, r *http.Request, u *User, x *Site) {
	q := r.URL.Query()
	now := nowLocal()
	today := midnight(now)
	n, _ := strconv.Atoi(q.Get("days"))
	hours, meter := q.Get("hours") == "1", q.Get("meter") == "1"
	start, err := time.ParseInLocation("2006-01-02", q.Get("curve"), now.Location())
	// The browser may already have tomorrow.
	if err != nil || start.After(today.AddDate(0, 0, 1)) || start.Before(today.AddDate(0, 0, -analyticsKeep)) || n < 1 || n > 366 || hours && n > 14 {
		apiError(w, 400, "bad_request")
		return
	}
	stored := s.storedDays(x.ID, meter, start, start.AddDate(0, 0, n))
	days := make([]curveDay, n)
	for i := range days {
		at := start.AddDate(0, 0, i)
		days[i].Report = stored[at.Format("2006-01-02")]
		// Today is in no store, and yesterday may not be for its first hour.
		end := at.AddDate(0, 0, 1)
		switch {
		case at.Equal(today):
			days[i].Until, end = now.Hour()+1, now.Add(time.Second)
		case at.Equal(today.AddDate(0, 0, -1)) && days[i].Report == nil:
		default:
			continue
		}
		got, err := s.countDay(r.Context(), u, x, at, end, []bool{meter})
		if err != nil {
			apiError(w, 502, "module_down")
			return
		}
		days[i].Report = got[0]
	}
	points, err := s.moduleReport(r.Context(), u, "analytics", "/curve", map[string]any{"hours": hours, "meter": meter, "days": days})
	if err != nil {
		apiError(w, 502, "module_down")
		return
	}
	s.writeReport(w, u, x, "analytics", points)
}
