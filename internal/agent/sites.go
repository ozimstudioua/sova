package agent

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"text/template"
	"time"
)

//go:embed templates/*.tmpl
var templateFS embed.FS

//go:embed templates/legacy.php
var legacyPHP []byte

// The functions PHP 7 removed, for sites that turn them on.
const (
	legacyDir  = "/usr/local/share/sova"
	legacyFile = legacyDir + "/legacy.php"
)

// writeLegacyPHP keeps the shared file current; readable by every site.
func writeLegacyPHP() error {
	if err := os.MkdirAll(legacyDir, 0o755); err != nil {
		return err
	}
	// Set, not left to the agent's umask: every site's PHP reads it.
	if err := os.Chmod(legacyDir, 0o755); err != nil {
		return err
	}
	if _, err := writeIfChanged(legacyFile, legacyPHP, 0o644); err != nil {
		return err
	}
	return os.Chmod(legacyFile, 0o644)
}

var tmpl = template.Must(template.New("").Funcs(template.FuncMap{"join": strings.Join}).ParseFS(templateFS, "templates/*.tmpl"))

// configMu serialises everything that edits web server configuration.
var configMu sync.Mutex

const (
	nginxSites  = "/etc/nginx/sova-sites"
	apacheSites = "/etc/apache2/sova-sites"
)

func nginxConf(s *SiteSpec) string { return fmt.Sprintf("%s/%s/%s.conf", nginxSites, s.User, s.Domain) }
func apacheConf(s *SiteSpec) string {
	return fmt.Sprintf("%s/%s/%s.conf", apacheSites, s.User, s.Domain)
}
func poolConf(version string, id int64) string {
	return fmt.Sprintf("/etc/php/%s/fpm/pool.d/sova-site-%d.conf", version, id)
}

// ---------------------------------------------------------------- users

type sysUser struct {
	Name     string
	UID, GID int
}

// ensureSysUser creates the site owner and its directories:
//
//	/var/www/<u>            root:<u> 0750  (the owner cannot swap what is inside)
//	/var/www/<u>/data       root:<u> 0750
//	/var/www/<u>/data/www   <u>:<u>  0750  site files
//	/var/www/<u>/data/logs  root:<u> 0750  written by nginx/Apache as root
//	/var/www/<u>/data/tmp   <u>:<u>  0700
//
// Root-owned upper levels mean the owner cannot replace logs or data with
// symlinks that root processes would then follow.
func ensureSysUser(ctx context.Context, name string) (*sysUser, error) {
	if !ValidSysUser(name) {
		return nil, errors.New("invalid owner name")
	}
	home := WWWRoot + "/" + name
	u, err := user.Lookup(name)
	if err == nil {
		if uid, _ := strconv.Atoi(u.Uid); !ownerHome(name, u.HomeDir) || uid < 1000 {
			return nil, fmt.Errorf("the name %s belongs to an existing system account", name)
		}
	} else {
		// A group left over from an earlier owner of the same name is reused.
		groupArg := "--user-group"
		if g, gerr := user.LookupGroup(name); gerr == nil {
			if gid, _ := strconv.Atoi(g.Gid); gid >= 1000 {
				groupArg = "--gid=" + name
			}
		}
		if out, err := run(ctx, time.Minute, "useradd", "--home-dir", home, "--no-create-home",
			"--shell", "/usr/sbin/nologin", groupArg, "--comment", "SOVA site owner", "--", name); err != nil {
			return nil, fmt.Errorf("useradd: %s", strings.TrimSpace(string(out)))
		}
		if u, err = user.Lookup(name); err != nil {
			return nil, err
		}
	}
	su := &sysUser{Name: name}
	su.UID, _ = strconv.Atoi(u.Uid)
	su.GID, _ = strconv.Atoi(u.Gid)
	if u.HomeDir != home {
		return su, keptFolders(ctx, su)
	}

	if err := os.MkdirAll(WWWRoot, 0o755); err != nil {
		return nil, err
	}
	for _, d := range []struct {
		path      string
		uid, mode int
	}{
		{home, 0, 0o750},
		{home + "/data", 0, 0o750},
		{home + "/data/logs", 0, 0o750},
		{home + "/data/www", su.UID, 0o750},
		{home + "/data/tmp", su.UID, 0o700},
	} {
		if err := ensureRealDir(d.path, d.uid, su.GID, os.FileMode(d.mode)); err != nil {
			return nil, err
		}
	}
	// nginx and Apache (www-data) read site files through the owner's group.
	if out, err := run(ctx, time.Minute, "usermod", "--append", "--groups", name, "www-data"); err != nil {
		return nil, fmt.Errorf("usermod: %s", strings.TrimSpace(string(out)))
	}
	return su, nil
}

