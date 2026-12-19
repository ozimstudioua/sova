package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"sova/internal/fsop"
)

// Sites moved from a server where PHP ran inside Apache carry php_value and
// php_flag lines in their .htaccess files. Apache without its PHP module
// stops at them with error 500, and PHP-FPM never reads them; .user.ini in
// the same folder is what PHP-FPM reads for that folder and the ones below.

// HtaccessPHPParams names the site whose .htaccess files are moved over.
type HtaccessPHPParams struct {
	Owner   string `json:"owner"`
	DocRoot string `json:"doc_root"`
	// Legacy: the compatibility layer holds auto_prepend_file already.
	Legacy bool `json:"legacy"`
}

// HtaccessPHPResult lists the .htaccess files changed (relative to the
// site's folder), and those left with lines that could not move.
type HtaccessPHPResult struct {
	Moved []string `json:"moved"`
	Left  []string `json:"left"`
}

// phpGone are settings PHP 7 no longer has: the lines are only switched off.
var phpGone = map[string]bool{
	"magic_quotes_gpc": true, "magic_quotes_runtime": true, "magic_quotes_sybase": true,
	"register_globals": true, "register_long_arrays": true, "allow_call_time_pass_reference": true,
	"safe_mode": true, "safe_mode_gid": true, "safe_mode_include_dir": true, "safe_mode_exec_dir": true,
	"safe_mode_allowed_env_vars": true, "safe_mode_protected_env_vars": true, "y2k_compliance": true,
	"zend.ze1_compatibility_mode": true, "define_syslog_variables": true, "session.bug_compat_42": true,
	"session.bug_compat_warn": true, "always_populate_raw_post_data": true, "asp_tags": true,
	"register_argc_argv_gpc": true, "track_vars": true, "track_errors": true, "mbstring.func_overload": true,
}

var (
	htPHPLineRe = regexp.MustCompile(`(?i)^\s*php_(admin_)?(value|flag)\s+(\S+)\s*(.*?)\s*$`)
	iniPlainRe  = regexp.MustCompile(`^[A-Za-z0-9_.,:/+-]*$`)
)

// convertHtaccessPHP switches off the PHP lines of one .htaccess file and
// returns the .user.ini lines that do the same. left: lines kept as they
// were, which PHP-FPM cannot honour (Apache keeps refusing them: a folder
// they protect stays closed rather than open).
func convertHtaccessPHP(ht string, legacy bool) (out, ini string, left int) {
	lines := strings.Split(ht, "\n")
	var b strings.Builder
	for i, l := range lines {
		cr := strings.HasSuffix(l, "\r")
		m := htPHPLineRe.FindStringSubmatch(strings.TrimSuffix(l, "\r"))
		if m == nil {
			continue
		}
		name, val := strings.ToLower(m[3]), m[4]
		if len(val) >= 2 && (val[0] == '"' && val[len(val)-1] == '"' || val[0] == '\'' && val[len(val)-1] == '\'') {
			val = val[1 : len(val)-1]
		}
		if strings.EqualFold(m[2], "flag") {
			switch strings.ToLower(val) {
			case "on", "1", "true", "yes":
				val = "On"
			case "off", "0", "false", "no", "none", "":
				val = "Off"
			}
		}
		indent := l[:len(l)-len(strings.TrimLeft(l, " \t"))]
		note := ""
		switch {
		case phpGone[name]:
			note = "# Not in PHP 7 and later, switched off by SOVA: "
		case legacy && (name == "auto_prepend_file" || name == "auto_append_file"),
			!iniKeyRe.MatchString(name), strings.ContainsAny(val, "\"\r\n"):
			left++
			continue
		default:
			note = "# Moved to .user.ini by SOVA: "
			if !iniPlainRe.MatchString(val) {
				val = `"` + val + `"`
			}
			b.WriteString(name + " = " + val + "\n")
		}
		lines[i] = indent + note + strings.TrimLeft(strings.TrimSuffix(l, "\r"), " \t")
		if cr {
			lines[i] += "\r"
		}
	}
	return strings.Join(lines, "\n"), b.String(), left
}

func handleHtaccessPHP(ctx context.Context, params json.RawMessage) (any, error) {
	var p HtaccessPHPParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if !ValidDocRoot(p.DocRoot) {
		return nil, errors.New("invalid folder")
	}
	su, err := webpOwner(p.Owner)
	if err != nil {
		return nil, err
	}
	spec := &SiteSpec{User: p.Owner, DocRoot: p.DocRoot}
	base := spec.DocRootPath()
	files, err := htaccessPHP(ctx, su, base)
	if err != nil {
		return nil, err
	}
	data := spec.Home() + "/data/"
	res := HtaccessPHPResult{Moved: []string{}, Left: []string{}}
	read := func(f string) ([]byte, error) {
		// As the owner: a link planted in the site's folder leads nowhere.
		return asUser(ctx, su, nil, "sh", "-c", `[ ! -e "$1" ] || { [ -f "$1" ] && [ ! -L "$1" ] && cat -- "$1"; }`, "sh", f)
	}
	write := func(f string, content []byte) error {
		rel, ok := strings.CutPrefix(f, data)
		if !ok {
			return errors.New("outside the site")
		}
		cmd, err := fsCommand(ctx, FSParams{Owner: p.Owner, Op: fsop.Op{Op: "write", Path: rel, Overwrite: true}})
		if err != nil {
			return err
		}
		cmd.Stdin = bytes.NewReader(content)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			return fsError(stderr.Bytes(), err)
		}
		return nil
	}
	for _, f := range files {
		if !strings.HasPrefix(f, base+"/") || !strings.HasSuffix(f, "/.htaccess") {
			continue
		}
		short := strings.TrimPrefix(f, base+"/")
		ht, err := read(f)
		if err != nil || len(ht) >= 1<<20 {
			res.Left = append(res.Left, short)
			continue
		}
		out, ini, left := convertHtaccessPHP(string(ht), p.Legacy)
		if left > 0 {
			res.Left = append(res.Left, short)
		}
		if out == string(ht) {
			continue
		}
		if ini != "" {
			userIni := strings.TrimSuffix(f, ".htaccess") + ".user.ini"
			old, err := read(userIni)
			if err != nil {
				res.Left = append(res.Left, short)
				continue
			}
			s := string(old)
			if s != "" && !strings.HasSuffix(s, "\n") {
				s += "\n"
			}
			s += "; From .htaccess, where PHP-FPM does not read them (SOVA)\n" + ini
			if err := write(userIni, []byte(s)); err != nil {
				return res, fmt.Errorf("%s: %w", strings.TrimPrefix(userIni, base+"/"), err)
			}
		}
		if err := write(f, []byte(out)); err != nil {
			return res, fmt.Errorf("%s: %w", short, err)
		}
		res.Moved = append(res.Moved, short)
	}
	return res, nil
}
