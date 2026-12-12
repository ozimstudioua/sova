package agent

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// One-click CMS installs into an empty site folder. Everything that touches
// the site's files runs as the site owner: the download (curl), unpacking
// (the file manager's safe extractor, no links), copying and the CMS's own
// command-line installer with the site's PHP. The panel makes the database
// first and passes its credentials.

type CMSInstallParams struct {
	CMS     string `json:"cms"` // wordpress | joomla | opencart | drupal
	Owner   string `json:"owner"`
	Domain  string `json:"domain"`
	DocRoot string `json:"doc_root"` // under www/
	PHP     string `json:"php"`      // the site's PHP version
	HTTPS   bool   `json:"https"`
	Lang    string `json:"lang"` // uk | en
	Title   string `json:"title"`

	DBName     string `json:"db_name"`
	DBUser     string `json:"db_user"`
	DBPassword string `json:"db_password"`

	AdminLogin    string `json:"admin_login"`
	AdminEmail    string `json:"admin_email"`
	AdminPassword string `json:"admin_password"`
}

type CMSInstallResult struct {
	Version  string   `json:"version"`
	AdminURL string   `json:"admin_url"`
	Finish   bool     `json:"finish"`            // the last steps are in the browser (Drupal)
	WebDir   string   `json:"web_dir,omitempty"` // the site must be served from this subfolder
	Steps    []string `json:"steps"`
}

// CMSList is what the panel offers, with the PHP extensions each needs.
var CMSList = map[string][]string{
	"wordpress": {"mysql", "gd", "curl", "mbstring", "xml", "zip", "intl"},
	"joomla":    {"mysql", "gd", "curl", "mbstring", "xml", "zip", "intl"},
	"opencart":  {"mysql", "gd", "curl", "mbstring", "xml", "zip"},
	"drupal":    {"mysql", "gd", "curl", "mbstring", "xml", "zip"},
}

var (
	cmsLoginRe = regexp.MustCompile(`^[A-Za-z0-9_.@-]{3,60}$`)
	cmsLangRe  = regexp.MustCompile(`^(uk|en)$`)
)

func (p *CMSInstallParams) validate() error {
	switch {
	case CMSList[p.CMS] == nil:
		return errors.New("unknown CMS")
	case !ValidSysUser(p.Owner), !ValidDomain(p.Domain), !ValidDocRoot(p.DocRoot), !phpVerRe.MatchString(p.PHP):
		return errors.New("invalid site")
	case !ValidDBName(p.DBName), !ValidDBUser(p.DBUser), !ValidDBPassword(p.DBPassword):
		return errors.New("invalid database")
	case !cmsLoginRe.MatchString(p.AdminLogin), !ValidMailAddress(strings.ToLower(p.AdminEmail)):
		return errors.New("invalid administrator")
	case len(p.AdminPassword) < 12 || len(p.AdminPassword) > 128 || strings.ContainsAny(p.AdminPassword, "\x00\r\n"):
		return errors.New("the administrator password needs 12–128 characters")
	case !cmsLangRe.MatchString(p.Lang):
		return errors.New("invalid language")
	case len(p.Title) == 0 || len(p.Title) > 120 || strings.ContainsAny(p.Title, "\x00\r\n"):
		return errors.New("invalid site title")
	}
	return nil
}

// cmsJob is one install in progress.
type cmsJob struct {
	p      *CMSInstallParams
	su     *sysUser
	home   string // /var/www/<owner>
	dir    string // the site folder
	tmp    string // a fresh folder under the owner's tmp
	php    string
	steps  []string
	copied bool // files went into the site folder
}

var composerPHPRe = regexp.MustCompile(`^\s*(?:>=|\^|~)\s*([0-9]+)\.([0-9]+)`)

