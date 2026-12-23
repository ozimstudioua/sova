package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// The list of processes for the module's page. The agent only reads counters
// and keeps nothing between requests: whoever asks twice works out the load
// from the difference, so several open pages do not disturb each other.

// Process is one process. CPU is in clock ticks since it started (100 a second
// on every architecture the panel is built for), memory and disk in bytes.
type Process struct {
	PID     int    `json:"pid"`
	PPID    int    `json:"ppid"`
	Start   uint64 `json:"start"` // ticks after boot: tells a process from a later one with its number
	Name    string `json:"name"`
	State   string `json:"state"`
	User    string `json:"user"`
	Owner   string `json:"owner,omitempty"` // the site owner whose slice it runs in
	Site    int64  `json:"site,omitempty"`  // the site whose PHP pool it serves
	Unit    string `json:"unit,omitempty"`
	Docker  string `json:"docker,omitempty"` // the container's name, or the start of its number
	App     string `json:"app,omitempty"`    // the panel's Docker application
	Kind    string `json:"kind"`
	Guard   string `json:"guard,omitempty"` // why it may not be touched
	CPU     uint64 `json:"cpu"`
	Ended   uint64 `json:"child_cpu,omitempty"` // CPU of its children that have ended
	Mem     uint64 `json:"mem"`
	Shared  uint64 `json:"shared,omitempty"` // the part of Mem that others may count too
	Swap    uint64 `json:"swap,omitempty"`
	Read    uint64 `json:"read,omitempty"`
	Write   uint64 `json:"write,omitempty"`
	Threads int    `json:"threads"`
	Nice    int    `json:"nice,omitempty"`
}

// CPUTime is what one core has spent since boot, in ticks.
type CPUTime struct {
	User   uint64 `json:"user"`
	System uint64 `json:"system"`
	Wait   uint64 `json:"wait"`
	Steal  uint64 `json:"steal"`
	Total  uint64 `json:"total"`
}

// Processes is one look at the server.
type Processes struct {
	At        float64    `json:"at"` // seconds after boot: not moved by a change of the clock
	Load      [3]float64 `json:"load"`
	Cores     []CPUTime  `json:"cores"`
	MemTotal  uint64     `json:"mem_total"`
	MemFree   uint64     `json:"mem_free"`
	MemCache  uint64     `json:"mem_cache"`
	SwapTotal uint64     `json:"swap_total"`
	SwapFree  uint64     `json:"swap_free"`
	Kernel    int        `json:"kernel"` // kernel threads, listed only on request
	List      []Process  `json:"list"`
}

type ProcessesParams struct {
	Kernel bool `json:"kernel,omitempty"`
}

func handleProcesses(ctx context.Context, params json.RawMessage) (any, error) {
	var p ProcessesParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	out := readProcesses("/proc", userNames("/etc/passwd"), p.Kernel)
	nameContainers(ctx, out.List)
	return out, nil
}

func readProcesses(root string, users map[string]string, kernel bool) Processes {
	out := Processes{List: []Process{}, Cores: []CPUTime{}}
	if b, err := os.ReadFile(root + "/uptime"); err == nil {
		out.At, _ = strconv.ParseFloat(strings.Fields(string(b) + " 0")[0], 64)
	}
	if b, err := os.ReadFile(root + "/loadavg"); err == nil {
		for i, f := range strings.Fields(string(b)) {
			if i < 3 {
				out.Load[i], _ = strconv.ParseFloat(f, 64)
			}
		}
	}
	if b, err := os.ReadFile(root + "/stat"); err == nil {
		out.Cores = cpuTimes(string(b))
	}
	if b, err := os.ReadFile(root + "/meminfo"); err == nil {
		m := kbFields(string(b))
		out.MemTotal, out.MemFree = m["MemTotal"], m["MemFree"]
		out.SwapTotal, out.SwapFree = m["SwapTotal"], m["SwapFree"]
		out.MemCache = m["Buffers"] + m["Cached"] + m["SReclaimable"]
		out.MemCache -= min(out.MemCache, m["Shmem"]) // counted as cache, but in use
	}
	dirs, _ := os.ReadDir(root)
	for _, d := range dirs {
		pid, err := strconv.Atoi(d.Name())
		if err != nil {
			continue
		}
		p, isKernel, ok := readProcess(root, pid, users)
		if !ok {
			continue // ended meanwhile
		}
		if isKernel {
			out.Kernel++
			if !kernel {
				continue
			}
		}
		out.List = append(out.List, p)
	}
	return out
}

