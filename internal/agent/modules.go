package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"sova/internal/buildinfo"
	"sova/internal/update"
)

// Panel modules run apart from the panel: each is a program of its own with a
// throwaway system user and a socket only the panel may use. A module has no
// way to the agent; what it does on the server goes through the panel's API in
// the administrator's browser. The units are written here and not taken from
// the package. Settings stay in /var/lib/private/sova-module-NAME after removal.

const (
	// ModulesDir holds the installed modules, one folder each.
	ModulesDir = "/usr/local/lib/sova-modules"
)

// ModuleSocket is where a module answers the panel.
func ModuleSocket(name string) string { return "/run/sova-modules/" + name + ".sock" }

// ModuleInfo is a package's module.json.
type ModuleInfo struct {
	Name     string `json:"name"`
	Version  string `json:"version"`
	MinPanel string `json:"min_panel"`
	// Clients: the module tells administrators from clients (X-Sova-Role) and
	// keeps apart what is theirs. Without it only administrators get to it.
	Clients bool `json:"clients"`
	// Only of a local module: its name in the menu by language, and what it may
	// do beyond the standard unit (moduleService). User is an existing user it
	// runs as, in place of a temporary one.
	Title  map[string]string `json:"title,omitempty"`
	Access []string          `json:"access,omitempty"`
	User   string            `json:"user,omitempty"`
}

type ModuleParams struct {
	Name    string `json:"name"`
	Panel   string `json:"panel"`
	Version string `json:"version"`
	Remove  bool   `json:"remove"`
}

// ReadModule reads the module.json in a folder.
func ReadModule(dir string) (ModuleInfo, error) {
	var m ModuleInfo
	b, err := os.ReadFile(filepath.Join(dir, "module.json"))
	if err != nil {
		return m, err
	}
	return m, json.Unmarshal(b, &m)
}

const moduleSocketUnit = `[Unit]
Description=SOVA module %[1]s (socket)

[Socket]
ListenStream=/run/sova-modules/%[1]s.sock
SocketUser=root
SocketGroup=sova
SocketMode=0660
DirectoryMode=0755

[Install]
WantedBy=sockets.target
`

const moduleServiceUnit = `[Unit]
Description=SOVA module %[1]s
Requires=sova-module-%[1]s.socket
After=network-online.target sova-module-%[1]s.socket
Wants=network-online.target

[Service]
Type=simple
ExecStart=/usr/local/lib/sova-modules/%[1]s/run
Restart=on-failure
RestartSec=2
%[4]s
StateDirectory=sova-module-%[1]s
StateDirectoryMode=0700
UMask=0077
NoNewPrivileges=yes
CapabilityBoundingSet=%[6]s
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectKernelLogs=yes
ProtectControlGroups=yes
ProtectClock=yes
ProtectHostname=yes
ProtectProc=%[2]s
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6%[5]s
RestrictNamespaces=yes
RestrictRealtime=yes
LockPersonality=yes
MemoryDenyWriteExecute=yes
SystemCallArchitectures=native
SystemCallFilter=@system-service
SystemCallFilter=~@privileged @resources
MemoryMax=256M
TasksMax=64
%[3]s`

