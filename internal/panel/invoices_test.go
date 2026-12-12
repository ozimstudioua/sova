package panel

import (
	"testing"
	"time"
)

func TestProrate(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		diff  int
		until time.Time
		want  int
	}{
		{30000, now.AddDate(0, 1, 0), 30000}, // a month left: the whole difference
		{30000, now.Add(15 * 24 * time.Hour), 14800},
		{30000, now.AddDate(0, 3, 0), 90000},
		{30000, now.Add(-time.Hour), 0},
		{-100, now.AddDate(0, 1, 0), 0},
	} {
		if got := prorate(c.diff, c.until.Unix()); got != c.want {
			t.Errorf("prorate(%d, %v) = %d, want %d", c.diff, c.until.Sub(now).Round(time.Hour), got, c.want)
		}
	}
}
