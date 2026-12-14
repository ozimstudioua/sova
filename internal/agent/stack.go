package agent

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// basePackages is the web stack every SOVA server gets:
// nginx in front, Apache behind it for .htaccess sites, PHP-FPM.
var basePackages = []string{
	"nginx", "apache2", "php-fpm", "php-cli", "php-mysql", "php-curl", "php-gd", "php-mbstring",
	"php-xml", "php-zip", "php-intl", "php-bcmath", "logrotate", "curl", "ca-certificates",
}

// phpExtensions are installed with every additional PHP version.
var phpExtensions = []string{"cli", "fpm", "mysql", "curl", "gd", "mbstring", "xml", "zip", "intl", "bcmath", "opcache"}

const acmeRoot = "/var/lib/sova-acme"
const defaultPageDir = "/usr/share/sova/default"

func aptEnv() []string {
	return []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C.UTF-8", "DEBIAN_FRONTEND=noninteractive", "NEEDRESTART_MODE=" + needrestartMode(needrestartDir)}
}

const needrestartDir = "/etc/needrestart"

var needrestartRe = regexp.MustCompile(`(?m)^\s*\$nrconf\{\s*['"]?restart['"]?\s*\}\s*=\s*['"]([ali])['"]`)

// needrestartMode: whether services using libraries a package run replaced
// are restarted: yes ("a"), unless the administrator chose otherwise. Their
// "l" (list only) keeps a database or another program of theirs running;
// "i" (ask) has nobody to ask here, so it means the same.
func needrestartMode(dir string) string {
	files, _ := filepath.Glob(dir + "/conf.d/*.conf") // sorted; the last one wins
	mode := "a"
	for _, f := range append([]string{dir + "/needrestart.conf"}, files...) {
		b, _ := os.ReadFile(f)
		for _, m := range needrestartRe.FindAllSubmatch(b, -1) {
			mode = string(m[1])
		}
	}
	if mode != "a" {
		return "l"
	}
	return mode
}

func runEnv(ctx context.Context, timeout time.Duration, env []string, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = env
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.Bytes(), err
}

func aptGet(ctx context.Context, args ...string) error {
	full := append([]string{"-y", "-q", "-o", "DPkg::Lock::Timeout=600",
		"-o", "Dpkg::Options::=--force-confdef", "-o", "Dpkg::Options::=--force-confold"}, args...)
	out, err := aptRun(ctx, full, args[0])
	if err != nil && strings.Contains(string(out), "dpkg was interrupted") {
		// Common on a fresh server whose first upgrade was cut short:
		// finish it, then try again.
		if fix, ferr := runEnv(ctx, 30*time.Minute, aptEnv(), "dpkg", "--force-confdef", "--force-confold", "--configure", "-a"); ferr != nil {
			return fmt.Errorf("dpkg --configure -a: %s", strings.TrimSpace(string(fix)))
		}
		out, err = aptRun(ctx, full, args[0])
	}
	if errors.Is(err, errDBServerLost) {
		return err
	}
	if err != nil {
		tail := strings.TrimSpace(string(out))
		if len(tail) > 1500 {
			tail = tail[len(tail)-1500:]
		}
		return fmt.Errorf("apt-get %s: %s", args[0], tail)
	}
	return nil
}

var errDBServerLost = errors.New("stopped before changing anything")

// aptRun runs apt-get, first making sure it would not take a database server
// away: installing MariaDB removes MySQL and the other way round, and with
// -y nobody is asked.
func aptRun(ctx context.Context, full []string, action string) ([]byte, error) {
	if action != "update" {
		sim, err := runEnv(ctx, 5*time.Minute, aptEnv(), "apt-get", append([]string{"-s"}, full...)...)
		if err != nil {
			if action != "install" {
				return sim, err
			}
			// Another apt may be halfway through: the real one waits for it,
			// and may then remove nothing at all.
			full = append([]string{"--no-remove"}, full...)
		} else if lost := lostDBServers(string(sim)); len(lost) > 0 {
			return sim, fmt.Errorf("%w: apt would remove the database server %s", errDBServerLost, strings.Join(lost, ", "))
		}
	}
	return runEnv(ctx, 30*time.Minute, aptEnv(), "apt-get", full...)
}

