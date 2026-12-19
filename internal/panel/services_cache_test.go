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

// A failed fetch keeps the last good list; a page closed during a fetch
// leaves nothing in the cache.
func TestServicesKeepGoodList(t *testing.T) {
	s := testServer(t)
	f := withAgent(t, s)
	f.data = map[string]any{"service.list": []agent.Service{{Unit: "nginx.service", Active: "active"}}}
	if list, err := s.services(context.Background(), true); err != nil || len(list) != 1 {
		t.Fatal(list, err)
	}
	f.mu.Lock()
	f.fail["service.list"] = "systemctl: timeout"
	f.mu.Unlock()
	if _, err := s.services(context.Background(), true); err == nil {
		t.Fatal("the failure itself is told to who asked fresh")
	}
	if list, err := s.services(context.Background(), false); err != nil || len(list) != 1 {
		t.Fatal("the good list went", list, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _ = s.services(ctx, true)
	if list, err := s.services(context.Background(), false); err != nil || len(list) != 1 {
		t.Fatal(list, err)
	}
}

// A fetch that began before another and ends after it does not bring the
// older list back.
func TestServicesOlderFetchLoses(t *testing.T) {
	s := testServer(t)
	f := withAgent(t, s)
	release := make(chan struct{})
	first := true
	f.on = func(action string, _ []byte) {
		f.mu.Lock()
		slow := first
		first = false
		f.data = map[string]any{"service.list": []agent.Service{{Unit: "nginx.service", Active: "active"}}}
		f.mu.Unlock()
		if slow {
			<-release
		}
	}
	f.mu.Lock()
	f.data = map[string]any{"service.list": []agent.Service{{Unit: "nginx.service", Active: "failed"}}}
	f.mu.Unlock()
	done := make(chan struct{})
	go func() { _, _ = s.services(context.Background(), true); close(done) }()
	for len(f.all("service.list")) == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	if list, err := s.services(context.Background(), true); err != nil || list[0].Active != "active" {
		t.Fatal(list, err)
	}
	close(release)
	<-done
	s.svcMu.Lock()
	defer s.svcMu.Unlock()
	if s.svcCache[0].Active != "active" {
		t.Fatal("an older fetch replaced the list")
	}
}

// Pages that open together before there is any list make one fetch.
func TestServicesColdStartOneFetch(t *testing.T) {
	s := testServer(t)
	f := withAgent(t, s)
	f.data = map[string]any{"service.list": []agent.Service{{Unit: "nginx.service", Active: "active"}}}
	f.on = func(string, []byte) { time.Sleep(100 * time.Millisecond) }
	errs := make(chan error, 5)
	for range 5 {
		go func() { _, err := s.services(context.Background(), false); errs <- err }()
	}
	for range 5 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if n := len(f.all("service.list")); n != 1 {
		t.Fatal("fetched", n, "times")
	}
}