// ensureRealDir creates dir if needed and refuses to touch anything that is
// not a plain directory (a symlink planted in its place, for example).
func ensureRealDir(path string, uid, gid int, mode os.FileMode) error {
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir(path, mode); err != nil {
			return err
		}
		st, err = os.Lstat(path)
	}
	if err != nil {
		return err
	}
	if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is not a directory", path)
	}
	// Change the directory that was opened, never a symlink swapped in.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return fmt.Errorf("%s is not a directory: %w", path, err)
	}
	defer f.Close()
	if err := f.Chown(uid, gid); err != nil {
		return err
	}
	return f.Chmod(mode)
}

// asUser runs a command with the site owner's identity, for anything inside
// directories the owner can write to.
func asUser(ctx context.Context, su *sysUser, stdin []byte, name string, args ...string) ([]byte, error) {
	return asUserFor(ctx, 10*time.Minute, su, stdin, name, args...)
}

func asUserFor(ctx context.Context, timeout time.Duration, su *sysUser, stdin []byte, name string, args ...string) ([]byte, error) {
	return asUserRun(ctx, timeout, su, stdin, true, name, args...)
}

// asUserStdout leaves stderr out, for output that a program reads.
func asUserStdout(ctx context.Context, timeout time.Duration, su *sysUser, name string, args ...string) ([]byte, error) {
	return asUserRun(ctx, timeout, su, nil, false, name, args...)
}

func asUserRun(ctx context.Context, timeout time.Duration, su *sysUser, stdin []byte, stderr bool, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C", "HOME=" + WWWRoot + "/" + su.Name}
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(su.UID), Gid: uint32(su.GID), Groups: []uint32{uint32(su.GID)}}}
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	cmd.WaitDelay = 10 * time.Second // a child left holding the pipe does not hang the agent
	out := limitedBuffer{max: 1 << 20}
	cmd.Stdout = &out
	if stderr {
		cmd.Stderr = &out
	}
	err := cmd.Run()
	return out.Bytes(), err
}

// ---------------------------------------------------------------- apply

// Debian and Ubuntu enable the dynamic filter via modules-enabled.
func brotliEnabled() bool {
	files, _ := filepath.Glob("/etc/nginx/modules-enabled/*brotli*filter*.conf")
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(b), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "load_module ") && strings.Contains(line, "ngx_http_brotli_filter_module.so") {
				return true
			}
		}
	}
	return false
}

type renderData struct {
	Brotli       bool
	Counter      string // the visitor counter's script
	PrivatePages string // addresses the page cache never keeps
	S            *SiteSpec
	Aliases      []string // Apache ServerAlias list
	Timeout      int
	Scheme       string // for redirects: https when HTTPS is forced
	PanelSocket  string
	LegacyDir    string
	LegacyFile   string
}

func render(name string, s *SiteSpec) ([]byte, error) {
	d := renderData{S: s, Counter: counterScript, PrivatePages: privatePages, Aliases: append([]string{}, s.Aliases...), Timeout: s.MaxExecTime + 30, Scheme: "$scheme", PanelSocket: PanelWebSocket, LegacyDir: legacyDir, LegacyFile: legacyFile}
	if s.SpeedGzip && name == "nginx-site.conf.tmpl" {
		d.Brotli = brotliEnabled()
	}
	if s.SSL && s.ForceHTTPS {
		d.Scheme = "https"
	}
	if d.Timeout < 60 {
		d.Timeout = 60
	}
	if s.WWW == "alias" {
		d.Aliases = append(d.Aliases, "www."+s.Domain)
	}
	var b bytes.Buffer
	err := tmpl.ExecuteTemplate(&b, name, d)
	return b.Bytes(), err
}

