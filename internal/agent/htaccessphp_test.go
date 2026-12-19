package agent

import (
	"strings"
	"testing"
)

func TestConvertHtaccessPHP(t *testing.T) {
	in := "AddDefaultCharset utf-8\r\nphp_flag magic_quotes_gpc on\r\n  php_flag display_errors On\r\n" +
		"php_value upload_max_filesize 64M\r\nphp_value date.timezone \"Europe/Kyiv\"\r\n" +
		"php_value include_path \".:/var/www/x lib\"\r\nRewriteEngine On\r\n"
	out, ini, left := convertHtaccessPHP(in, false)
	if left != 0 {
		t.Fatalf("left %d", left)
	}
	for _, want := range []string{"display_errors = On\n", "upload_max_filesize = 64M\n", "date.timezone = Europe/Kyiv\n", `include_path = ".:/var/www/x lib"` + "\n"} {
		if !strings.Contains(ini, want) {
			t.Errorf("ini has no %q:\n%s", want, ini)
		}
	}
	if strings.Contains(ini, "magic_quotes") {
		t.Errorf("a setting PHP 7 does not have went to .user.ini:\n%s", ini)
	}
	if htPHPLineRe.MatchString(strings.Split(out, "\n")[1]) || !strings.Contains(out, "\r\n  # Moved to .user.ini by SOVA: php_flag display_errors On\r\n") {
		t.Errorf("lines not switched off:\n%q", out)
	}
	if !strings.HasPrefix(out, "AddDefaultCharset utf-8\r\n") || !strings.HasSuffix(out, "RewriteEngine On\r\n") {
		t.Errorf("other lines changed:\n%q", out)
	}
	for _, l := range strings.Split(out, "\n") {
		if htPHPLineRe.MatchString(strings.TrimSuffix(l, "\r")) {
			t.Errorf("still a PHP line: %q", l)
		}
	}

	// The compatibility layer holds auto_prepend_file: a folder closed with
	// it stays as it was (closed by Apache's error), not silently open.
	out, ini, left = convertHtaccessPHP("php_value auto_prepend_file /x/guard.php\n", true)
	if left != 1 || ini != "" || !htPHPLineRe.MatchString(strings.TrimSpace(out)) {
		t.Errorf("legacy prepend: left %d ini %q out %q", left, ini, out)
	}
	_, ini, left = convertHtaccessPHP("php_value auto_prepend_file /x/guard.php\n", false)
	if left != 0 || ini != "auto_prepend_file = /x/guard.php\n" {
		t.Errorf("prepend: left %d ini %q", left, ini)
	}
	// A value that cannot be written to an ini file stays.
	if _, _, left := convertHtaccessPHP(`php_value error_prepend_string "<b>"x"</b>"`+"\n", false); left != 1 {
		t.Errorf("quote: left %d", left)
	}
}
