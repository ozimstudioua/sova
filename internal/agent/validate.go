package agent

import (
	"fmt"
	"regexp"
	"strings"
)

// File layout, the common one for hosting panels, so sites move in without path changes:
//
//	/var/www/<user>/data/www/<docroot>   site files
//	/var/www/<user>/data/logs/<domain>-{frontend,backend}.{access,error}.log
//	/var/www/<user>/data/tmp             uploads, sessions, temp files
const WWWRoot = "/var/www"

var (
	domainRe  = regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+(?:[a-z]{2,63}|xn--[a-z0-9-]{1,59})$`)
	sysUserRe = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,30}$`)
	docRootRe = regexp.MustCompile(`^[A-Za-z0-9._-]+(?:/[A-Za-z0-9._-]+)*$`)
	phpVerRe  = regexp.MustCompile(`^(7\.4|8\.[0-9])$`)
	sizeMRe   = regexp.MustCompile(`^[1-9][0-9]{0,4}M$`)
)

// Names that must never become site owners.
var reservedUsers = map[string]bool{
	"root": true, "daemon": true, "bin": true, "sys": true, "sync": true, "games": true, "man": true,
	"lp": true, "mail": true, "news": true, "uucp": true, "proxy": true, "www-data": true, "backup": true,
	"list": true, "irc": true, "gnats": true, "nobody": true, "sova": true, "mysql": true, "postgres": true,
	"nginx": true, "apache": true, "redis": true, "postfix": true, "dovecot": true, "bind": true,
	"sshd": true, "messagebus": true, "syslog": true, "ubuntu": true, "debian": true, "admin": true,
	"pdns": true, "memcache": true, "systemd-network": true, "systemd-resolve": true, "_apt": true,
}

// ValidDomain reports whether d is a lowercase ASCII (punycode) host name.
func ValidDomain(d string) bool {
	return len(d) <= 253 && domainRe.MatchString(d)
}

// ValidSysUser reports whether name may be used as a site owner.
func ValidSysUser(name string) bool {
	return sysUserRe.MatchString(name) && !reservedUsers[name] && !strings.HasPrefix(name, "systemd-")
}

