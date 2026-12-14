package agent

import (
	"context"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestOwnerHome(t *testing.T) {
	for home, want := range map[string]bool{"/var/www/u1": true, "/var/www/u1/data": true, "/var/www/u2": false, "/home/u1": false, "/var/www/u1/data/www": false} {
		if ownerHome("u1", home) != want {
			t.Errorf("%s: want %v", home, want)
		}
	}
}

// PHP stays inside Apache only when asked, and never with a pool beside it.
func TestModuleTemplate(t *testing.T) {
	s := spec()
	s.Mode, s.PHPModule = "apache", true
	s.PHP.Ini = map[string]string{"date.timezone": "Europe/Kyiv"}
	b, err := render("apache-site.conf.tmpl", &s)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"AssignUserId example_com_usr example_com_usr", "AllowOverride All", "SetHandler application/x-httpd-php", `php_admin_value date.timezone "Europe/Kyiv"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("missing %q in\n%s", want, b)
		}
	}
	if strings.Contains(string(b), "proxy:unix") || s.UsesFPM() {
		t.Error("a pool beside the module")
	}
	s.PHPModule = false
	b, _ = render("apache-site.conf.tmpl", &s)
	if strings.Contains(string(b), "AssignUserId") || strings.Contains(string(b), "AllowOverride All") || !strings.Contains(string(b), "proxy:unix") {
		t.Errorf("an ordinary site changed:\n%s", b)
	}
	s.PHPModule, s.Mode = true, "php_fpm"
	if !s.UsesFPM() {
		t.Error("PHP-FPM mode without a pool")
	}
	if err := apacheModulePHP(&s); err == nil {
		t.Error("an owner of the panel got PHP inside Apache")
	}
}

func TestHtaccessPHP(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("switches users: root only")
	}
	u, _ := user.Current()
	uid, _ := strconv.Atoi(u.Uid)
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "a b"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, ".htaccess"), []byte("# php_value x\nRewriteEngine On\n"), 0o644)
	su := &sysUser{Name: u.Username, UID: uid}
	if l, err := htaccessPHP(context.Background(), su, dir); err != nil || len(l) != 0 {
		t.Fatal(l, err)
	}
	_ = os.WriteFile(filepath.Join(dir, "a b", ".htaccess"), []byte("  PHP_Value auto_prepend_file x\n"), 0o644)
	if l, err := htaccessPHP(context.Background(), su, dir); err != nil || len(l) != 1 {
		t.Fatal(l, err)
	}
}

// Fail2Ban that was on the server before the panel is not set up by itself.
func TestOwnF2B(t *testing.T) {
	dir := t.TempDir()
	if ownF2B(dir+"/f2b.json", dir+"/sova.conf") {
		t.Error("took over a Fail2Ban nobody turned on here")
	}
	_ = os.WriteFile(dir+"/sova.conf", nil, 0o600)
	if !ownF2B(dir+"/f2b.json", dir+"/sova.conf") {
		t.Error("lost one it set up earlier")
	}
}