// fileChange remembers a file's previous content so a failed apply can be undone.
type fileChange struct {
	path    string
	old     []byte
	existed bool
}

type changeSet struct{ list []fileChange }

func (c *changeSet) write(path string, data []byte) (bool, error) {
	old, err := os.ReadFile(path)
	existed := err == nil
	if existed && bytes.Equal(old, data) {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	c.list = append(c.list, fileChange{path, old, existed})
	tmp := path + ".sova-tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return false, err
	}
	_ = os.Chmod(tmp, 0o644) // the agent's umask is 027
	return true, os.Rename(tmp, path)
}

func (c *changeSet) remove(path string) (bool, error) {
	old, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	c.list = append(c.list, fileChange{path, old, true})
	return true, os.Remove(path)
}

func (c *changeSet) rollback() {
	for i := len(c.list) - 1; i >= 0; i-- {
		f := c.list[i]
		if f.existed {
			_ = os.WriteFile(f.path, f.old, 0o644)
			_ = os.Chmod(f.path, 0o644) // recreated files would get the agent's umask
		} else {
			_ = os.Remove(f.path)
		}
	}
}

// writeAuthFile keeps the site's password file in step with the spec.
func writeAuthFile(cs *changeSet, s *SiteSpec) (bool, error) {
	if s.AuthUser == "" {
		return cs.remove(s.AuthFile())
	}
	if err := os.MkdirAll(authDir, 0o750); err != nil {
		return false, err
	}
	if g, err := user.LookupGroup("www-data"); err == nil {
		gid, _ := strconv.Atoi(g.Gid)
		_ = os.Chown(authDir, 0, gid)
	}
	_ = os.Chmod(authDir, 0o750)
	return cs.write(s.AuthFile(), []byte(s.AuthUser+":"+s.AuthHash+"\n"))
}

// ApplyResult tells the panel what happened.
type ApplyResult struct {
	Steps   []string `json:"steps"`
	DocRoot string   `json:"doc_root"`
	Home    string   `json:"home"`
}

func fpmBinary(v string) string { return "/usr/sbin/php-fpm" + v }