// phpFits refuses a package whose composer.json asks for a newer PHP than
// the site's, before anything is copied.
func (j *cmsJob) phpFits(ctx context.Context, from string) error {
	for _, f := range []string{from + "/composer.json", from + "/web/core/composer.json", from + "/core/composer.json"} {
		data, err := j.owner(ctx, time.Minute, nil, "/bin/cat", "--", f)
		if err != nil {
			continue
		}
		var c struct {
			Require map[string]string `json:"require"`
		}
		if json.Unmarshal(data, &c) != nil {
			continue
		}
		m := composerPHPRe.FindStringSubmatch(c.Require["php"])
		if m == nil {
			continue
		}
		need := m[1] + "." + m[2]
		var sMaj, sMin, nMaj, nMin int
		fmt.Sscanf(j.p.PHP, "%d.%d", &sMaj, &sMin)
		fmt.Sscanf(need, "%d.%d", &nMaj, &nMin)
		if sMaj < nMaj || sMaj == nMaj && sMin < nMin {
			return fmt.Errorf("PHP_TOO_OLD %s: this version needs PHP %s or newer, the site runs PHP %s", need, need, j.p.PHP)
		}
	}
	return nil
}

func (j *cmsJob) logf(f string, a ...any) { j.steps = append(j.steps, fmt.Sprintf(f, a...)) }

// owner runs a command as the site owner with a time limit of its own.
func (j *cmsJob) owner(ctx context.Context, timeout time.Duration, stdin []byte, name string, args ...string) ([]byte, error) {
	out, err := asUserFor(ctx, timeout, j.su, stdin, name, args...)
	if err != nil {
		return out, fmt.Errorf("%s: %v: %s", filepath.Base(name), err, errorLines(string(out)))
	}
	return out, nil
}

// errorLines keeps what explains a failure: the lines naming an error (PHP
// puts the reason before its stack trace), else the last ones.
func errorLines(out string) string {
	var hits []string
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		low := strings.ToLower(l)
		if !strings.HasPrefix(strings.TrimSpace(l), "#") && (strings.Contains(low, "error") || strings.Contains(low, "exception") || strings.Contains(low, "fail")) {
			hits = append(hits, strings.TrimSpace(l))
		}
	}
	if len(hits) > 0 {
		if len(hits) > 5 {
			hits = hits[:5]
		}
		return strings.Join(hits, "\n")
	}
	return lastLines(out, 6)
}

// writeFile saves a file as the owner (never following a link they made).
func (j *cmsJob) writeFile(ctx context.Context, path string, data []byte) error {
	_, err := j.owner(ctx, time.Minute, data, "/usr/bin/dd", "of="+path, "status=none")
	return err
}

func (j *cmsJob) url() string {
	if j.p.HTTPS {
		return "https://" + j.p.Domain
	}
	return "http://" + j.p.Domain
}

func handleCMSInstall(ctx context.Context, raw json.RawMessage) (any, error) {
	var p CMSInstallParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if err := p.validate(); err != nil {
		return nil, err
	}
	uid, gid, home, err := ownerAccount(p.Owner)
	if err != nil {
		return nil, err
	}
	j := &cmsJob{p: &p, su: &sysUser{Name: p.Owner, UID: uid, GID: gid}, home: home,
		dir: home + "/data/www/" + p.DocRoot, php: "/usr/bin/php" + p.PHP}
	if _, err := os.Stat(j.php); err != nil {
		return nil, fmt.Errorf("PHP %s is not installed", p.PHP)
	}
	if err := j.folderEmpty(ctx); err != nil {
		return nil, err
	}
	if err := cmsExtensions(ctx, p.PHP, CMSList[p.CMS]); err != nil {
		return nil, err
	}
	if !installed("curl") {
		if err := aptGet(ctx, "install", "curl"); err != nil {
			return nil, err
		}
	}
	j.tmp = fmt.Sprintf("%s/data/tmp/sova-cms-%s", home, randHex(6))
	if _, err := j.owner(ctx, time.Minute, nil, "/bin/mkdir", "-m", "0700", j.tmp); err != nil {
		return nil, err
	}
	defer func() { _, _ = j.owner(context.Background(), 5*time.Minute, nil, "/bin/rm", "-rf", "--", j.tmp) }()

	res := &CMSInstallResult{}
	switch p.CMS {
	case "wordpress":
		err = j.wordpress(ctx, res)
	case "joomla":
		err = j.joomla(ctx, res)
	case "opencart":
		err = j.opencart(ctx, res)
	case "drupal":
		err = j.drupal(ctx, res)
	}
	if err != nil && j.copied {
		// The folder was empty before: leave it so, ready for another try.
		if _, e := j.owner(context.Background(), 10*time.Minute, nil, "/usr/bin/find", j.dir, "-mindepth", "1", "-delete"); e == nil {
			j.logf("the site folder was emptied again")
		}
	}
	res.Steps = j.steps
	if err != nil {
		return res, err
	}
	return res, nil
}