func installed(pkg string) bool {
	out, err := exec.Command("dpkg-query", "-W", "-f=${Status}", pkg).Output()
	return err == nil && strings.Contains(string(out), "install ok installed")
}

// installQuietly installs packages without letting them start services on
// their default ports first (Apache would take port 80 from nginx).
func installQuietly(ctx context.Context, pkgs []string) error {
	var missing []string
	for _, p := range pkgs {
		if !installed(p) {
			missing = append(missing, p)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	const policy = "/usr/sbin/policy-rc.d"
	if _, err := os.Stat(policy); errors.Is(err, os.ErrNotExist) {
		if err := os.WriteFile(policy, []byte("#!/bin/sh\n# temporary, by SOVA installer\nexit 101\n"), 0o755); err == nil {
			defer os.Remove(policy)
		}
	}
	if err := aptGet(ctx, "update"); err != nil {
		return err
	}
	return aptGet(ctx, append([]string{"install", "--no-install-recommends"}, missing...)...)
}

func writeIfChanged(path string, data []byte, mode os.FileMode) (bool, error) {
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, data) {
		if fi, err := os.Stat(path); err == nil && fi.Mode().Perm() != mode.Perm() {
			err := os.Chmod(path, mode)
			markOwn(path)
			return false, err
		}
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	if err := os.WriteFile(path, data, mode); err != nil {
		return false, err
	}
	err := os.Chmod(path, mode) // not narrowed by the agent's umask
	markOwn(path)
	return true, err
}

func hasIPv6() bool {
	b, err := os.ReadFile("/proc/net/if_inet6")
	return err == nil && len(bytes.TrimSpace(b)) > 0
}

// SetupStack installs and configures nginx, Apache and PHP-FPM for SOVA.
// It is idempotent: the installer runs it on every install and upgrade.
func SetupStack(ctx context.Context, logf func(string, ...any)) error {
	configMu.Lock()
	defer configMu.Unlock()

	logf("installing packages (nginx, Apache, PHP-FPM)")
	if err := installQuietly(ctx, basePackages); err != nil {
		return err
	}

	logf("configuring Apache as the backend on 127.0.0.1:81")
	files := map[string]string{
		"/etc/apache2/ports.conf": "# Managed by SOVA: Apache only serves nginx, on loopback.\nListen 127.0.0.1:81\n",
		"/etc/apache2/conf-available/sova.conf": `# Managed by SOVA
ServerTokens Prod
ServerSignature Off
ServerName localhost
RemoteIPHeader X-Real-IP
RemoteIPInternalProxy 127.0.0.1 ::1
# nginx terminates TLS; tell PHP the visitor used HTTPS.
SetEnvIf X-Forwarded-Proto "^https$" HTTPS=on

# Requests for unknown names never fall through to a real site.
<VirtualHost 127.0.0.1:81>
    ServerName sova-default.invalid
    DocumentRoot ` + defaultPageDir + `
    <Directory ` + defaultPageDir + `>
        Require all granted
    </Directory>
</VirtualHost>

IncludeOptional /etc/apache2/sova-sites/*/*.conf
`,
	}
	for path, body := range files {
		if _, err := writeIfChanged(path, []byte(body), 0o644); err != nil {
			return err
		}
	}
	for _, args := range [][]string{
		{"a2dissite", "-q", "000-default"},
		{"a2enmod", "-q", "proxy", "proxy_fcgi", "setenvif", "rewrite", "headers", "remoteip", "expires"},
		{"a2enconf", "-q", "sova"},
	} {
		if out, err := run(ctx, time.Minute, args[0], args[1:]...); err != nil && !strings.Contains(string(out), "does not exist") {
			return fmt.Errorf("%s: %s", args[0], strings.TrimSpace(string(out)))
		}
	}

	logf("configuring nginx")
	listen, listenDefault := "listen 80;\n", "listen 80 default_server;\n"
	if hasIPv6() {
		listen += "listen [::]:80;\n"
		listenDefault += "listen [::]:80 default_server;\n"
	}
	// TLS listeners. "http2 on" exists from nginx 1.25.1; older versions take
	// it as a listen flag. ssl_reject_handshake (1.19.4+) refuses unknown names
	// instead of showing them some other site's certificate.
	nv := nginxVersion(ctx)
	listenSSL, defaultSSL := "listen 443 ssl;\n", "listen 443 ssl default_server;\n"
	if hasIPv6() {
		listenSSL += "listen [::]:443 ssl;\n"
		defaultSSL += "listen [::]:443 ssl default_server;\n"
	}
	listenSSL += "include /etc/nginx/sova-snippets/tls.conf;\n"
	if nv >= 1_025_001 {
		listenSSL += "http2 on;\n"
	} else {
		listenSSL = strings.ReplaceAll(listenSSL, " ssl;", " ssl http2;")
		defaultSSL = strings.ReplaceAll(defaultSSL, " ssl default_server;", " ssl http2 default_server;")
	}
	defaultTLS := "    include /etc/nginx/sova-snippets/tls.conf;\n    ssl_reject_handshake on;\n"
	if nv < 1_019_004 {
		if err := ensureFallbackCert(); err != nil {
			return err
		}
		defaultTLS = "    include /etc/nginx/sova-snippets/tls.conf;\n    ssl_certificate " + SSLRoot + "/default/fullchain.pem;\n    ssl_certificate_key " + SSLRoot + "/default/key.pem;\n"
	}
	nginx := map[string]string{
		"/etc/nginx/sova-snippets/listen-ssl.conf": listenSSL,
		// Server level on purpose: the distribution's nginx.conf sets some of
		// these at http level (TLS 1.0 included), and server level overrides it.
		"/etc/nginx/sova-snippets/tls.conf": `# Mozilla "intermediate" TLS settings
ssl_protocols TLSv1.2 TLSv1.3;
ssl_ciphers ECDHE-ECDSA-AES128-GCM-SHA256:ECDHE-RSA-AES128-GCM-SHA256:ECDHE-ECDSA-AES256-GCM-SHA384:ECDHE-RSA-AES256-GCM-SHA384:ECDHE-ECDSA-CHACHA20-POLY1305:ECDHE-RSA-CHACHA20-POLY1305:DHE-RSA-AES128-GCM-SHA256:DHE-RSA-AES256-GCM-SHA384;
ssl_prefer_server_ciphers off;
ssl_session_cache shared:SOVA:10m;
ssl_session_timeout 1d;
ssl_session_tickets off;
`,
		"/etc/nginx/sova-snippets/listen.conf":         listen,
		"/etc/nginx/sova-snippets/listen-default.conf": listenDefault,
		"/etc/nginx/sova-snippets/acme.conf": `# Let's Encrypt HTTP-01 challenges for every site.
location ^~ /.well-known/acme-challenge/ {
    root ` + acmeRoot + `;
    default_type text/plain;
    try_files $uri =404;
}
`,
		"/etc/nginx/sova-snippets/proxy.conf": `proxy_http_version 1.1;
proxy_set_header Host $host;
proxy_set_header X-Real-IP $remote_addr;
proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
proxy_set_header X-Forwarded-Proto $scheme;
proxy_set_header Upgrade $http_upgrade;
proxy_set_header Connection $connection_upgrade;
`,
		"/etc/nginx/conf.d/sova.conf": `# Managed by SOVA
` + nginxHTTPDefaults() + `
map $http_upgrade $connection_upgrade {
    default upgrade;
    ''      close;
}

# Any name without a site gets a short explanation instead of a random site.
server {
    include /etc/nginx/sova-snippets/listen-default.conf;
    server_name _;
    root ` + defaultPageDir + `;
    include /etc/nginx/sova-snippets/acme.conf;
    location / {
        try_files /index.html =404;
    }
}

server {
` + indent(defaultSSL) + defaultTLS + `    server_name _;
    return 444;
}

include /etc/nginx/sova-sites/*/*.conf;
`,
		defaultPageDir + "/index.html": defaultPage,
		"/etc/logrotate.d/sova-sites": `# Managed by SOVA
` + siteLogGlobs() + ` {
    su root root
    weekly
    rotate 8
    missingok
    notifempty
    compress
    delaycompress
    copytruncate
}
`,
	}
	for path, body := range nginx {
		if _, err := writeIfChanged(path, []byte(body), 0o644); err != nil {
			return err
		}
	}
	_ = os.Remove("/etc/nginx/sites-enabled/default")
	if err := os.MkdirAll(SSLRoot, 0o700); err != nil {
		return err
	}
	for _, d := range []string{nginxSites, apacheSites, acmeRoot, acmeRoot + "/.well-known/acme-challenge", WWWRoot} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}

	logf("checking and starting services")
	if out, err := run(ctx, time.Minute, "nginx", "-t", "-q"); err != nil {
		return fmt.Errorf("nginx configuration: %s", strings.TrimSpace(string(out)))
	}
	if out, err := run(ctx, time.Minute, "apache2ctl", "-t"); err != nil {
		return fmt.Errorf("Apache configuration: %s", strings.TrimSpace(string(out)))
	}
	units := []string{"apache2", "nginx"}
	if v := defaultPHP(); v != "" {
		units = append([]string{"php" + v + "-fpm"}, units...)
	}
	for _, u := range units {
		if out, err := run(ctx, 2*time.Minute, "systemctl", "enable", "--quiet", u); err != nil {
			return fmt.Errorf("enable %s: %s", u, strings.TrimSpace(string(out)))
		}
		if out, err := run(ctx, 2*time.Minute, "systemctl", "reload-or-restart", u); err != nil {
			return fmt.Errorf("start %s: %s", u, strings.TrimSpace(string(out)))
		}
	}
	return nginxTookPorts(ctx, logf)
}

// nginxTookPorts makes sure the running nginx has the configuration just
// written. An nginx that listened on the server's address only (sites of
// another panel) cannot add port 80 for all addresses on a reload: it keeps
// the old configuration, then and on every later reload, and systemctl still
// reports success. A restart takes the ports anew.
func nginxTookPorts(ctx context.Context, logf func(string, ...any)) error {
	listening := func() bool {
		for range 10 {
			c, err := net.DialTimeout("tcp", "127.0.0.1:80", time.Second)
			if err == nil {
				c.Close()
				return true
			}
			time.Sleep(200 * time.Millisecond)
		}
		return false
	}
	if listening() {
		return nil
	}
	logf("nginx kept its old ports: restarting it")
	if out, err := run(ctx, 2*time.Minute, "systemctl", "restart", "nginx"); err != nil {
		return fmt.Errorf("restart nginx: %s", strings.TrimSpace(string(out)))
	}
	if !listening() {
		return errors.New("nginx does not listen on port 80: see /var/log/nginx/error.log")
	}
	return nil
}

// siteLogGlobs are the logs the panel's sites write, by name: other files
// in an owner's logs folder may belong to programs that rotate their own.
func siteLogGlobs() string {
	var l []string
	for _, k := range []string{"frontend.access", "frontend.error", "backend.access", "backend.error", "php.error"} {
		l = append(l, WWWRoot+"/*/data/logs/*-"+k+".log")
	}
	return strings.Join(append(l, keptLogRoot+"/*/*.log"), " ")
}

// NoSiteTitle is the title of the page for names no site here has.
const NoSiteTitle = "Сайт не знайдено"

const defaultPage = `<!doctype html>
<html lang="uk"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex"><title>` + NoSiteTitle + `</title>
<style>body{margin:0;min-height:100vh;display:grid;place-items:center;background:#11141f;color:#e6e9f2;font:16px/1.5 system-ui,sans-serif}
main{max-width:32rem;padding:2rem}h1{font-size:1.5rem;margin:0 0 .5rem}p{color:#aeb5c6}</style></head>
<body><main><h1>Тут немає сайту</h1><p>На цьому сервері не налаштовано сайт для цієї адреси.</p>
<p lang="en">No site is configured for this address on this server.</p></main></body></html>
`

// ---------------------------------------------------------------- PHP

// PHPVersion is one PHP branch the server has or can install.
type PHPVersion struct {
	Version   string `json:"version"`
	Installed bool   `json:"installed"`
	Default   bool   `json:"default"`
}

// StackInfo describes the web stack.
type StackInfo struct {
	Nginx      bool         `json:"nginx"`
	Apache     bool         `json:"apache"`
	PHP        []PHPVersion `json:"php"`
	ExtraRepo  bool         `json:"extra_repo"` // Ondřej Surý's PHP repository enabled
	Distro     string       `json:"distro"`
	DefaultPHP string       `json:"default_php"`
}

var fpmPkgRe = regexp.MustCompile(`^php(\d\.\d)-fpm$`)

// defaultPHP is the branch the distribution's php-fpm package points to.
func defaultPHP() string {
	out, err := exec.Command("dpkg-query", "-W", "-f=${Depends}", "php-fpm").Output()
	if err == nil {
		if m := regexp.MustCompile(`php(\d\.\d)-fpm`).FindStringSubmatch(string(out)); m != nil {
			return m[1]
		}
	}
	out, _ = exec.Command("apt-cache", "depends", "php-fpm").Output()
	if m := regexp.MustCompile(`php(\d\.\d)-fpm`).FindStringSubmatch(string(out)); m != nil {
		return m[1]
	}
	return ""
}

func osRelease() map[string]string {
	m := map[string]string{}
	f, err := os.Open("/etc/os-release")
	if err != nil {
		return m
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), "="); ok {
			m[k] = strings.Trim(v, `"`)
		}
	}
	return m
}

