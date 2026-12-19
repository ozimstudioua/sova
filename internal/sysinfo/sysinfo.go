// Package sysinfo reports static facts about the host and its disks.
package sysinfo

import (
	"bufio"
	"net"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

// Info describes the host.
type Info struct {
	Hostname string   `json:"hostname"`
	OS       string   `json:"os"`
	Kernel   string   `json:"kernel"`
	Arch     string   `json:"arch"`
	CPUModel string   `json:"cpu_model"`
	Cores    int      `json:"cores"`
	Uptime   int64    `json:"uptime"` // seconds
	IPs      []string `json:"ips"`
	Disks    []Disk   `json:"disks"`
}

// Disk is one mounted file system.
type Disk struct {
	Mount string `json:"mount"`
	FS    string `json:"fs"`
	Total uint64 `json:"total"`
	Used  uint64 `json:"used"`
	Free  uint64 `json:"free"`
	// Inode usage matters: a disk can be "full" with free bytes.
	InodesTotal uint64 `json:"inodes_total"`
	InodesUsed  uint64 `json:"inodes_used"`
}

// Collect gathers Info. It never fails: unknown fields stay empty.
func Collect() Info {
	in := Info{Arch: runtime.GOARCH, Cores: runtime.NumCPU()}
	in.Hostname = Hostname()
	in.OS = osRelease()
	if b, err := os.ReadFile("/proc/sys/kernel/osrelease"); err == nil {
		in.Kernel = strings.TrimSpace(string(b))
	}
	if b, err := os.ReadFile("/proc/uptime"); err == nil {
		if f := strings.Fields(string(b)); len(f) > 0 {
			v, _ := strconv.ParseFloat(f[0], 64)
			in.Uptime = int64(v)
		}
	}
	in.CPUModel = cpuModel()
	in.IPs = ips()
	in.Disks = Disks()
	return in
}

// Hostname is the server's name as it is now. The panel runs in its own
// host name namespace (ProtectHostname), where os.Hostname keeps the name
// the server had when the panel started: a rename made since would go
// unseen until a restart. /etc/hostname is what the rename wrote.
func Hostname() string {
	if b, err := os.ReadFile("/etc/hostname"); err == nil {
		if f := strings.Fields(string(b)); len(f) > 0 && !strings.HasPrefix(f[0], "#") {
			return f[0]
		}
	}
	h, _ := os.Hostname()
	return h
}

func osRelease() string {
	f, err := os.Open("/etc/os-release")
	if err != nil {
		return runtime.GOOS
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "PRETTY_NAME="); ok {
			return strings.Trim(v, `"'`)
		}
	}
	return runtime.GOOS
}

func cpuModel() string {
	f, err := os.Open("/proc/cpuinfo")
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if ok && strings.TrimSpace(k) == "model name" {
			return strings.Join(strings.Fields(v), " ")
		}
	}
	return ""
}

func ips() []string {
	var out []string
	ifaces, _ := net.Interfaces()
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		if strings.HasPrefix(ifc.Name, "docker") || strings.HasPrefix(ifc.Name, "veth") || strings.HasPrefix(ifc.Name, "br-") {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok || !ipn.IP.IsGlobalUnicast() {
				continue
			}
			out = append(out, ipn.IP.String())
		}
	}
	return out
}

var realFS = map[string]bool{"ext2": true, "ext3": true, "ext4": true, "xfs": true, "btrfs": true, "zfs": true, "f2fs": true, "jfs": true, "reiserfs": true, "vfat": false}

// Disks lists real mounted file systems, one per device.
func Disks() []Disk {
	f, err := os.Open("/proc/self/mounts")
	if err != nil {
		return nil
	}
	defer f.Close()
	seen := map[string]bool{}
	var out []Disk
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 3 || !realFS[fields[2]] {
			continue
		}
		dev, mount := fields[0], unescape(fields[1])
		if seen[dev] || strings.HasPrefix(mount, "/snap/") {
			continue
		}
		var st syscall.Statfs_t
		if err := syscall.Statfs(mount, &st); err != nil {
			continue
		}
		seen[dev] = true
		bs := uint64(st.Bsize)
		d := Disk{
			Mount: mount, FS: fields[2],
			Total: st.Blocks * bs, Free: st.Bavail * bs,
			InodesTotal: st.Files, InodesUsed: st.Files - st.Ffree,
		}
		d.Used = (st.Blocks - st.Bfree) * bs
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Mount < out[j].Mount })
	return out
}

// unescape decodes the octal escapes /proc/mounts uses for spaces etc.
func unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
