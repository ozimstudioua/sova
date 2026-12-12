package agent

import (
	"fmt"
	"regexp"
	"sort"
)

// PHPExtra is what a site can tune beyond the basic PHP limits: the FPM
// process manager and php.ini directives.
type PHPExtra struct {
	PM          string            `json:"pm"`           // ondemand (default) | dynamic | static
	MaxRequests int               `json:"max_requests"` // 0: 1000
	IdleTimeout int               `json:"idle_timeout"` // seconds, ondemand only; 0: 30
	Ini         map[string]string `json:"ini"`
	// Legacy loads the functions PHP 7 removed (mysql_*, ereg*) before
	// each script: sites written for PHP 5 run unchanged.
	Legacy bool `json:"legacy,omitempty"`
}

var (
	iniKeyRe   = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z0-9_]+){0,3}$`)
	iniValueRe = regexp.MustCompile(`^[A-Za-z0-9 _.,:/@=+~*%()|&^!?-]{0,512}$`) // no $ or braces: FPM expands ${VAR}
)

// PHPUserIniKeys may be set by anyone who manages the site; other keys are
// for administrators.
var PHPUserIniKeys = map[string]bool{
	"post_max_size": true, "max_input_time": true, "max_input_vars": true, "max_input_nesting_level": true,
	"max_file_uploads": true, "default_socket_timeout": true, "date.timezone": true,
	"session.gc_maxlifetime": true, "session.cookie_lifetime": true, "session.cookie_secure": true,
	"session.cookie_httponly": true, "session.cookie_samesite": true, "session.use_strict_mode": true,
	"output_buffering": true, "short_open_tag": true, "error_reporting": true, "display_startup_errors": true,
	"zlib.output_compression": true, "opcache.enable": true, "opcache.revalidate_freq": true,
	"opcache.validate_timestamps": true, "default_charset": true, "precision": true, "serialize_precision": true,
	"pcre.backtrack_limit": true, "pcre.recursion_limit": true, "pcre.jit": true, "mbstring.language": true,
	"expose_php": true, "html_errors": true, "implicit_flush": true, "auto_detect_line_endings": true,
	"user_agent": true,
}

// phpAdminValueKeys are set with php_admin_value: scripts cannot change them.
var phpAdminValueKeys = map[string]bool{
	"disable_functions": true, "disable_classes": true, "allow_url_fopen": true, "allow_url_include": true,
	"sendmail_path": true, "mail.add_x_header": true,
}

// phpForbiddenKeys would let a site reach outside its home, load code into
// PHP or hide errors from its log: the panel sets them itself or never.
var phpForbiddenKeys = map[string]bool{
	"open_basedir": true, "upload_tmp_dir": true, "sys_temp_dir": true, "session.save_path": true,
	"session.save_handler": true, "error_log": true, "log_errors": true, "doc_root": true, "user_dir": true,
	"extension": true, "zend_extension": true, "extension_dir": true, "include_path": true,
	"auto_prepend_file": true, "auto_append_file": true, "user_ini.filename": true, "cgi.fix_pathinfo": true,
	"memory_limit": true, "upload_max_filesize": true, "max_execution_time": true, "display_errors": true,
	"opcache.file_cache": true, "opcache.restrict_api": true, "opcache.preload": true, "opcache.preload_user": true,
	"opcache.lockfile_path": true, "opcache.blacklist_filename": true, "opcache.memory_consumption": true,
	"apc.mmap_file_mask": true, "xdebug.output_dir": true, "xdebug.log": true, "mail.log": true,
	"syslog.ident": true, "error_prepend_string": true, "error_append_string": true,
}

// ValidPHPIni checks one directive: a well-formed name, not forbidden, and a
// value that cannot break out of the pool file.
func ValidPHPIni(key, value string) error {
	if !iniKeyRe.MatchString(key) || len(key) > 64 {
		return fmt.Errorf("invalid PHP directive %q", key)
	}
	if phpForbiddenKeys[key] {
		return fmt.Errorf("PHP directive %s is managed by the panel", key)
	}
	if !iniValueRe.MatchString(value) {
		return fmt.Errorf("%s: the value has characters PHP settings do not take here", key)
	}
	return nil
}

func (e *PHPExtra) Validate() error {
	switch e.PM {
	case "", "ondemand", "dynamic", "static":
	default:
		return fmt.Errorf("invalid PHP process manager")
	}
	if e.MaxRequests < 0 || e.MaxRequests > 100000 || e.IdleTimeout < 0 || e.IdleTimeout > 3600 {
		return fmt.Errorf("invalid PHP process settings")
	}
	if len(e.Ini) > 60 {
		return fmt.Errorf("too many PHP directives")
	}
	for k, v := range e.Ini {
		if err := ValidPHPIni(k, v); err != nil {
			return err
		}
	}
	return nil
}

// IniLine is one php_value / php_admin_value line of a pool.
type IniLine struct {
	Kind  string // php_value | php_admin_value
	Key   string
	Value string
}

// IniLines lists the site's directives in a stable order.
func (s *SiteSpec) IniLines() []IniLine {
	keys := make([]string, 0, len(s.PHP.Ini))
	for k := range s.PHP.Ini {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []IniLine
	for _, k := range keys {
		kind := "php_value"
		if phpAdminValueKeys[k] {
			kind = "php_admin_value"
		}
		out = append(out, IniLine{kind, k, s.PHP.Ini[k]})
	}
	return out
}

// PoolPM returns the process manager lines for the pool.
func (s *SiteSpec) PoolPM() []string {
	mc := s.MaxChildren
	req := s.PHP.MaxRequests
	if req == 0 {
		req = 1000
	}
	lines := []string{}
	switch s.PHP.PM {
	case "dynamic":
		start := max(1, mc/4)
		lines = append(lines, "pm = dynamic", fmt.Sprintf("pm.max_children = %d", mc), fmt.Sprintf("pm.start_servers = %d", start),
			"pm.min_spare_servers = 1", fmt.Sprintf("pm.max_spare_servers = %d", max(start, mc/2)))
	case "static":
		lines = append(lines, "pm = static", fmt.Sprintf("pm.max_children = %d", mc))
	default:
		idle := s.PHP.IdleTimeout
		if idle == 0 {
			idle = 30
		}
		lines = append(lines, "pm = ondemand", fmt.Sprintf("pm.max_children = %d", mc), fmt.Sprintf("pm.process_idle_timeout = %ds", idle))
	}
	return append(lines, fmt.Sprintf("pm.max_requests = %d", req))
}
