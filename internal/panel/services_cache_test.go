package panel

import (
	"context"
	"testing"
	"time"

	"sova/internal/agent"
)

// An old list of services is given at once, and one fetch of a new one
// runs in the background, however many pages ask meanwhile.
func TestServicesStaleWhileFetching(t *testing.T) {
	s := testServer(t)
	f := withAgent(t, s)
	f.data = map[string]any{"service.list": []agent.Service{{Unit: "nginx.service", Name: "nginx", Active: "active"}}}
	s.svcCache, s.svcAt = []agent.Service{{Unit: "nginx.service", Name: "nginx", Active: "failed"}}, time.Now().Add(-time.Minute)
	for range 5 {
		list, err := s.services(context.Background(), false)
		if err != nil || len(list) != 1 || list[0].Active != "failed" {
			t.Fatal(list, err)
		}
	}
	for i := 0; ; i++ {
		s.svcMu.Lock()
		done := !s.svcBusy && s.svcCache[0].Active == "active"
		s.svcMu.Unlock()
		if done {
			break
		}
		if i > 200 {
			t.Fatal("not refreshed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if n := len(f.all("service.list")); n != 1 {
		t.Fatal("fetched", n, "times")
	}
}
