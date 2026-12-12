package panel

import (
	"sync/atomic"
	"time"
)

// The server's time zone may be changed while the panel runs (Server
// settings). time.Local is read by every goroutine and must not be written
// to, so dates people see or that follow the calendar are made here.
var serverZone atomic.Pointer[time.Location]

func localZone() *time.Location {
	if l := serverZone.Load(); l != nil {
		return l
	}
	return time.Local
}

func nowLocal() time.Time { return time.Now().In(localZone()) }

func unixLocal(ts int64) time.Time { return time.Unix(ts, 0).In(localZone()) }