func extraRepoEnabled() bool {
	matches, _ := filepath.Glob("/etc/apt/sources.list.d/*")
	for _, f := range matches {
		b, _ := os.ReadFile(f)
		if bytes.Contains(b, []byte("ondrej/php")) || bytes.Contains(b, []byte("packages.sury.org/php")) {
			return true
		}
	}
	return false
}

func stackInfo() StackInfo {
	info := StackInfo{Nginx: installed("nginx"), Apache: installed("apache2"), ExtraRepo: extraRepoEnabled(), DefaultPHP: defaultPHP()}
	osr := osRelease()
	info.Distro = osr["ID"]
	seen := map[string]bool{}
	if out, err := exec.Command("apt-cache", "pkgnames", "php").Output(); err == nil {
		for _, name := range strings.Fields(string(out)) {
			if m := fpmPkgRe.FindStringSubmatch(name); m != nil && phpVerRe.MatchString(m[1]) {
				seen[m[1]] = true
			}
		}
	}
	dirs, _ := filepath.Glob("/etc/php/*/fpm")
	for _, d := range dirs {
		v := filepath.Base(filepath.Dir(d))
		if phpVerRe.MatchString(v) {
			seen[v] = true
		}
	}
	for v := range seen {
		_, err := os.Stat(fpmBinary(v))
		info.PHP = append(info.PHP, PHPVersion{Version: v, Installed: err == nil, Default: v == info.DefaultPHP})
	}
	sort.Slice(info.PHP, func(i, j int) bool { return info.PHP[i].Version > info.PHP[j].Version })
	return info
}

