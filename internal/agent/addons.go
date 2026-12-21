package agent

import (
	"context"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// Add-ons: server software an administrator installs and removes from the
// panel. Most are distribution packages; Node.js can come from NodeSource
// (one major version at a time), WP-CLI is a checked download.

type addon struct {
	Key      string
	Group    string
	Packages []string // installed together; the first one gives the version
	Node     int      // a NodeSource major version
	Custom   string   // "wp-cli", "browser"
	Service  string   // a service it runs, if any
}

var addonCatalog = []addon{
	{Key: "git", Group: "dev", Packages: []string{"git"}},
	{Key: "composer", Group: "dev", Packages: []string{"composer"}},
	{Key: "wp-cli", Group: "dev", Custom: "wp-cli"},
	{Key: "nodejs", Group: "node", Packages: []string{"nodejs", "npm"}},
	{Key: "node20", Group: "node", Node: 20},
	{Key: "node22", Group: "node", Node: 22},
	{Key: "node24", Group: "node", Node: 24},
	{Key: "redis", Group: "cache", Packages: []string{"redis-server"}, Service: "redis-server"},
	{Key: "memcached", Group: "cache", Packages: []string{"memcached"}, Service: "memcached"},
	{Key: "imagemagick", Group: "media", Packages: []string{"imagemagick"}},
	{Key: "ffmpeg", Group: "media", Packages: []string{"ffmpeg"}},
	{Key: "jpegoptim", Group: "media", Packages: []string{"jpegoptim"}},
	{Key: "optipng", Group: "media", Packages: []string{"optipng"}},
	{Key: "pngquant", Group: "media", Packages: []string{"pngquant"}},
	{Key: "webp", Group: "media", Packages: []string{"webp"}},
	{Key: "clamav", Group: "security", Packages: []string{"clamav", "clamav-freshclam"}, Service: "clamav-freshclam"},
	{Key: "supervisor", Group: "tools", Packages: []string{"supervisor"}, Service: "supervisor"},
	{Key: "python", Group: "tools", Packages: []string{"python3-pip", "python3-venv"}},
	{Key: "zip", Group: "tools", Packages: []string{"zip", "unzip"}},
	{Key: "rsync", Group: "tools", Packages: []string{"rsync"}},
	{Key: "mc", Group: "tools", Packages: []string{"mc"}},
	{Key: "htop", Group: "tools", Packages: []string{"htop"}},
	{Key: "ncdu", Group: "tools", Packages: []string{"ncdu"}},
	{Key: "chromium", Group: "tools", Custom: "browser"},
}

func findAddon(key string) (addon, bool) {
	for _, a := range addonCatalog {
		if a.Key == key {
			return a, true
		}
	}
	return addon{}, false
}

type AddonInfo struct {
	Key       string `json:"key"`
	Group     string `json:"group"`
	Installed bool   `json:"installed"`
	Version   string `json:"version"`
	Available bool   `json:"available"` // the distribution has it
	Locked    string `json:"locked"`    // why it cannot be removed
}

const (
	nodeList    = "/etc/apt/sources.list.d/nodesource.list"
	nodeKeyring = "/usr/share/keyrings/nodesource.gpg"
	nodePin     = "/etc/apt/preferences.d/nodesource"
	wpCLI       = "/usr/local/bin/wp"
)

var nodeListRe = regexp.MustCompile(`node_(\d+)\.x`)

// nodeSourceMajor is the NodeSource version set up, 0 for none.
func nodeSourceMajor() int {
	b, err := os.ReadFile(nodeList)
	if err != nil {
		return 0
	}
	m := nodeListRe.FindSubmatch(b)
	if m == nil {
		return 0
	}
	var n int
	fmt.Sscan(string(m[1]), &n)
	return n
}

func pkgVersion(pkg string) string {
	out, err := exec.Command("dpkg-query", "-W", "-f=${Version}", pkg).Output()
	if err != nil {
		return ""
	}
	v := strings.TrimSpace(string(out))
	if i := strings.Index(v, ":"); i >= 0 && i < 3 {
		v = v[i+1:]
	}
	if i := strings.IndexAny(v, "-+~"); i > 0 {
		v = v[:i]
	}
	return v
}

func pkgAvailable(pkg string) bool {
	out, err := exec.Command("apt-cache", "policy", pkg).Output()
	return err == nil && strings.Contains(string(out), "Candidate:") && !strings.Contains(string(out), "Candidate: (none)")
}

func addonInfo(a addon) AddonInfo {
	i := AddonInfo{Key: a.Key, Group: a.Group, Available: true}
	switch {
	case a.Custom == "browser":
		for _, b := range browserBinaries {
			if _, err := os.Stat(b); err == nil {
				i.Installed = true
			}
		}
		for _, p := range []string{"chromium", "google-chrome-stable"} {
			if i.Version == "" && installed(p) {
				i.Version = pkgVersion(p)
			}
		}
		i.Available = i.Installed || browserFromDistro() || runtime.GOARCH == "amd64"
	case a.Custom == "wp-cli":
		if _, err := os.Stat(wpCLI); err == nil {
			i.Installed = true
			if out, err := exec.Command("php", wpCLI, "--allow-root", "cli", "version").Output(); err == nil {
				i.Version = strings.TrimSpace(strings.TrimPrefix(string(out), "WP-CLI "))
			}
		}
		if _, err := exec.LookPath("php"); err != nil {
			i.Available = false
		}
	case a.Node > 0:
		i.Installed = installed("nodejs") && nodeSourceMajor() == a.Node
		if i.Installed {
			i.Version = pkgVersion("nodejs")
		}
	case a.Key == "nodejs":
		i.Installed = installed("nodejs") && nodeSourceMajor() == 0
		if i.Installed {
			i.Version = pkgVersion("nodejs")
		}
		i.Available = nodeSourceMajor() != 0 || pkgAvailable("nodejs")
	default:
		i.Installed = true
		for _, p := range a.Packages {
			if !installed(p) {
				i.Installed = false
			}
		}
		if i.Installed {
			i.Version = pkgVersion(a.Packages[0])
		} else {
			i.Available = pkgAvailable(a.Packages[0])
		}
	}
	// The mail server keeps its data in Redis.
	if a.Key == "redis" && installed("rspamd") {
		i.Locked = "mail"
	}
	return i
}

func handleAddons(context.Context, json.RawMessage) (any, error) {
	list := make([]AddonInfo, 0, len(addonCatalog))
	for _, a := range addonCatalog {
		list = append(list, addonInfo(a))
	}
	return list, nil
}

type AddonParams struct {
	Key    string `json:"key"`
	Remove bool   `json:"remove"`
}

func handleAddon(ctx context.Context, params json.RawMessage) (any, error) {
	var p AddonParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	a, ok := findAddon(p.Key)
	if !ok {
		return nil, errors.New("unknown add-on")
	}
	configMu.Lock()
	defer configMu.Unlock()
	if p.Remove {
		if l := addonInfo(a).Locked; l != "" {
			return nil, fmt.Errorf("%s is used by the panel (%s)", a.Key, l)
		}
		return nil, removeAddon(ctx, a)
	}
	return nil, installAddon(ctx, a)
}

func installAddon(ctx context.Context, a addon) error {
	switch {
	case a.Custom == "browser":
		return installBrowser(ctx)
	case a.Custom == "wp-cli":
		return installWPCLI(ctx)
	case a.Node > 0:
		return installNodeSource(ctx, a.Node)
	case a.Key == "nodejs" && nodeSourceMajor() != 0:
		// Back to the distribution's Node.js.
		if installed("nodejs") {
			if err := aptGet(ctx, "remove", "-y", "nodejs"); err != nil {
				return err
			}
		}
		dropNodeSource()
		if err := aptGet(ctx, "update"); err != nil {
			return err
		}
	}
	if err := installQuietly(ctx, a.Packages); err != nil {
		return err
	}
	if a.Service != "" {
		_, _ = run(ctx, time.Minute, "systemctl", "enable", "--now", a.Service)
	}
	return nil
}

// removeAddon refuses when apt would take away more than the add-on itself.
func removeAddon(ctx context.Context, a addon) error {
	switch {
	case a.Custom == "browser":
		for _, p := range []string{"chromium", "google-chrome-stable"} {
			if installed(p) {
				return removeAddon(ctx, addon{Key: a.Key, Packages: []string{p}})
			}
		}
		return nil
	case a.Custom == "wp-cli":
		return os.Remove(wpCLI)
	case a.Node > 0:
		if err := aptGet(ctx, "remove", "-y", "nodejs"); err != nil {
			return err
		}
		dropNodeSource()
		return aptGet(ctx, "update")
	}
	var pkgs []string
	for _, p := range a.Packages {
		if installed(p) {
			pkgs = append(pkgs, p)
		}
	}
	if len(pkgs) == 0 {
		return nil
	}
	out, err := runEnv(ctx, 5*time.Minute, aptEnv(), "apt-get", append([]string{"-s", "remove"}, pkgs...)...)
	if err != nil {
		return fmt.Errorf("apt-get: %s", strings.TrimSpace(string(out)))
	}
	// Dependencies apt pulled in go too; anything installed on purpose stays.
	own := map[string]bool{}
	for _, p := range pkgs {
		own[p] = true
	}
	if auto, err := exec.CommandContext(ctx, "apt-mark", "showauto").Output(); err == nil {
		for _, n := range strings.Fields(string(auto)) {
			own[strings.SplitN(n, ":", 2)[0]] = true
		}
	}
	var extra []string
	for _, l := range strings.Split(string(out), "\n") {
		if f := strings.Fields(l); len(f) >= 2 && f[0] == "Remv" && !own[strings.SplitN(f[1], ":", 2)[0]] {
			extra = append(extra, f[1])
		}
	}
	if len(extra) > 0 {
		return fmt.Errorf("removing it would also remove: %s", strings.Join(extra, ", "))
	}
	return aptGet(ctx, append([]string{"remove", "-y"}, pkgs...)...)
}

func dropNodeSource() {
	_ = os.Remove(nodeList)
	_ = os.Remove(nodePin)
}

// installNodeSource sets up NodeSource's repository for one major version
// (replacing another) and installs its Node.js.
func installNodeSource(ctx context.Context, major int) error {
	if installed("nodejs") && nodeSourceMajor() != major {
		if err := aptGet(ctx, "remove", "-y", "nodejs", "npm"); err != nil {
			return err
		}
	}
	if err := installQuietly(ctx, []string{"ca-certificates", "curl", "gnupg"}); err != nil {
		return err
	}
	if _, err := os.Stat(nodeKeyring); err != nil {
		tmp, err := os.MkdirTemp("", "sova-node-") // root's own folder: nobody can swap the file
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		key := tmp + "/nodesource.key"
		if out, err := run(ctx, 2*time.Minute, "curl", "-fsSL", "-o", key, "https://deb.nodesource.com/gpgkey/nodesource-repo.gpg.key"); err != nil {
			return fmt.Errorf("download key: %s", strings.TrimSpace(string(out)))
		}
		if out, err := run(ctx, time.Minute, "gpg", "--batch", "--yes", "--dearmor", "-o", nodeKeyring, key); err != nil {
			return fmt.Errorf("gpg: %s", strings.TrimSpace(string(out)))
		}
		_ = os.Chmod(nodeKeyring, 0o644)
	}
	src := fmt.Sprintf("deb [signed-by=%s] https://deb.nodesource.com/node_%d.x nodistro main\n", nodeKeyring, major)
	if _, err := writeIfChanged(nodeList, []byte(src), 0o644); err != nil {
		return err
	}
	// NodeSource's nodejs must win over the distribution's.
	pin := "Package: nodejs\nPin: origin deb.nodesource.com\nPin-Priority: 600\n"
	if _, err := writeIfChanged(nodePin, []byte(pin), 0o644); err != nil {
		return err
	}
	if err := aptGet(ctx, "update"); err != nil {
		return err
	}
	return aptGet(ctx, "install", "-y", "--no-install-recommends", "nodejs")
}

// installWPCLI downloads the WP-CLI phar and checks it against the
// published SHA-512 before putting it in place.
func installWPCLI(ctx context.Context) error {
	if _, err := exec.LookPath("php"); err != nil {
		return errors.New("WP-CLI needs PHP")
	}
	const base = "https://raw.githubusercontent.com/wp-cli/builds/gh-pages/phar/wp-cli.phar"
	get := func(url string, max int64) ([]byte, error) {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return nil, fmt.Errorf("%s: %s", url, resp.Status)
		}
		return io.ReadAll(io.LimitReader(resp.Body, max))
	}
	phar, err := get(base, 64<<20)
	if err != nil {
		return err
	}
	sum, err := get(base+".sha512", 1024)
	if err != nil {
		return err
	}
	h := sha512.Sum512(phar)
	want := strings.Fields(string(sum))
	if len(want) == 0 || !strings.EqualFold(want[0], hex.EncodeToString(h[:])) {
		return errors.New("WP-CLI download does not match its checksum")
	}
	tmp := wpCLI + ".new"
	if err := os.WriteFile(tmp, phar, 0o755); err != nil {
		return err
	}
	_ = os.Chmod(tmp, 0o755)
	if err := os.Rename(tmp, wpCLI); err != nil {
		return err
	}
	markOwn(wpCLI)
	return nil
}