func handleSiteApply(ctx context.Context, params json.RawMessage) (any, error) {
	var s SiteSpec
	if err := decode(params, &s); err != nil {
		return nil, err
	}
	if err := s.Validate(); err != nil {
		return nil, err
	}
	configMu.Lock()
	defer configMu.Unlock()
	res := &ApplyResult{DocRoot: s.DocRootPath(), Home: s.Home()}
	step := func(f string, a ...any) { res.Steps = append(res.Steps, fmt.Sprintf(f, a...)) }

	if s.AsModule() {
		if err := apacheModulePHP(&s); err != nil {
			return nil, err
		}
	}
	if s.UsesFPM() {
		if _, err := os.Stat(fpmBinary(s.PHPVersion)); err != nil {
			return nil, fmt.Errorf("PHP %s is not installed", s.PHPVersion)
		}
	}
	if s.Mode == "apache" {
		if _, err := os.Stat("/usr/sbin/apache2"); err != nil {
			return nil, errors.New("Apache is not installed")
		}
	}

	su, err := ensureSysUser(ctx, s.User)
	if err != nil {
		return nil, err
	}
	step("owner %s ready", s.User)
	if s.UsesFPM() && s.Kept() {
		files, err := htaccessPHP(ctx, su, s.DocRootPath())
		if err != nil {
			return nil, err
		}
		if len(files) > 0 {
			return nil, errHtaccessPHP(files)
		}
	}

	// Document root, created as the owner. A fresh one gets a placeholder page.
	if _, err := asUser(ctx, su, nil, "test", "-e", s.DocRootPath()); err != nil {
		if out, err := asUser(ctx, su, nil, "mkdir", "-p", "-m", "0750", "--", s.DocRootPath()); err != nil {
			return nil, fmt.Errorf("create document root: %s", strings.TrimSpace(string(out)))
		}
		if !s.Bare {
			page, _ := render("placeholder.html.tmpl", &s)
			_, _ = asUser(ctx, su, page, "sh", "-c", `set -C; cat > "$1"`, "sh", s.DocRootPath()+"/index.html")
		}
		step("document root created")
	}

	// Logs live in the root-owned logs directory. Web server logs are
	// root:<owner> 0640 so the owner can read them; the PHP log is written
	// by PHP running as the owner, so the owner owns it.
	logs := map[string]int{"frontend.access": 0, "frontend.error": 0}
	if s.Mode == "apache" {
		logs["backend.access"], logs["backend.error"] = 0, 0
	}
	if s.UsesPHP() {
		logs["php.error"] = su.UID
	}
	newLog := false
	for kind, uid := range logs {
		path := s.LogDir() + "/" + s.Domain + "-" + kind + ".log"
		if _, err := os.Lstat(path); err != nil && kind == "frontend.access" {
			newLog = true
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|syscall.O_NOFOLLOW, 0o640)
		if err != nil {
			return nil, err
		}
		f.Close()
		_ = os.Lchown(path, uid, su.GID)
		_ = os.Chmod(path, 0o640)
	}
	if newLog {
		// The web jails read every site's access log.
		go reloadWebJails(context.Background())
	}

	if s.SSL {
		for _, f := range []string{s.CertPath(), s.KeyPath()} {
			if _, err := os.Stat(f); err != nil {
				return nil, errors.New("HTTPS is on but the site has no certificate installed")
			}
		}
	}

	if err := ensureTrafficDir(); err != nil {
		return nil, err
	}
	var cs changeSet
	// A previous apply may have written the files but failed to reload.
	marker := fmt.Sprintf("/var/lib/sova-agent/site-%d.pending", s.ID)
	pending, readErr := os.ReadFile(marker)
	if readErr != nil && !os.IsNotExist(readErr) {
		return nil, readErr
	}
	reloadNginx, reloadApache := strings.Contains(string(pending), "nginx"), strings.Contains(string(pending), "apache")
	reloadFPM := map[string]bool{}

	if changed, err := writeAuthFile(&cs, &s); err != nil {
		cs.rollback()
		return nil, err
	} else if changed {
		reloadNginx = true
	}
	conf, err := render("nginx-site.conf.tmpl", &s)
	if err != nil {
		return nil, err
	}
	if changed, err := cs.write(nginxConf(&s), conf); err != nil {
		cs.rollback()
		return nil, err
	} else if changed {
		reloadNginx = true
	}

	if s.Mode == "apache" {
		conf, err := render("apache-site.conf.tmpl", &s)
		if err != nil {
			return nil, err
		}
		changed, err := cs.write(apacheConf(&s), conf)
		if err != nil {
			cs.rollback()
			return nil, err
		}
		reloadApache = reloadApache || changed
	} else if changed, _ := cs.remove(apacheConf(&s)); changed {
		reloadApache = true
	}

	// One pool per site, in its owner's master of the chosen version only.
	// Pools left in the distribution's masters by older versions go.
	owners := map[fpmTarget]bool{}
	versions, _ := filepath.Glob("/etc/php/*/fpm/pool.d")
	for _, dir := range versions {
		v := filepath.Base(filepath.Dir(filepath.Dir(dir)))
		if changed, _ := cs.remove(legacyPoolConf(v, s.ID)); changed {
			reloadFPM[v] = true
		}
		path := ownerPoolConf(s.User, v, s.ID)
		if s.UsesFPM() && v == s.PHPVersion {
			if s.PHP.Legacy {
				if err := writeLegacyPHP(); err != nil {
					cs.rollback()
					return nil, err
				}
			}
			conf, err := render("fpm-pool.conf.tmpl", &s)
			if err != nil {
				return nil, err
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return nil, err
			}
			changed, err := cs.write(path, conf)
			if err != nil {
				cs.rollback()
				return nil, err
			}
			if changed {
				owners[fpmTarget{s.User, v}] = true
			}
		} else if changed, _ := cs.remove(path); changed {
			owners[fpmTarget{s.User, v}] = false // the pool left this master
		}
	}

	// An earlier apply that stopped half way left a master out of step.
	for _, dir := range versions {
		v := filepath.Base(filepath.Dir(filepath.Dir(dir)))
		t := fpmTarget{s.User, v}
		if _, seen := owners[t]; !seen {
			if pools, stale := ownerFPMStale(ctx, s.User, v); stale {
				owners[t] = pools
			}
		}
	}
	if err := testConfigs(ctx, reloadNginx, reloadApache, reloadFPM); err != nil {
		cs.rollback()
		return nil, err
	}
	for t := range owners {
		if err := testOwnerFPM(ctx, t.Owner, t.Version); err != nil {
			cs.rollback()
			return nil, err
		}
	}
	// Remember the reload across agent restarts, including failures in PHP.
	if reloadNginx || reloadApache {
		var units string
		if reloadNginx {
			units += "nginx "
		}
		if reloadApache {
			units += "apache"
		}
		if err := os.MkdirAll(filepath.Dir(marker), 0700); err != nil {
			cs.rollback()
			return nil, err
		}
		if err := os.WriteFile(marker+".tmp", []byte(units), 0600); err != nil {
			cs.rollback()
			return nil, err
		}
		if err := os.Rename(marker+".tmp", marker); err != nil {
			cs.rollback()
			return nil, err
		}
	}
	// The distribution's masters let go of moved sockets first.
	if err := reloadServices(ctx, false, false, reloadFPM); err != nil {
		return nil, err
	}
	// Masters losing the pool let go of its socket before the new one takes it.
	for _, added := range []bool{false, true} {
		for t, a := range owners {
			if a != added {
				continue
			}
			if err := syncOwnerFPM(ctx, t.Owner, t.Version); err != nil {
				return nil, err
			}
		}
	}
	if err := reloadServices(ctx, reloadNginx, reloadApache, nil); err != nil {
		return nil, err
	}
	if reloadNginx || reloadApache {
		if err := os.Remove(marker); err != nil {
			return nil, err
		}
	}
	if reloadNginx || reloadApache || len(reloadFPM) > 0 || len(owners) > 0 {
		step("configuration applied")
	} else {
		step("nothing to change")
	}
	return res, nil
}