func handleStackInfo(context.Context, json.RawMessage) (any, error) { return stackInfo(), nil }

// handlePHPRepoEnable adds Ondřej Surý's repository, the usual source of
// additional PHP versions on Debian and Ubuntu.
func handlePHPRepoEnable(ctx context.Context, _ json.RawMessage) (any, error) {
	configMu.Lock()
	defer configMu.Unlock()
	if extraRepoEnabled() {
		return map[string]string{"status": "already enabled"}, nil
	}
	osr := osRelease()
	switch osr["ID"] {
	case "ubuntu":
		if err := installQuietly(ctx, []string{"software-properties-common"}); err != nil {
			return nil, err
		}
		if out, err := runEnv(ctx, 5*time.Minute, aptEnv(), "add-apt-repository", "-y", "ppa:ondrej/php"); err != nil {
			return nil, fmt.Errorf("add-apt-repository: %s", strings.TrimSpace(string(out)))
		}
	case "debian":
		codename := osr["VERSION_CODENAME"]
		if !regexp.MustCompile(`^[a-z]+$`).MatchString(codename) {
			return nil, errors.New("unknown Debian release")
		}
		key := "/usr/share/keyrings/debsuryorg-archive-keyring.gpg"
		tmp, err := os.MkdirTemp("", "sova-repo-") // root's own folder: nobody can swap the file
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(tmp)
		deb := tmp + "/debsuryorg-keyring.deb"
		if out, err := run(ctx, 5*time.Minute, "curl", "-fsSL", "-o", deb, "https://packages.sury.org/debsuryorg-archive-keyring.deb"); err != nil {
			return nil, fmt.Errorf("download keyring: %s", strings.TrimSpace(string(out)))
		}
		if out, err := run(ctx, 5*time.Minute, "dpkg", "-i", deb); err != nil {
			return nil, fmt.Errorf("install keyring: %s", strings.TrimSpace(string(out)))
		}
		src := fmt.Sprintf("deb [signed-by=%s] https://packages.sury.org/php/ %s main\n", key, codename)
		if err := os.WriteFile("/etc/apt/sources.list.d/php.list", []byte(src), 0o644); err != nil {
			return nil, err
		}
	default:
		return nil, errors.New("unsupported distribution")
	}
	if err := aptGet(ctx, "update"); err != nil {
		return nil, err
	}
	return map[string]string{"status": "enabled"}, nil
}