func cpuTimes(stat string) []CPUTime {
	out := []CPUTime{}
	for _, l := range strings.Split(stat, "\n") {
		f := strings.Fields(l)
		if len(f) < 9 || !strings.HasPrefix(f[0], "cpu") || f[0] == "cpu" {
			continue
		}
		var v [8]uint64 // user nice system idle iowait irq softirq steal
		var c CPUTime
		for i := range v {
			v[i], _ = strconv.ParseUint(f[i+1], 10, 64)
			c.Total += v[i]
		}
		c.User, c.System, c.Wait, c.Steal = v[0]+v[1], v[2]+v[5]+v[6], v[4], v[7]
		out = append(out, c)
	}
	return out
}

// kbFields reads "Name:   123 kB" lines, in bytes.
func kbFields(s string) map[string]uint64 {
	m := map[string]uint64{}
	for _, l := range strings.Split(s, "\n") {
		k, v, _ := strings.Cut(l, ":")
		if f := strings.Fields(v); len(f) == 2 && f[1] == "kB" {
			n, _ := strconv.ParseUint(f[0], 10, 64)
			m[k] = n << 10
		}
	}
	return m
}

type procStat struct {
	name, state   string
	ppid          int
	kernel        bool
	cpu, start    uint64
	ended         uint64
	nice, threads int
}

// parseStat reads /proc/PID/stat. The name stands in brackets and may itself
// hold spaces and brackets, so the fields are counted from the last one.
func parseStat(s string) (st procStat, ok bool) {
	a, b := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
	if a < 0 || b < a {
		return st, false
	}
	f := strings.Fields(s[b+1:])
	if len(f) < 20 {
		return st, false
	}
	st.name, st.state = s[a+1:b], f[0]
	st.ppid, _ = strconv.Atoi(f[1])
	flags, _ := strconv.ParseUint(f[6], 10, 64)
	st.kernel = flags&0x00200000 != 0 // PF_KTHREAD
	user, _ := strconv.ParseUint(f[11], 10, 64)
	system, _ := strconv.ParseUint(f[12], 10, 64)
	st.cpu = user + system
	user, _ = strconv.ParseUint(f[13], 10, 64)
	system, _ = strconv.ParseUint(f[14], 10, 64)
	st.ended = user + system
	st.nice, _ = strconv.Atoi(f[16])
	st.threads, _ = strconv.Atoi(f[17])
	st.start, _ = strconv.ParseUint(f[19], 10, 64)
	return st, true
}

var (
	sitePoolRe     = regexp.MustCompile(`^php-fpm: pool sova-site-(\d+)`)
	cgroupDockerRe = regexp.MustCompile(`docker[-/]([0-9a-f]{64})`)
	scriptRe       = regexp.MustCompile(`^(node|nodejs|python[\d.]*|perl|php[\d.]*|ruby[\d.]*|bash|sh|dash)$`)
)

func readProcess(root string, pid int, users map[string]string) (p Process, kernel, ok bool) {
	dir := filepath.Join(root, strconv.Itoa(pid))
	b, err := os.ReadFile(dir + "/stat")
	if err != nil {
		return p, false, false
	}
	st, ok := parseStat(string(b))
	if !ok {
		return p, false, false
	}
	p = Process{PID: pid, PPID: st.ppid, Start: st.start, Name: st.name, State: st.state, CPU: st.cpu, Ended: st.ended, Nice: st.nice, Threads: st.threads}
	b, err = os.ReadFile(dir + "/status")
	if err != nil {
		return p, false, false
	}
	status := string(b)
	if _, rest, ok := strings.Cut(status, "\nUid:"); ok {
		if f := strings.Fields(rest); len(f) > 1 {
			p.User = f[1] // the effective one
			if name := users[p.User]; name != "" {
				p.User = name
			}
		}
	}
	if st.kernel {
		p.Kind, p.Guard = "kernel", "kernel"
		return p, true, true
	}
	mem := kbFields(status)
	p.Mem, p.Shared, p.Swap = mem["VmRSS"], mem["RssFile"]+mem["RssShmem"], mem["VmSwap"]
	if b, err := os.ReadFile(dir + "/io"); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			k, v, _ := strings.Cut(l, ": ")
			n, _ := strconv.ParseUint(v, 10, 64)
			switch k {
			case "read_bytes":
				p.Read = n
			case "write_bytes":
				p.Write = n
			}
		}
	}
	if b, err := os.ReadFile(dir + "/cgroup"); err == nil {
		p.place(string(b))
	}
	// Command lines may hold passwords, so the list takes only what it needs
	// from them: whose PHP pool it is, and the file an interpreter runs.
	if strings.HasPrefix(p.Name, "php-fpm") {
		if b, err := os.ReadFile(dir + "/cmdline"); err == nil {
			if m := sitePoolRe.FindSubmatch(b); m != nil {
				p.Site, _ = strconv.ParseInt(string(m[1]), 10, 64)
			}
		}
	} else if b, err := os.ReadFile(dir + "/cmdline"); err == nil {
		args := strings.Split(string(b), "\x00")
		if prog := strings.TrimPrefix(filepath.Base(args[0]), "-"); scriptRe.MatchString(prog) && len(args) > 1 {
			if a := args[1]; a != "" && !strings.HasPrefix(a, "-") && len(a) < 300 && !strings.ContainsAny(a, " \n") {
				p.Name = prog + " " + filepath.Base(a)
			}
		}
	}
	p.Kind, p.Guard = p.kind(), p.guard(st.name)
	return p, false, true
}