// The browser Site Audit renders pages with. Debian ships Chromium as a
// package; Ubuntu only as a snap, which cannot run in the audit's sandbox, so
// there Google Chrome's own package is used.
var browserBinaries = []string{"/usr/bin/chromium", "/usr/bin/google-chrome-stable", "/usr/bin/google-chrome"}

func browserFromDistro() bool {
	return osRelease()["ID"] != "ubuntu" && pkgAvailable("chromium")
}

func installBrowser(ctx context.Context) error {
	if browserFromDistro() {
		return installQuietly(ctx, []string{"chromium", "fonts-dejavu-core"})
	}
	if runtime.GOARCH != "amd64" {
		return errors.New("no browser package for this system: install Chromium by hand")
	}
	tmp, err := os.MkdirTemp("", "sova-browser-") // root's own folder: nobody can swap the file
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	_ = os.Chmod(tmp, 0o755) // apt reads the package as _apt
	deb := tmp + "/google-chrome-stable_current_amd64.deb"
	if out, err := run(ctx, 10*time.Minute, "curl", "-fsSL", "--proto", "=https", "-o", deb, "https://dl.google.com/linux/direct/google-chrome-stable_current_amd64.deb"); err != nil {
		return fmt.Errorf("download: %s", strings.TrimSpace(string(out)))
	}
	if err := aptGet(ctx, "update"); err != nil {
		return err
	}
	return aptGet(ctx, "install", "-y", "--no-install-recommends", deb, "fonts-dejavu-core")
}