type PHPInstallParams struct {
	Version string `json:"version"`
}

func handlePHPInstall(ctx context.Context, params json.RawMessage) (any, error) {
	var p PHPInstallParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if !phpVerRe.MatchString(p.Version) {
		return nil, errors.New("invalid PHP version")
	}
	available := map[string]bool{}
	out, _ := exec.Command("apt-cache", "pkgnames", "php"+p.Version).Output()
	for _, n := range strings.Fields(string(out)) {
		available[n] = true
	}
	if !available["php"+p.Version+"-fpm"] {
		return nil, fmt.Errorf("PHP %s is not available from the configured repositories", p.Version)
	}
	var pkgs []string
	for _, ext := range phpExtensions {
		if name := "php" + p.Version + "-" + ext; available[name] {
			pkgs = append(pkgs, name)
		}
	}
	configMu.Lock()
	defer configMu.Unlock()
	if err := installQuietly(ctx, pkgs); err != nil {
		return nil, err
	}
	unit := "php" + p.Version + "-fpm"
	_, _ = run(ctx, time.Minute, "systemctl", "enable", "--quiet", unit)
	if out, err := run(ctx, 2*time.Minute, "systemctl", "restart", unit); err != nil {
		return nil, fmt.Errorf("start %s: %s", unit, strings.TrimSpace(string(out)))
	}
	return map[string]string{"status": "installed"}, nil
}