func systemctl(ctx context.Context, args ...string) error {
	out, err := run(ctx, time.Minute, "systemctl", args...)
	if err != nil {
		return fmt.Errorf("systemctl %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func handleModule(ctx context.Context, raw json.RawMessage) (any, error) {
	var p ModuleParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if !update.ValidModule(p.Name) {
		return nil, errors.New("bad module name")
	}
	if p.Remove {
		return nil, removeModule(ctx, p.Name)
	}
	if LocalModule(p.Name) {
		return nil, errors.New("a local module is put in from the server's console")
	}
	if !update.ValidVersion(p.Version) {
		return nil, errors.New("bad version")
	}
	return nil, installModule(ctx, p)
}

func installModule(ctx context.Context, p ModuleParams) error {
	dir := filepath.Join(ModulesDir, p.Name)
	was, wasErr := ReadModule(dir)
	// A signature says the package is ours, not that it is the latest: an
	// old one with a known hole must not come back.
	if wasErr == nil && update.Newer(was.Version, p.Version) {
		return fmt.Errorf("version %s is older than the installed %s", p.Version, was.Version)
	}
	if err := os.MkdirAll(ModulesDir, 0o755); err != nil {
		return err
	}
	_ = os.Chmod(ModulesDir, 0o755)
	tmp, err := os.MkdirTemp(ModulesDir, ".new-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := update.FetchModule(ctx, p.Panel, p.Name, p.Version, tmp); err != nil {
		return err
	}
	fresh := filepath.Join(tmp, p.Name)
	m, err := ReadModule(fresh)
	if err != nil {
		return err
	}
	if m.Name != p.Name || m.Version != p.Version {
		return errors.New("the package is not what its name says")
	}
	if update.ValidVersion(buildinfo.Version) && update.Newer(m.MinPanel, buildinfo.Version) {
		return fmt.Errorf("this module needs SOVA %s or newer: update the panel first", m.MinPanel)
	}
	if err := openModes(fresh); err != nil {
		return err
	}

	// Written by the panel: not news for the system watch.
	defer ownModule(p.Name)
	return putModule(ctx, dir, fresh, was.Version, func(ctx context.Context) error { return startModule(ctx, p.Name) }, func(ctx context.Context) error { return removeModule(ctx, p.Name) })
}

// putModule puts the new folder in place and starts it. When it does not start,
// the version that worked comes back, and a first install is taken out again: a
// folder left behind would count as an installed module. was is the version in
// place, empty when there is none.
func putModule(ctx context.Context, dir, fresh, was string, start, remove func(context.Context) error) error {
	old := fresh + ".old"
	if was != "" {
		if err := os.Rename(dir, old); err != nil {
			return err
		}
	} else if err := os.RemoveAll(dir); err != nil {
		return err
	}
	err := os.Rename(fresh, dir)
	if err == nil {
		if err = start(ctx); err == nil {
			return nil
		}
	}
	// The way back does not depend on the time the failure took.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
	defer cancel()
	if was == "" {
		if rerr := errors.Join(remove(ctx), os.RemoveAll(dir)); rerr != nil {
			return fmt.Errorf("%w\nand what was installed could not be removed: %v", err, rerr)
		}
		return fmt.Errorf("the module was not installed: %w", err)
	}
	if rerr := errors.Join(os.RemoveAll(dir), os.Rename(old, dir)); rerr != nil {
		return fmt.Errorf("%w\nand %s could not be put back: %v", err, was, rerr)
	}
	if rerr := start(ctx); rerr != nil {
		return fmt.Errorf("%w\n%s is back, but does not start either: %v", err, was, rerr)
	}
	return fmt.Errorf("the new version does not start, %s is back: %w", was, err)
}

func ownModule(name string) {
	paths := []string{filepath.Join(unitDir, "sova-module-"+name+".socket"), filepath.Join(unitDir, "sova-module-"+name+".service")}
	_ = filepath.WalkDir(filepath.Join(ModulesDir, name), func(path string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			paths = append(paths, path)
		}
		return nil
	})
	markOwn(paths...)
}

// openModes lets the module's own user read its folder, whatever the umask.
func openModes(dir string) error {
	return filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || path == filepath.Join(dir, "run") {
			return os.Chmod(path, 0o755)
		}
		return os.Chmod(path, 0o644)
	})
}

func startModule(ctx context.Context, name string) error {
	unit := "sova-module-" + name
	m := ModuleInfo{Name: name}
	if LocalModule(name) {
		var err error
		if m, err = ReadModule(filepath.Join(ModulesDir, name)); err != nil {
			return err
		}
	}
	service, err := moduleService(m)
	if err != nil {
		return err
	}
	for ext, text := range map[string]string{".socket": fmt.Sprintf(moduleSocketUnit, name), ".service": service} {
		if err := os.WriteFile(filepath.Join(unitDir, unit+ext), []byte(text), 0o644); err != nil {
			return err
		}
	}
	if err := systemctl(ctx, "daemon-reload"); err != nil {
		return err
	}
	_ = systemctl(ctx, "stop", unit+".service")
	_ = systemctl(ctx, "reset-failed", unit+".service")
	if err := systemctl(ctx, "enable", "--now", unit+".socket"); err != nil {
		return err
	}
	// Starts on the first request, so the request is the check.
	c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", ModuleSocket(name))
	}}}
	for range 5 {
		var resp *http.Response
		if resp, err = c.Get("http://module/health"); err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				if slices.Contains(m.Access, "boot") {
					return systemctl(ctx, "enable", unit+".service")
				}
				return nil
			}
			err = fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	out, _ := run(ctx, 10*time.Second, "journalctl", "-u", unit+".service", "-n", "5", "--no-pager", "-o", "cat")
	return fmt.Errorf("the module does not answer: %v\n%s", err, strings.TrimSpace(string(out)))
}

func removeModule(ctx context.Context, name string) error {
	unit := "sova-module-" + name
	if _, err := os.Stat(filepath.Join(unitDir, unit+".socket")); err == nil {
		if err := systemctl(ctx, "disable", "--now", unit+".socket"); err != nil {
			return err
		}
	}
	_ = systemctl(ctx, "disable", "--now", unit+".service")
	for _, ext := range []string{".socket", ".service"} {
		if err := os.Remove(filepath.Join(unitDir, unit+ext)); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	if err := os.RemoveAll(filepath.Join(ModulesDir, name)); err != nil {
		return err
	}
	return systemctl(ctx, "daemon-reload")
}