// ValidDocRoot checks a document root relative to data/www.
func ValidDocRoot(p string) bool {
	if len(p) > 200 || !docRootRe.MatchString(p) {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// SiteSpec is the complete desired state of one site. site.apply makes the
// server match it; applying the same spec twice changes nothing.
type SiteSpec struct {
	AnalyticsMeter bool `json:"analytics_meter"`
	// AnalyticsInsert: nginx puts the counter's tag into the pages.
	AnalyticsInsert bool `json:"analytics_insert,omitempty"`
	// Replay: the pages get the recorder of SOVA Replay.
	Replay bool `json:"replay,omitempty"`
	// Shield: SOVA Shield gets a copy of the requests to the scripts.
	Shield     bool     `json:"shield,omitempty"`
	SpeedTTL   int      `json:"speed_ttl"`
	SpeedEpoch string   `json:"speed_epoch"`
	SpeedAll   bool     `json:"speed_all,omitempty"`  // the cache keeps every public page, not only the first
	SpeedWebP  bool     `json:"speed_webp,omitempty"` // images go out as WebP where the browser takes it
	Staging    bool     `json:"staging"`
	SpeedGzip  bool     `json:"speed_gzip,omitempty"`
	SpeedDays  int      `json:"speed_days,omitempty"`
	ID         int64    `json:"id"`
	Domain     string   `json:"domain"`
	Aliases    []string `json:"aliases"`
	WWW        string   `json:"www"` // redirect | alias | none
	User       string   `json:"user"`
	DocRoot    string   `json:"doc_root"` // relative to /var/www/<user>/data/www
	// Bare: the files are in the trash. The site shows an error, not a
	// placeholder page, so that this is noticed.
	Bare       bool   `json:"bare,omitempty"`
	Mode       string `json:"mode"` // php_fpm | apache | static | proxy
	PHPVersion string `json:"php_version"`
	// PHPModule: PHP runs inside Apache as the owner, not in a pool. Only for
	// kept owners, whose sites ran so before the panel.
	PHPModule   bool     `json:"php_module,omitempty"`
	ProxyPort   int      `json:"proxy_port"`
	Enabled     bool     `json:"enabled"`
	MaxBodyMB   int      `json:"max_body_mb"`
	MemoryLimit string   `json:"memory_limit"`  // e.g. 256M
	UploadMax   string   `json:"upload_max"`    // e.g. 64M
	MaxExecTime int      `json:"max_exec_time"` // seconds
	MaxChildren int      `json:"max_children"`
	ShowErrors  bool     `json:"show_errors"`
	SSL         bool     `json:"ssl"`         // serve HTTPS with the site's installed certificate
	ForceHTTPS  bool     `json:"force_https"` // redirect http:// to https://
	HSTS        bool     `json:"hsts"`
	PHP         PHPExtra `json:"php"`
	// A password on the whole site (HTTP basic auth), for test copies.
	AuthUser string `json:"auth_user,omitempty"`
	AuthHash string `json:"auth_hash,omitempty"` // bcrypt
	// RedirectURL: mode "redirect" sends every visitor there (301).
	RedirectURL string `json:"redirect_url,omitempty"`
}

var (
	authUserRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,32}$`)
	// bcrypt as made here; Apache MD5 as moved from other servers.
	authHashRe = regexp.MustCompile(`^(\$2[aby]\$[0-9]{2}\$[./A-Za-z0-9]{53}|\$apr1\$[./A-Za-z0-9]{1,8}\$[./A-Za-z0-9]{22})$`)
)

// AuthFile holds the site's password for nginx: root:www-data, in a folder
// the site owners cannot enter.
func (s *SiteSpec) AuthFile() string { return fmt.Sprintf("%s/site-%d", authDir, s.ID) }

const authDir = "/etc/nginx/sova-auth"

// UsesFPM reports whether the site needs a PHP-FPM pool.
func (s *SiteSpec) UsesFPM() bool { return s.UsesPHP() && !s.AsModule() }

// AsModule reports whether PHP runs inside Apache. Another mode than Apache
// has no use for it.
func (s *SiteSpec) AsModule() bool { return s.PHPModule && s.Mode == "apache" }

func (s *SiteSpec) CertPath() string { return SSLCertPath(s.ID) }
func (s *SiteSpec) KeyPath() string  { return SSLKeyPath(s.ID) }

// UsesPHP reports whether the site runs PHP.
func (s *SiteSpec) UsesPHP() bool { return s.Mode == "php_fpm" || s.Mode == "apache" }

// Validate checks every field; nothing reaches a config file unchecked.
func (s *SiteSpec) Validate() error {
	if s.ID <= 0 {
		return fmt.Errorf("invalid site id")
	}
	if !ValidDomain(s.Domain) {
		return fmt.Errorf("invalid domain")
	}
	if !ValidSysUser(s.User) {
		return fmt.Errorf("invalid owner name")
	}
	if !ValidTTL(s.SpeedTTL) || ((s.SpeedTTL != 0 || s.SpeedEpoch != "") && !epochPattern.MatchString(s.SpeedEpoch)) {
		return fmt.Errorf("invalid page cache")
	}
	if !ValidCacheDays(s.SpeedDays) {
		return fmt.Errorf("invalid static cache duration")
	}
	if !ValidDocRoot(s.DocRoot) {
		return fmt.Errorf("invalid document root")
	}
	if len(s.Aliases) > 100 {
		return fmt.Errorf("too many aliases")
	}
	seen := map[string]bool{s.Domain: true}
	for _, a := range s.Aliases {
		if !ValidDomain(a) {
			return fmt.Errorf("invalid alias %q", a)
		}
		if seen[a] {
			return fmt.Errorf("duplicate name %q", a)
		}
		seen[a] = true
	}
	switch s.WWW {
	case "redirect", "alias":
		if strings.HasPrefix(s.Domain, "www.") {
			return fmt.Errorf("www option needs a domain without www")
		}
		if seen["www."+s.Domain] {
			return fmt.Errorf("www.%s is both an alias and the www name", s.Domain)
		}
	case "none":
	default:
		return fmt.Errorf("invalid www option")
	}
	switch s.Mode {
	case "php_fpm", "apache":
		if !phpVerRe.MatchString(s.PHPVersion) {
			return fmt.Errorf("invalid PHP version")
		}
	case "static", "panel", "billing":
	case "redirect":
		if !ValidRedirectURL(s.RedirectURL) {
			return fmt.Errorf("invalid redirect address")
		}
	case "proxy":
		if s.ProxyPort < 1024 || s.ProxyPort > 65535 || s.ProxyPort == 8888 || s.ProxyPort == 81 {
			return fmt.Errorf("invalid proxy port")
		}
	default:
		return fmt.Errorf("invalid mode")
	}
	if s.MaxBodyMB < 1 || s.MaxBodyMB > 10240 {
		return fmt.Errorf("invalid upload size limit")
	}
	if s.UsesPHP() {
		if !sizeMRe.MatchString(s.MemoryLimit) || !sizeMRe.MatchString(s.UploadMax) {
			return fmt.Errorf("invalid PHP size setting")
		}
		if s.MaxExecTime < 1 || s.MaxExecTime > 3600 {
			return fmt.Errorf("invalid max execution time")
		}
		if s.MaxChildren < 1 || s.MaxChildren > 500 {
			return fmt.Errorf("invalid PHP process limit")
		}
		if err := s.PHP.Validate(); err != nil {
			return err
		}
	}
	if (s.AuthUser != "" || s.AuthHash != "") && (!authUserRe.MatchString(s.AuthUser) || !authHashRe.MatchString(s.AuthHash)) {
		return fmt.Errorf("invalid site password")
	}
	return nil
}

// Paths derived from a spec. Only these are ever touched.
func (s *SiteSpec) Home() string { return WWWRoot + "/" + s.User }
func (s *SiteSpec) LogDir() string {
	if s.Kept() {
		return keptLogRoot + "/" + s.User
	}
	return s.Home() + "/data/logs"
}
func (s *SiteSpec) Kept() bool          { return KeptOwner(s.User) }
func (s *SiteSpec) TmpDir() string      { return s.Home() + "/data/tmp" }
func (s *SiteSpec) DocRootPath() string { return s.Home() + "/data/www/" + s.DocRoot }
func (s *SiteSpec) Socket() string      { return fmt.Sprintf("/run/php/sova-site-%d.sock", s.ID) }
func (s *SiteSpec) PoolName() string    { return fmt.Sprintf("sova-site-%d", s.ID) }

// ServerNames lists the names nginx answers for in the main server block.
func (s *SiteSpec) ServerNames() []string {
	names := append([]string{s.Domain}, s.Aliases...)
	if s.WWW == "alias" {
		names = append(names, "www."+s.Domain)
	}
	return names
}

// ValidSiteAuth: a user name and password hash that can close a site.
func ValidSiteAuth(user, hash string) bool {
	return authUserRe.MatchString(user) && authHashRe.MatchString(hash)
}

// redirectURLRe: an http(s) address safe to write into nginx's return:
// no spaces, quotes, semicolons, braces or variables.
var redirectURLRe = regexp.MustCompile(`^https?://[A-Za-z0-9.-]+(:[0-9]{1,5})?(/[A-Za-z0-9._~:/?#\[\]@!&'()*+,=%-]*)?$`)

// ValidRedirectURL: where a "redirect" site may send its visitors.
func ValidRedirectURL(u string) bool {
	return len(u) <= 500 && redirectURLRe.MatchString(u) && !strings.ContainsAny(u, "'")
}
func ValidCacheDays(d int) bool { return d == 0 || d == 1 || d == 7 || d == 30 }

var epochPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)

func ValidTTL(n int) bool { return n == 0 || n == 30 || n == 60 || n == 300 }
func (s SiteSpec) PageCache() bool {
	return s.Enabled && s.SpeedTTL > 0 && !s.Staging && s.AuthUser == "" && (s.Mode == "apache" || s.Mode == "php_fpm")
}