func testConfigs(ctx context.Context, nginx, apache bool, fpm map[string]bool) error {
	if nginx || apache || len(fpm) > 0 {
		// Always test nginx: it is the front for every site.
		if out, err := run(ctx, time.Minute, "nginx", "-t", "-q"); err != nil {
			return fmt.Errorf("nginx rejected the configuration: %s", strings.TrimSpace(string(out)))
		}
	}
	if apache {
		if out, err := run(ctx, time.Minute, "apache2ctl", "-t"); err != nil {
			return fmt.Errorf("Apache rejected the configuration: %s", strings.TrimSpace(string(out)))
		}
	}
	for v := range fpm {
		if out, err := run(ctx, time.Minute, fpmBinary(v), "-t"); err != nil {
			return fmt.Errorf("PHP %s FPM rejected the configuration: %s", v, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

func reloadServices(ctx context.Context, nginx, apache bool, fpm map[string]bool) error {
	var errs []string
	for v := range fpm {
		if out, err := run(ctx, 2*time.Minute, "systemctl", "reload-or-restart", "php"+v+"-fpm"); err != nil {
			errs = append(errs, strings.TrimSpace(string(out)))
		}
	}
	if apache {
		if out, err := run(ctx, 2*time.Minute, "systemctl", "reload-or-restart", "apache2"); err != nil {
			errs = append(errs, strings.TrimSpace(string(out)))
		}
	}
	if nginx {
		before := nginxWorkers()
		if out, err := run(ctx, 2*time.Minute, "systemctl", "reload-or-restart", "nginx"); err != nil {
			errs = append(errs, strings.TrimSpace(string(out)))
		} else {
			waitNewWorkers(before)
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("reload failed: %s", strings.Join(errs, "; "))
	}
	return nil
}

// ---------------------------------------------------------------- remove

type SiteRemoveParams struct {
	ID          int64  `json:"id"`
	Domain      string `json:"domain"`
	User        string `json:"user"`
	DocRoot     string `json:"doc_root"`
	RemoveFiles bool   `json:"remove_files"`
	// Keep: the site only stops working and may come back (the trash): its
	// certificate and WebP copies stay.
	Keep bool `json:"keep,omitempty"`
}

func handleSiteRemove(ctx context.Context, params json.RawMessage) (any, error) {
	var p SiteRemoveParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	s := SiteSpec{ID: p.ID, Domain: p.Domain, User: p.User, DocRoot: p.DocRoot}
	if p.ID <= 0 || !ValidDomain(p.Domain) || !ValidSysUser(p.User) || !ValidDocRoot(p.DocRoot) {
		return nil, errors.New("invalid site")
	}
	// Files are removed as their owner, which needs the owner as the panel
	// knows it. Refuse before touching anything rather than drop the site
	// and leave its files behind unseen.
	var owner *user.User
	if p.RemoveFiles && p.Keep {
		return nil, errors.New("a site that may come back keeps its files")
	}
	if p.RemoveFiles {
		u, err := user.Lookup(p.User)
		if err != nil {
			return nil, fmt.Errorf("cannot remove the files: system user %s does not exist; remove the site without its files", p.User)
		}
		if !ownerHome(p.User, u.HomeDir) {
			return nil, fmt.Errorf("cannot remove the files: the home of %s is %s, not %s; remove the site without its files and clean up by hand", p.User, u.HomeDir, s.Home())
		}
		owner = u
	}
	configMu.Lock()
	defer configMu.Unlock()

	var cs changeSet
	nginxChanged, _ := cs.remove(nginxConf(&s))
	apacheChanged, _ := cs.remove(apacheConf(&s))
	_, _ = cs.remove(s.AuthFile())
	fpm := map[string]bool{}
	pools, _ := filepath.Glob(fmt.Sprintf("/etc/php/*/fpm/pool.d/sova-site-%d.conf", p.ID))
	for _, path := range pools {
		if changed, _ := cs.remove(path); changed {
			fpm[filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(path))))] = true
		}
	}
	owners := map[fpmTarget]bool{}
	pools, _ = filepath.Glob(fmt.Sprintf("%s/*/*/pool.d/sova-site-%d.conf", fpmRoot, p.ID))
	for _, path := range pools {
		if changed, _ := cs.remove(path); changed {
			d := filepath.Dir(filepath.Dir(path))
			owners[fpmTarget{filepath.Base(filepath.Dir(d)), filepath.Base(d)}] = true
		}
	}
	if err := testConfigs(ctx, nginxChanged, apacheChanged, fpm); err != nil {
		cs.rollback()
		return nil, err
	}
	if err := reloadServices(ctx, nginxChanged, apacheChanged, fpm); err != nil {
		return nil, err
	}
	for t := range owners {
		_ = syncOwnerFPM(ctx, t.Owner, t.Version)
	}
	steps := []string{"configuration removed"}
	if p.Keep {
		return map[string]any{"steps": steps}, nil
	}
	if err := clearWebP(ctx, p.User, p.ID); err != nil {
		steps = append(steps, "WebP copies left: "+err.Error())
	}
	dropTraffic(p.ID)
	if !certInUse(p.ID) {
		_ = os.RemoveAll(SSLDir(p.ID))
	}

	if owner != nil {
		su := &sysUser{Name: p.User}
		su.UID, _ = strconv.Atoi(owner.Uid)
		su.GID, _ = strconv.Atoi(owner.Gid)
		// Removed as the owner: a symlink inside cannot redirect root.
		if out, err := asUser(ctx, su, nil, "rm", "-rf", "--", s.DocRootPath()); err != nil {
			return nil, fmt.Errorf("remove files: %s", strings.TrimSpace(string(out)))
		}
		logs, _ := filepath.Glob(s.LogDir() + "/" + p.Domain + "-*.log*")
		for _, l := range logs {
			_ = os.Remove(l)
		}
		steps = append(steps, "files removed")
	}
	return map[string]any{"steps": steps}, nil
}

// ---------------------------------------------------------------- owners

type SysUserRemoveParams struct {
	Name       string `json:"name"`
	RemoveHome bool   `json:"remove_home"`
}

func handleSysUserRemove(ctx context.Context, params json.RawMessage) (any, error) {
	var p SysUserRemoveParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if !ValidSysUser(p.Name) {
		return nil, errors.New("invalid owner name")
	}
	configMu.Lock()
	defer configMu.Unlock()
	if left, _ := filepath.Glob(nginxSites + "/" + p.Name + "/*.conf"); len(left) > 0 {
		return nil, errors.New("the owner still has sites")
	}
	u, err := user.Lookup(p.Name)
	if err != nil {
		return map[string]string{"status": "absent"}, nil
	}
	if KeptOwner(p.Name) {
		// Only the panel forgets it: whatever runs under it goes on.
		return map[string]string{"status": "kept"}, nil
	}
	if u.HomeDir != WWWRoot+"/"+p.Name {
		return nil, errors.New("not a site owner account")
	}
	removeOwnerLimits(ctx, p.Name, u.Uid)
	_, _ = run(ctx, time.Minute, "pkill", "-u", p.Name)
	_, _ = run(ctx, time.Minute, "crontab", "-u", p.Name, "-r")
	_ = os.Remove(sshKeysDir + "/" + p.Name)
	if out, err := run(ctx, time.Minute, "userdel", "--", p.Name); err != nil {
		return nil, fmt.Errorf("userdel: %s", strings.TrimSpace(string(out)))
	}
	// userdel keeps the group while nginx/Apache are members of it.
	_, _ = run(ctx, time.Minute, "groupdel", "--", p.Name)
	_ = os.Remove(nginxSites + "/" + p.Name)
	_ = os.Remove(apacheSites + "/" + p.Name)
	if p.RemoveHome {
		if err := os.RemoveAll(u.HomeDir); err != nil {
			return nil, err
		}
	} else if err := closeLeftHome(u.HomeDir); err != nil {
		return nil, fmt.Errorf("closing the folder left behind: %w", err)
	}
	return map[string]string{"status": "removed"}, nil
}

// closeLeftHome shuts the folder of a removed owner to all but root. The
// next account may get the removed one's number, and with it its files.
// ensureSysUser opens the folder again for an owner of the same name.
func closeLeftHome(home string) error {
	if _, err := os.Lstat(home); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return ensureRealDir(home, os.Geteuid(), os.Getegid(), 0o700)
}

// closeLeftHomes does it for owners removed before the panel did.
func closeLeftHomes(root string, known func(name string) bool, log *slog.Logger) {
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		home := root + "/" + e.Name()
		if !ValidSysUser(e.Name()) || !leftHome(home) || known(e.Name()) {
			continue
		}
		if err := closeLeftHome(home); err != nil {
			log.Warn("closing the folder of a removed owner", "folder", home, "err", err)
		}
	}
}

// accountExists is true too when it cannot be told.
func accountExists(name string) bool {
	_, err := user.Lookup(name)
	var none user.UnknownUserError
	return !errors.As(err, &none)
}

// leftHome: made by ensureSysUser, and not closed yet.
func leftHome(home string) bool {
	gid := -1
	for _, d := range []string{home, home + "/data", home + "/data/logs"} {
		st, err := os.Lstat(d)
		if err != nil || !st.IsDir() || st.Mode().Perm() != 0o750 {
			return false
		}
		sys, ok := st.Sys().(*syscall.Stat_t)
		if !ok || int(sys.Uid) != os.Geteuid() || (gid >= 0 && int(sys.Gid) != gid) {
			return false
		}
		gid = int(sys.Gid)
	}
	return gid >= 1000
}

// ---------------------------------------------------------------- logs

type SiteLogParams struct {
	History bool   `json:"history,omitempty"`
	Start   int64  `json:"start,omitempty"` // with Report: only the records of [Start, End)
	End     int64  `json:"end,omitempty"`
	Whole   int64  `json:"whole,omitempty"`  // with Start: records before it may be left out when there are too many
	Report  bool   `json:"report,omitempty"` // larger tail for local aggregation, never set by the log viewer
	Domain  string `json:"domain"`
	User    string `json:"user"`
	Log     string `json:"log"` // frontend.access | frontend.error | backend.access | backend.error | php.error
	Lines   int    `json:"lines"`
	// From: with a byte offset from an earlier answer, only what was written
	// since (the tail again when the log was rotated or truncated).
	From int64 `json:"from"`
}

// ValidSiteLog reports whether the panel shows a log of this kind.
func ValidSiteLog(kind string) bool { return logKinds[kind] }

var logKinds = map[string]bool{"frontend.access": true, "frontend.error": true, "backend.access": true, "backend.error": true, "php.error": true}

// handleSiteLog returns the last lines of one site log.
func handleSiteLog(ctx context.Context, params json.RawMessage) (any, error) {
	var p SiteLogParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if !ValidDomain(p.Domain) || !ValidSysUser(p.User) || !logKinds[p.Log] {
		return nil, errors.New("invalid log")
	}
	if p.Lines <= 0 || p.Lines > 2000 {
		p.Lines = 200
	}
	path := fmt.Sprintf("%s/%s-%s.log", (&SiteSpec{User: p.User}).LogDir(), p.Domain, p.Log)
	if p.Report && p.Log == "frontend.access" {
		if p.Start > 0 {
			return reportDay(ctx, path, p.Start, max(p.Start, p.Whole), p.End)
		}
		return reportLogs(ctx, path, p.History)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]any{"lines": []string{}, "size": 0}, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, _ := f.Stat()
	const window = 512 << 10
	off := int64(0)
	if st.Size() > window {
		off = st.Size() - window
	}
	follow := p.From > 0 && p.From <= st.Size()
	if follow {
		if p.From == st.Size() {
			return map[string]any{"lines": []string{}, "size": st.Size(), "path": path, "appended": true}, nil
		}
		off = max(p.From, off)
	}
	buf, err := io.ReadAll(io.NewSectionReader(f, off, st.Size()-off))
	if err != nil {
		return nil, err
	}
	// A line still being written waits for the next call.
	end := st.Size()
	if follow {
		if i := strings.LastIndexByte(string(buf), '\n'); i >= 0 {
			buf, end = buf[:i+1], off+int64(i+1)
		} else {
			return map[string]any{"lines": []string{}, "size": p.From, "path": path, "appended": true}, nil
		}
	}
	lines := strings.Split(strings.TrimRight(string(buf), "\n"), "\n")
	if off > 0 && off != p.From && len(lines) > 0 {
		lines = lines[1:] // first line is probably cut
	}
	truncated := off > 0 || len(lines) > p.Lines
	if len(lines) > p.Lines {
		lines = lines[len(lines)-p.Lines:]
	}
	if len(lines) == 1 && lines[0] == "" {
		lines = []string{}
	}
	return map[string]any{"lines": lines, "size": end, "path": path, "appended": follow, "truncated": truncated}, nil
}

// nginxWorkers lists the PIDs of nginx workers that accept connections.
func nginxWorkers() map[string]bool {
	pids := map[string]bool{}
	dirs, _ := filepath.Glob("/proc/[0-9]*")
	for _, d := range dirs {
		cmd, err := os.ReadFile(d + "/cmdline")
		if err == nil && strings.HasPrefix(string(cmd), "nginx: worker process") && !strings.Contains(string(cmd), "shutting down") {
			pids[filepath.Base(d)] = true
		}
	}
	return pids
}

// waitNewWorkers returns once nginx runs workers started after a reload, so
// the new configuration is live when the panel reports success.
func waitNewWorkers(before map[string]bool) {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		now := nginxWorkers()
		fresh := len(now) > 0
		for pid := range now {
			if before[pid] {
				fresh = false
				break
			}
		}
		if fresh {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}
