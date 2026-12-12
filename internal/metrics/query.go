package metrics

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Series is columnar data ready for a chart: every slice has the same length.
type Series struct {
	Range     string    `json:"range"`
	Step      int64     `json:"step"` // seconds between points
	TS        []int64   `json:"ts"`
	CPU       []float64 `json:"cpu"`
	MemUsed   []float64 `json:"mem_used"`
	MemCache  []float64 `json:"mem_cache"`
	MemTotal  float64   `json:"mem_total"`
	Load1     []float64 `json:"load1"`
	NetRx     []float64 `json:"net_rx"`
	NetTx     []float64 `json:"net_tx"`
	DiskRead  []float64 `json:"disk_read"`
	DiskWrite []float64 `json:"disk_write"`
}

// Ranges maps a range name to its span and bucket size.
var Ranges = map[string]struct {
	Span   time.Duration
	Bucket int64
}{
	"1h":  {time.Hour, 10},
	"24h": {24 * time.Hour, 300},
	"7d":  {7 * 24 * time.Hour, 1800},
	"30d": {30 * 24 * time.Hour, 7200},
}

// Query returns a series for one of the named ranges.
func (c *Collector) Query(ctx context.Context, rng string) (*Series, error) {
	r, ok := Ranges[rng]
	if !ok {
		return nil, fmt.Errorf("unknown range")
	}
	s := &Series{Range: rng, Step: r.Bucket}
	if rng == "1h" {
		for _, p := range c.Recent() {
			s.add(p.TS, p.CPU, float64(p.MemUsed), float64(p.MemCache), p.Load1, p.NetRx, p.NetTx, p.DiskRead, p.DiskWrite)
			s.MemTotal = float64(p.MemTotal)
		}
		return s, nil
	}
	from := time.Now().Add(-r.Span).Unix()
	rows, err := c.DB.QueryContext(ctx, `
		SELECT (ts / ?1) * ?1 AS b, AVG(cpu), AVG(mem_used), AVG(mem_cache), MAX(mem_total), AVG(load1),
		       AVG(net_rx), AVG(net_tx), AVG(disk_read), AVG(disk_write)
		FROM metrics WHERE ts >= ?2 GROUP BY b ORDER BY b`, r.Bucket, from)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var ts int64
		var cpu, mu, mc, mt, l1, rx, tx, dr, dw sql.NullFloat64
		if err := rows.Scan(&ts, &cpu, &mu, &mc, &mt, &l1, &rx, &tx, &dr, &dw); err != nil {
			return nil, err
		}
		s.add(ts, cpu.Float64, mu.Float64, mc.Float64, l1.Float64, rx.Float64, tx.Float64, dr.Float64, dw.Float64)
		if mt.Float64 > s.MemTotal {
			s.MemTotal = mt.Float64
		}
	}
	return s, rows.Err()
}

func (s *Series) add(ts int64, cpu, mu, mc, l1, rx, tx, dr, dw float64) {
	s.TS = append(s.TS, ts)
	s.CPU = append(s.CPU, round(cpu, 1))
	s.MemUsed = append(s.MemUsed, mu)
	s.MemCache = append(s.MemCache, mc)
	s.Load1 = append(s.Load1, round(l1, 2))
	s.NetRx = append(s.NetRx, round(rx, 0))
	s.NetTx = append(s.NetTx, round(tx, 0))
	s.DiskRead = append(s.DiskRead, round(dr, 0))
	s.DiskWrite = append(s.DiskWrite, round(dw, 0))
}

func round(v float64, places int) float64 {
	p := 1.0
	for i := 0; i < places; i++ {
		p *= 10
	}
	return float64(int64(v*p+0.5)) / p
}