// folderEmpty allows only what a new site starts with. It looks as the
// owner: the folder is theirs and may be a link to anywhere.
func (j *cmsJob) folderEmpty(ctx context.Context) error {
	out, err := j.owner(ctx, time.Minute, nil, "/bin/ls", "-A1", "--", j.dir+"/")
	if err != nil {
		return fmt.Errorf("the site folder: %w", err)
	}
	for _, name := range strings.Fields(string(out)) {
		switch name {
		case "index.html", ".well-known":
			continue
		}
		return fmt.Errorf("the site folder is not empty (%s): install only into a new site, or empty its folder first", name)
	}
	return nil
}

// cmsExtensions installs the PHP extensions a CMS needs.
func cmsExtensions(ctx context.Context, ver string, exts []string) error {
	var missing []string
	for _, e := range exts {
		pkg := "php" + ver + "-" + e
		if !installed(pkg) {
			missing = append(missing, pkg)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	configMu.Lock()
	defer configMu.Unlock()
	if err := installQuietly(ctx, missing); err != nil {
		return err
	}
	return restartPHP(ctx, ver)
}

// fetch downloads into the job's folder as the owner.
func (j *cmsJob) fetch(ctx context.Context, url, name string) (string, error) {
	path := j.tmp + "/" + name
	j.logf("downloading %s", url)
	_, err := j.owner(ctx, 10*time.Minute, nil, "/usr/bin/curl", "-fsSL", "--proto", "=https", "--proto-redir", "=https",
		"--max-filesize", "400M", "--retry", "2", "-o", path, url)
	return path, err
}

// unpack extracts an archive in the job's folder with the file manager's
// extractor (as the owner, links and special files skipped).
func (j *cmsJob) unpack(ctx context.Context, archive, to string) error {
	rel := func(p string) string { return strings.TrimPrefix(p, j.home+"/data/") }
	op, _ := json.Marshal(map[string]string{"op": "extract", "path": rel(archive), "to": rel(to)})
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	_, err = j.owner(ctx, 10*time.Minute, nil, exe, "fsop", j.home+"/data", string(op))
	return err
}

// install moves the unpacked CMS into the site folder.
func (j *cmsJob) install(ctx context.Context, from string) error {
	if err := j.phpFits(ctx, from); err != nil {
		return err
	}
	j.copied = true
	_, _ = j.owner(ctx, time.Minute, nil, "/bin/rm", "-f", "--", j.dir+"/index.html") // the new site's placeholder
	_, err := j.owner(ctx, 10*time.Minute, nil, "/bin/cp", "-a", "--", from+"/.", j.dir+"/")
	return err
}

// runPHP runs a PHP script, given on standard input, in the site folder.
func (j *cmsJob) runPHP(ctx context.Context, script string, args ...string) ([]byte, error) {
	full := append([]string{"-d", "memory_limit=1024M", "-d", "max_execution_time=0"}, args...)
	return j.owner(ctx, 30*time.Minute, []byte(script), j.php, full...)
}

// runCLI runs a CMS's command-line installer with its arguments passed
// through standard input, never on the command line where every local
// account could read the passwords in the process list.
func (j *cmsJob) runCLI(ctx context.Context, script string, args ...string) ([]byte, error) {
	argv := append([]string{script}, args...)
	php := `<?php
$argv = ` + phpData(argv) + `;
$argc = count($argv);
$_SERVER['argv'] = $GLOBALS['argv'] = $argv;
$_SERVER['argc'] = $GLOBALS['argc'] = $argc;
$_SERVER['SCRIPT_NAME'] = $_SERVER['SCRIPT_FILENAME'] = $_SERVER['PHP_SELF'] = $argv[0];
chdir(dirname($argv[0]));
require $argv[0];
`
	return j.runPHP(ctx, php)
}

// phpStr is a PHP single-quoted string: nothing inside is interpolated.
func phpStr(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

// phpData passes values to a PHP script without quoting troubles.
func phpData(v any) string {
	b, _ := json.Marshal(v)
	return "json_decode(base64_decode('" + base64.StdEncoding.EncodeToString(b) + "'), true)"
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%x", b)
}

func randString(n int) string {
	const abc = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"
	b := make([]byte, n)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = abc[int(b[i])%len(abc)]
	}
	return string(b)
}

// githubAsset finds the download in a project's newest stable release that has one.
func githubAsset(ctx context.Context, repo string, name *regexp.Regexp) (url, tag string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", "https://api.github.com/repos/"+repo+"/releases?per_page=30", nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", "", fmt.Errorf("GitHub %s: HTTP %d", repo, resp.StatusCode)
	}
	var rels []struct {
		Tag        string `json:"tag_name"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
		Assets     []struct {
			Name string `json:"name"`
			URL  string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&rels); err != nil {
		return "", "", err
	}
	// Releases come newest first.
	for _, rel := range rels {
		if rel.Draft || rel.Prerelease {
			continue
		}
		for _, a := range rel.Assets {
			if name.MatchString(a.Name) && strings.HasPrefix(a.URL, "https://github.com/") {
				return a.URL, rel.Tag, nil
			}
		}
	}
	return "", "", fmt.Errorf("no download in the recent releases of %s", repo)
}

// topDir returns the single folder an archive unpacked into, or dir itself.
func topDir(dir string) string {
	entries, err := os.ReadDir(dir)
	if err == nil && len(entries) == 1 && entries[0].IsDir() {
		return dir + "/" + entries[0].Name()
	}
	return dir
}

// ---- WordPress ----

func (j *cmsJob) wordpress(ctx context.Context, res *CMSInstallResult) error {
	url := "https://wordpress.org/latest.tar.gz"
	locale := ""
	if j.p.Lang == "uk" {
		url, locale = "https://uk.wordpress.org/latest-uk.tar.gz", "uk"
	}
	arc, err := j.fetch(ctx, url, "wordpress.tar.gz")
	if err != nil {
		return err
	}
	if err := j.unpack(ctx, arc, j.tmp+"/src"); err != nil {
		return err
	}
	if err := j.install(ctx, topDir(j.tmp+"/src")); err != nil {
		return err
	}
	salt := func() string { return randString(64) }
	conf := fmt.Sprintf(`<?php
// Written by SOVA when it installed WordPress.
define('DB_NAME', %s);
define('DB_USER', %s);
define('DB_PASSWORD', %s);
define('DB_HOST', 'localhost');
define('DB_CHARSET', 'utf8mb4');
define('DB_COLLATE', '');
define('AUTH_KEY', '%s');
define('SECURE_AUTH_KEY', '%s');
define('LOGGED_IN_KEY', '%s');
define('NONCE_KEY', '%s');
define('AUTH_SALT', '%s');
define('SECURE_AUTH_SALT', '%s');
define('LOGGED_IN_SALT', '%s');
define('NONCE_SALT', '%s');
$table_prefix = 'wp_';
define('WP_DEBUG', false);
define('DISALLOW_FILE_EDIT', true);
if (isset($_SERVER['HTTP_X_FORWARDED_PROTO']) && $_SERVER['HTTP_X_FORWARDED_PROTO'] === 'https') {
	$_SERVER['HTTPS'] = 'on';
}
if (!defined('ABSPATH')) {
	define('ABSPATH', __DIR__ . '/');
}
require_once ABSPATH . 'wp-settings.php';
`, phpStr(j.p.DBName), phpStr(j.p.DBUser), phpStr(j.p.DBPassword), salt(), salt(), salt(), salt(), salt(), salt(), salt(), salt())
	if err := j.writeFile(ctx, j.dir+"/wp-config.php", []byte(conf)); err != nil {
		return err
	}
	j.logf("wrote wp-config.php")
	script := `<?php
$c = ` + phpData(map[string]any{"dir": j.dir, "host": j.p.Domain, "https": j.p.HTTPS, "url": j.url(),
		"title": j.p.Title, "user": j.p.AdminLogin, "email": j.p.AdminEmail, "pass": j.p.AdminPassword, "locale": locale}) + `;
chdir($c['dir']);
$_SERVER['HTTP_HOST'] = $c['host'];
$_SERVER['REQUEST_URI'] = '/';
$_SERVER['SERVER_PROTOCOL'] = 'HTTP/1.1';
if ($c['https']) { $_SERVER['HTTPS'] = 'on'; }
define('WP_INSTALLING', true);
require $c['dir'] . '/wp-load.php';
require_once ABSPATH . 'wp-admin/includes/upgrade.php';
if (is_blog_installed()) { fwrite(STDERR, "WordPress is already installed in this database\n"); exit(1); }
$r = wp_install($c['title'], $c['user'], $c['email'], true, '', wp_slash($c['pass']), $c['locale']);
update_option('siteurl', $c['url']);
update_option('home', $c['url']);
update_option('permalink_structure', '/%postname%/');
echo $GLOBALS['wp_version'], "\n";
`
	out, err := j.runPHP(ctx, script)
	if err != nil {
		return err
	}
	res.Version = strings.TrimSpace(string(out))
	res.AdminURL = j.url() + "/wp-admin/"
	j.logf("WordPress %s installed", res.Version)
	return nil
}

// ---- Joomla ----

func (j *cmsJob) joomla(ctx context.Context, res *CMSInstallResult) error {
	url, tag, err := githubAsset(ctx, "joomla/joomla-cms", regexp.MustCompile(`^Joomla_[0-9.]+-Stable-Full_Package\.tar\.gz$`))
	if err != nil {
		return err
	}
	arc, err := j.fetch(ctx, url, "joomla.tar.gz")
	if err != nil {
		return err
	}
	if err := j.unpack(ctx, arc, j.tmp+"/src"); err != nil {
		return err
	}
	if err := j.install(ctx, topDir(j.tmp+"/src")); err != nil {
		return err
	}
	name := strings.TrimSpace(j.p.AdminLogin)
	if _, err := j.runCLI(ctx, j.dir+"/installation/joomla.php", "install",
		"--site-name="+j.p.Title, "--admin-user="+name, "--admin-username="+j.p.AdminLogin,
		"--admin-password="+j.p.AdminPassword, "--admin-email="+j.p.AdminEmail,
		"--db-type=mysqli", "--db-host=localhost", "--db-user="+j.p.DBUser, "--db-pass="+j.p.DBPassword,
		"--db-name="+j.p.DBName, "--db-prefix=jos_", "--db-encryption=0", "--no-interaction"); err != nil {
		return err
	}
	// The installer leaves its folder when it cannot remove it.
	_, _ = j.owner(ctx, time.Minute, nil, "/bin/rm", "-rf", "--", j.dir+"/installation")
	if j.p.HTTPS {
		_, _ = j.owner(ctx, time.Minute, nil, "/bin/sed", "-i", `s/public \$force_ssl = 0;/public $force_ssl = 2;/`, j.dir+"/configuration.php")
	}
	res.Version = strings.TrimPrefix(tag, "v")
	res.AdminURL = j.url() + "/administrator/"
	j.logf("Joomla %s installed", res.Version)
	return nil
}

// ---- OpenCart ----

func (j *cmsJob) opencart(ctx context.Context, res *CMSInstallResult) error {
	url, tag, err := githubAsset(ctx, "opencart/opencart", regexp.MustCompile(`^opencart-[0-9.]+\.zip$`))
	if err != nil {
		return err
	}
	arc, err := j.fetch(ctx, url, "opencart.zip")
	if err != nil {
		return err
	}
	if err := j.unpack(ctx, arc, j.tmp+"/src"); err != nil {
		return err
	}
	src := topDir(j.tmp + "/src")
	if _, err := os.Stat(src + "/upload"); err == nil {
		src += "/upload"
	}
	if err := j.install(ctx, src); err != nil {
		return err
	}
	for _, f := range []string{"config", "admin/config"} {
		_, _ = j.owner(ctx, time.Minute, nil, "/bin/mv", "-n", "--", j.dir+"/"+f+"-dist.php", j.dir+"/"+f+".php")
	}
	if _, err := j.runCLI(ctx, j.dir+"/install/cli_install.php", "install",
		"--username", j.p.AdminLogin, "--password", j.p.AdminPassword, "--email", j.p.AdminEmail,
		"--http_server", j.url()+"/", "--db_driver", "mysqli", "--db_hostname", "localhost",
		"--db_username", j.p.DBUser, "--db_password", j.p.DBPassword, "--db_database", j.p.DBName,
		"--db_port", "3306", "--db_prefix", "oc_"); err != nil {
		return err
	}
	_, _ = j.owner(ctx, time.Minute, nil, "/bin/rm", "-rf", "--", j.dir+"/install")
	res.Version = tag
	res.AdminURL = j.url() + "/admin/"
	j.logf("OpenCart %s installed", tag)
	return nil
}

// ---- Drupal ----

var (
	drupalRelRe  = regexp.MustCompile(`(?s)<release>(.*?)</release>`)
	drupalVerRe  = regexp.MustCompile(`<version>([0-9]+\.[0-9]+\.[0-9]+)</version>`)
	drupalLinkRe = regexp.MustCompile(`<download_link>(https://ftp\.drupal\.org/files/projects/drupal-[0-9.]+\.tar\.gz)</download_link>`)
)

// drupalRelease finds the newest stable release of a major version.
func drupalRelease(ctx context.Context, major string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", "https://updates.drupal.org/release-history/drupal/current", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return "", err
	}
	// Newest first; versions with a dash are not stable.
	for _, m := range drupalRelRe.FindAllStringSubmatch(string(data), -1) {
		v, l := drupalVerRe.FindStringSubmatch(m[1]), drupalLinkRe.FindStringSubmatch(m[1])
		if v != nil && l != nil && strings.HasPrefix(v[1], major) {
			return l[1], nil
		}
	}
	return "", fmt.Errorf("no Drupal %sx release found", major)
}

// Drupal's own installer finishes in the browser; the database is filled in
// already, so only the site's name and the administrator are asked.
func (j *cmsJob) drupal(ctx context.Context, res *CMSInstallResult) error {
	// The newest Drupal, or the newest 11 when the site's PHP is too old for it.
	var src string
	for i, url := range []string{"https://www.drupal.org/download-latest/tar.gz", ""} {
		if url == "" {
			u, err := drupalRelease(ctx, "11.")
			if err != nil {
				return err
			}
			url = u
		}
		dir := fmt.Sprintf("%s/src%d", j.tmp, i)
		arc, err := j.fetch(ctx, url, fmt.Sprintf("drupal%d.tar.gz", i))
		if err != nil {
			return err
		}
		if err := j.unpack(ctx, arc, dir); err != nil {
			return err
		}
		src = topDir(dir)
		err = j.phpFits(ctx, src)
		if err == nil {
			break
		}
		if i == 1 {
			return err
		}
		j.logf("%s needs a newer PHP than the site's %s: taking Drupal 11", filepath.Base(src), j.p.PHP)
	}
	res.Version = strings.TrimPrefix(filepath.Base(src), "drupal-")
	if err := j.install(ctx, src); err != nil {
		return err
	}
	web := j.dir
	if _, err := j.owner(ctx, time.Minute, nil, "/bin/test", "-d", j.dir+"/web/core"); err == nil {
		// Drupal's current layout: the code outside, the site in web/.
		web, res.WebDir = j.dir+"/web", "web"
	}
	def := web + "/sites/default"
	base, err := j.owner(ctx, time.Minute, nil, "/bin/cat", "--", def+"/default.settings.php")
	if err != nil {
		return errors.New("unexpected Drupal package")
	}
	settings := string(base) + fmt.Sprintf(`
// Added by SOVA when it installed Drupal.
$databases['default']['default'] = [
  'database' => %s,
  'username' => %s,
  'password' => %s,
  'host' => 'localhost',
  'port' => '3306',
  'driver' => 'mysql',
  'prefix' => '',
  'collation' => 'utf8mb4_general_ci',
];
$settings['hash_salt'] = '%s';
$settings['config_sync_directory'] = '../config/sync';
$settings['trusted_host_patterns'] = [%s];
`, phpStr(j.p.DBName), phpStr(j.p.DBUser), phpStr(j.p.DBPassword), randString(64), phpStr("^"+regexp.QuoteMeta(j.p.Domain)+"$"))
	if err := j.writeFile(ctx, def+"/settings.php", []byte(settings)); err != nil {
		return err
	}
	_, _ = j.owner(ctx, time.Minute, nil, "/bin/mkdir", "-p", def+"/files")
	res.AdminURL = j.url() + "/core/install.php"
	res.Finish = true
	j.logf("Drupal %s unpacked; finish the install in the browser", res.Version)
	return nil
}