// place reads the control group: which service, whose slice, what container.
func (p *Process) place(cgroup string) {
	path := ""
	for _, l := range strings.Split(cgroup, "\n") {
		if v, ok := strings.CutPrefix(l, "0::"); ok && path == "" {
			path = v
		}
		// The older layout keeps systemd's own tree apart.
		if _, v, ok := strings.Cut(l, ":name=systemd:"); ok {
			path = v
		}
	}
	if m := cgroupDockerRe.FindStringSubmatch(path); m != nil {
		p.Docker = m[1]
		return
	}
	for _, part := range strings.Split(path, "/") {
		if strings.HasSuffix(part, ".service") || strings.HasSuffix(part, ".scope") {
			p.Unit = part
		}
		if v, ok := strings.CutPrefix(part, "sova-"); ok && strings.HasSuffix(v, ".slice") {
			p.Owner = strings.ReplaceAll(strings.TrimSuffix(v, ".slice"), `\x2d`, "-")
		}
	}
}

var procKinds = []struct {
	kind string
	re   *regexp.Regexp
}{
	{"db", regexp.MustCompile(`^(mariadb|mysql|postgresql|redis|memcached|mongod|valkey)`)},
	{"web", regexp.MustCompile(`^(nginx|apache2|php\d)`)},
	{"mail", regexp.MustCompile(`^(postfix|dovecot|rspamd|exim4|clamav|unbound|opendkim)`)},
	{"panel", regexp.MustCompile(`^sova-`)},
	{"user", regexp.MustCompile(`^(session-|user@)`)},
}

func (p *Process) kind() string {
	switch {
	case p.Docker != "":
		return "docker"
	case p.Owner != "" || p.Site != 0:
		return "site"
	}
	for _, k := range procKinds {
		if k.re.MatchString(p.Unit) {
			return k.kind
		}
	}
	return "system"
}

var (
	// Whole services where one lost process costs the server or its data.
	guardedRe = regexp.MustCompile(`^(systemd-|dbus|polkit|getty@|serial-getty@|networking|NetworkManager|networkd-|ssh\.|sshd\.|docker\.|containerd\.|sova-panel\.|sova-update|sova-reboot|multipathd|lvm2-|mdmonitor)`)
	dbUnitRe  = regexp.MustCompile(`^(mariadb|mysql|postgresql)`)
	ownFPMRe  = regexp.MustCompile(`^sova-php[\d.]+-`)
	// An interrupted one leaves the system's packages half installed.
	guardedNames = map[string]bool{"systemd": true, "(sd-pam)": true, "dpkg": true, "apt": true, "apt-get": true, "unattended-upgr": true}
)

// guard says why a process may not be ended or paused, "" when it may:
// "system" is what the server or the way into it stands on, "service" is a
// service's main process, to be restarted as a service.
func (p *Process) guard(comm string) string {
	if p.PID == 1 || p.PID == os.Getpid() {
		return "system"
	}
	if p.Docker != "" {
		return ""
	}
	if guardedNames[comm] || guardedRe.MatchString(p.Unit) {
		return "system"
	}
	if dbUnitRe.MatchString(p.Unit) {
		return "service"
	}
	if p.PPID == 1 {
		if _, _, ok := match(p.Unit); ok || ownFPMRe.MatchString(p.Unit) {
			return "service"
		}
	}
	return ""
}

func userNames(passwd string) map[string]string {
	m := map[string]string{}
	b, _ := os.ReadFile(passwd)
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Split(l, ":"); len(f) > 2 && m[f[2]] == "" {
			m[f[2]] = f[0]
		}
	}
	return m
}

// Names of containers, asked again only when a new one is met.
var containerNames struct {
	sync.Mutex
	at    time.Time
	names map[string]DockerContainer
}

func nameContainers(ctx context.Context, list []Process) {
	c := &containerNames
	c.Lock()
	defer c.Unlock()
	for i := range list {
		p := &list[i]
		if p.Docker == "" {
			continue
		}
		x, ok := c.names[p.Docker]
		if !ok && time.Since(c.at) > 15*time.Second {
			c.at = time.Now()
			short, cancel := context.WithTimeout(ctx, 3*time.Second)
			if all, err := dockerContainers(short); err == nil {
				c.names = map[string]DockerContainer{}
				for _, x := range all {
					c.names[x.ID] = x
				}
			}
			cancel()
			x, ok = c.names[p.Docker]
		}
		if ok {
			p.Docker, p.App = x.Name, x.App
		} else {
			p.Docker = p.Docker[:12]
		}
	}
}

