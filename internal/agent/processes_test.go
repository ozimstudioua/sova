package agent

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestReadProcesses(t *testing.T) {
	root := t.TempDir()
	put := func(name, text string) {
		t.Helper()
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	proc := func(pid, comm, ppid, flags, cgroup, cmdline string) {
		put(pid+"/stat", pid+" ("+comm+") S "+ppid+" 1 1 0 -1 "+flags+" 1 2 3 4 70 30 8 4 20 5 3 0 9000 1 1 1\n")
		put(pid+"/status", "Name:\tx\nUid:\t33\t33\t33\t33\nVmRSS:\t  100 kB\nRssFile:\t 30 kB\nRssShmem:\t 10 kB\nVmSwap:\t 4 kB\n")
		put(pid+"/io", "rchar: 1\nread_bytes: 4096\nwrite_bytes: 8192\ncancelled_write_bytes: 0\n")
		put(pid+"/cgroup", cgroup+"\n")
		put(pid+"/cmdline", cmdline)
	}
	id := strings.Repeat("ab", 32)
	put("uptime", "123.45 200.00\n")
	put("loadavg", "0.50 0.40 0.30 1/200 999\n")
	put("stat", "cpu  1 1 1 1 1 1 1 1 0 0\ncpu0 10 5 20 100 7 1 2 3 0 0\nintr 5\n")
	put("meminfo", "MemTotal: 1000 kB\nMemFree: 100 kB\nBuffers: 10 kB\nCached: 200 kB\nShmem: 50 kB\nSReclaimable: 5 kB\nSwapTotal: 0 kB\nSwapFree: 0 kB\n")
	proc("1", "systemd", "0", "4194560", "0::/init.scope", "/sbin/init\x00")
	proc("2", "kthreadd", "0", "2129984", "0::/", "")
	proc("100", "nginx", "1", "4194560", "0::/system.slice/nginx.service", "nginx: master process\x00")
	proc("101", "nginx", "100", "4194560", "0::/system.slice/nginx.service", "nginx: worker process\x00")
	proc("200", "php-fpm8.3", "199", "4194560", `0::/sova.slice/sova-my\x2dshop.slice/sova-php8.3-my-shop.service`, "php-fpm: pool sova-site-12\x00")
	proc("300", "odd) (name", "1", "4194560", "0::/system.slice/docker-"+id+".scope", "app\x00--password=secret\x00")
	proc("400", "python3", "1", "4194560", "12:cpu:/x\n1:name=systemd:/system.slice/mine.service\n0::/", "/usr/bin/python3\x00/srv/bot.py\x00--token=secret\x00")
	proc("500", "mariadbd", "1", "4194560", "0::/system.slice/mariadb.service", "mariadbd\x00")

	out := readProcesses(root, map[string]string{"33": "www-data"}, false)
	if out.At != 123.45 || out.Load != [3]float64{.5, .4, .3} || out.Kernel != 1 || len(out.List) != 7 || out.MemCache != 165<<10 {
		t.Fatalf("%+v", out)
	}
	if c := out.Cores; len(c) != 1 || c[0] != (CPUTime{User: 15, System: 23, Wait: 7, Steal: 3, Total: 148}) {
		t.Fatalf("%+v", c)
	}
	got := map[int]Process{}
	for _, p := range out.List {
		got[p.PID] = p
	}
	if p := got[200]; p.CPU != 100 || p.Ended != 12 || p.Mem != 100<<10 || p.Shared != 40<<10 || p.Swap != 4<<10 || p.Read != 4096 || p.Write != 8192 || p.Nice != 5 || p.Threads != 3 || p.Start != 9000 || p.User != "www-data" {
		t.Fatalf("%+v", p)
	}
	for pid, want := range map[int][4]string{ // kind, guard, owner, name
		1:   {"system", "system", "", "systemd"},
		100: {"web", "service", "", "nginx"},
		101: {"web", "", "", "nginx"},
		200: {"site", "", "my-shop", "php-fpm8.3"},
		300: {"docker", "", "", "odd) (name"},
		400: {"system", "", "", "python3 bot.py"},
		500: {"db", "service", "", "mariadbd"},
	} {
		p := got[pid]
		if have := [4]string{p.Kind, p.Guard, p.Owner, p.Name}; have != want {
			t.Errorf("%d: %v, want %v", pid, have, want)
		}
	}
	if got[200].Site != 12 || got[300].Docker != id || got[400].Unit != "mine.service" {
		t.Errorf("%+v", got)
	}
	if b, _ := json.Marshal(out); strings.Contains(string(b), "secret") {
		t.Error("the list gives away a command line")
	}
	if n := len(readProcesses(root, nil, true).List); n != 8 {
		t.Error("kernel threads", n)
	}
}

func TestProcessAction(t *testing.T) {
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	defer cmd.Process.Kill()
	p, _, ok := readProcess("/proc", cmd.Process.Pid, nil)
	for i := 0; ok && p.Name != "sleep" && i < 100; i++ { // still becoming sleep
		time.Sleep(10 * time.Millisecond)
		p, _, ok = readProcess("/proc", cmd.Process.Pid, nil)
	}
	if !ok {
		t.Fatal("not read")
	}
	do := func(action string, ref ProcessRef) ProcessActionResult {
		t.Helper()
		raw, _ := json.Marshal(ProcessActionParams{Action: action, List: []ProcessRef{ref}})
		res, err := handleProcessAction(context.Background(), raw)
		if err != nil {
			t.Fatal(action, err)
		}
		return res.(ProcessActionResult)
	}
	ref := ProcessRef{p.PID, p.Start}
	raw, _ := json.Marshal(ref)
	for i := 0; ; i++ { // the command line appears a moment after the start
		x, err := handleProcessInfo(context.Background(), raw)
		if err == nil && x.(ProcessInfo).Command == "sleep 60" {
			break
		}
		if err != nil || i > 100 {
			t.Fatal(x, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	// A number that has passed to another process touches nobody.
	if r := do("kill", ProcessRef{p.PID, p.Start + 1}); r.Gone != 1 || len(r.Done) != 0 {
		t.Fatal(r)
	}
	if self, _, _ := readProcess("/proc", os.Getpid(), nil); do("kill", ProcessRef{self.PID, self.Start}).Guarded != 1 {
		t.Fatal("ended itself")
	}
	if p.Guard != "" {
		t.Skip("tests run inside a guarded service")
	}
	state := func(want string) {
		t.Helper()
		for i := 0; ; i++ {
			q, _, _ := readProcess("/proc", p.PID, nil)
			if q.State == want {
				return
			}
			if i > 100 {
				t.Fatal("state", q.State, "want", want)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	do("stop", ref)
	state("T")
	do("cont", ref)
	state("S")
	do("slow", ref)
	if q, _, _ := readProcess("/proc", p.PID, nil); q.Nice < 10 {
		t.Fatal("nice", q.Nice)
	}
	if r := do("term", ref); len(r.Done) != 1 || r.Done[0] != "sleep ("+strconv.Itoa(p.PID)+")" {
		t.Fatal(r)
	}
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("still runs")
	}
	if ws := cmd.ProcessState.Sys().(syscall.WaitStatus); ws.Signal() != syscall.SIGTERM {
		t.Fatal(ws)
	}
	for _, bad := range []string{`{"action":"hup","list":[{"pid":5,"start":1}]}`, `{"action":"kill","list":[]}`, `{"action":"kill","list":[{"pid":-1,"start":1}]}`, `{"action":"kill","list":[{"pid":0,"start":1}]}`} {
		if _, err := handleProcessAction(context.Background(), json.RawMessage(bad)); err == nil {
			t.Error("accepted", bad)
		}
	}
}