func indent(lines string) string {
	var b strings.Builder
	for _, l := range strings.Split(strings.TrimRight(lines, "\n"), "\n") {
		b.WriteString("    " + l + "\n")
	}
	return b.String()
}

// nginxVersion returns 1.24.0 as 1_024_000, or 0 when unknown.
func nginxVersion(ctx context.Context) int {
	out, _ := run(ctx, 10*time.Second, "nginx", "-v")
	m := regexp.MustCompile(`nginx/(\d+)\.(\d+)\.(\d+)`).FindStringSubmatch(string(out))
	if m == nil {
		return 0
	}
	a, _ := strconv.Atoi(m[1])
	b, _ := strconv.Atoi(m[2])
	c, _ := strconv.Atoi(m[3])
	return a*1_000_000 + b*1_000 + c
}

// ensureFallbackCert makes a self-signed certificate for the default TLS
// server on nginx versions without ssl_reject_handshake.
func ensureFallbackCert() error {
	dir := SSLRoot + "/default"
	if _, err := os.Stat(dir + "/fullchain.pem"); err == nil {
		return nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: "sova-default.invalid"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().AddDate(20, 0, 0),
		DNSNames:     []string{"sova-default.invalid"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return err
	}
	kb, _ := x509.MarshalPKCS8PrivateKey(key)
	if err := writeSecret(dir+"/key.pem", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb})); err != nil {
		return err
	}
	return writeSecret(dir+"/fullchain.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// nginxHTTPDefaults returns SOVA's http-level settings, leaving out any the
// distribution's nginx.conf already sets (Debian 13 sets server_tokens off):
// nginx refuses a directive given twice.
func nginxHTTPDefaults() string {
	main, _ := os.ReadFile("/etc/nginx/nginx.conf")
	set := map[string]bool{}
	for _, line := range strings.Split(string(main), "\n") {
		if f := strings.Fields(line); len(f) > 0 && !strings.HasPrefix(f[0], "#") {
			set[strings.TrimSuffix(f[0], ";")] = true
		}
	}
	var b strings.Builder
	for _, d := range [][2]string{
		{"server_names_hash_bucket_size", "128"},
		{"server_names_hash_max_size", "4096"},
		{"server_tokens", "off"},
	} {
		if !set[d[0]] {
			b.WriteString(d[0] + " " + d[1] + ";\n")
		}
	}
	return b.String()
}