// ProcessRef names a process for sure: a number alone may by now belong to
// another one.
type ProcessRef struct {
	PID   int    `json:"pid"`
	Start uint64 `json:"start"`
}

type ProcessInfo struct {
	Command string `json:"command"`
	Exe     string `json:"exe"`
	Dir     string `json:"dir"`
	Files   int    `json:"files"` // open files and connections
}

var errProcessGone = errors.New("process ended")

func sameProcess(ref ProcessRef) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(ref.PID) + "/stat")
	if err != nil {
		return false
	}
	st, ok := parseStat(string(b))
	return ok && st.start == ref.Start && st.state != "Z"
}

func handleProcessInfo(_ context.Context, params json.RawMessage) (any, error) {
	var ref ProcessRef
	if err := decode(params, &ref); err != nil {
		return nil, err
	}
	dir := "/proc/" + strconv.Itoa(ref.PID)
	b, _ := os.ReadFile(dir + "/cmdline")
	if len(b) > 16<<10 {
		b = b[:16<<10]
	}
	x := ProcessInfo{Command: strings.TrimSpace(strings.ToValidUTF8(strings.ReplaceAll(string(b), "\x00", " "), "?"))}
	x.Exe, _ = os.Readlink(dir + "/exe")
	x.Dir, _ = os.Readlink(dir + "/cwd")
	files, _ := os.ReadDir(dir + "/fd")
	x.Files = len(files)
	if !sameProcess(ref) { // after reading: what was read is this process's
		return nil, errProcessGone
	}
	return x, nil
}

type ProcessActionParams struct {
	Action string       `json:"action"`
	List   []ProcessRef `json:"list"`
}

// ProcessActionResult counts what became of the asked processes.
type ProcessActionResult struct {
	Done    []string `json:"done"`    // name (number)
	Gone    int      `json:"gone"`    // had already ended
	Guarded int      `json:"guarded"` // may not be touched
	Failed  int      `json:"failed"`
}

var processSignals = map[string]syscall.Signal{"term": syscall.SIGTERM, "kill": syscall.SIGKILL, "stop": syscall.SIGSTOP, "cont": syscall.SIGCONT}
var processNice = map[string]int{"slow": 10, "normal": 0}

func handleProcessAction(_ context.Context, params json.RawMessage) (any, error) {
	var in ProcessActionParams
	if err := decode(params, &in); err != nil {
		return nil, err
	}
	sig, signal := processSignals[in.Action]
	nice, renice := processNice[in.Action]
	if !signal && !renice || len(in.List) == 0 || len(in.List) > 200 {
		return nil, errors.New("bad process action")
	}
	res := ProcessActionResult{Done: []string{}}
	for _, ref := range in.List {
		if ref.PID < 1 { // 0 and below mean whole groups to the system
			return nil, errors.New("bad process number")
		}
	}
	for _, ref := range in.List {
		// The handle is taken first: if the process still is the asked one
		// after that, the handle is of it, whatever the number means later.
		h, err := os.FindProcess(ref.PID)
		if err != nil || !sameProcess(ref) {
			res.Gone++
			continue
		}
		p, _, ok := readProcess("/proc", ref.PID, nil)
		switch {
		case !ok:
			res.Gone++
		case p.Guard != "":
			res.Guarded++
		default:
			if signal {
				err = h.Signal(sig)
			} else {
				err = setNice(ref, nice)
			}
			if errors.Is(err, os.ErrProcessDone) || errors.Is(err, errProcessGone) {
				res.Gone++
			} else if err != nil {
				res.Failed++
			} else {
				res.Done = append(res.Done, p.Name+" ("+strconv.Itoa(ref.PID)+")")
			}
		}
		_ = h.Release()
	}
	return res, nil
}

// setNice changes every thread: the system keeps the priority of each apart.
func setNice(ref ProcessRef, nice int) error {
	tasks, err := os.ReadDir("/proc/" + strconv.Itoa(ref.PID) + "/task")
	if err != nil || !sameProcess(ref) {
		return errProcessGone
	}
	done := false
	for _, t := range tasks {
		tid, _ := strconv.Atoi(t.Name())
		if tid < 1 {
			continue
		}
		if e := syscall.Setpriority(syscall.PRIO_PROCESS, tid, nice); e == nil {
			done = true
		} else if e != syscall.ESRCH {
			err = e
		}
	}
	if !done && err == nil {
		err = errProcessGone
	}
	return err
}
