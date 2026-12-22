package agent

import (
	"strings"
	"testing"
)

func TestPullNames(t *testing.T) {
	for _, p := range []string{"/var/www", "/var/www/my site", "/", "/home/a.b@c"} {
		if !ValidPullPath(p) {
			t.Errorf("path %q refused", p)
		}
	}
	for _, p := range []string{"var/www", "/var/../etc", "/a/./b", "/a;rm", "/a$(x)", "/a\nb", "/a'b"} {
		if ValidPullPath(p) {
			t.Errorf("path %q accepted", p)
		}
	}
	for _, e := range []string{"*.log", "/var/www/wow/data/client", "cache/*", "[ab]?"} {
		if !ValidPullExclude(e) {
			t.Errorf("exclude %q refused", e)
		}
	}
	for _, e := range []string{"../x", "a'b", "$(x)", "a;b", ""} {
		if ValidPullExclude(e) {
			t.Errorf("exclude %q accepted", e)
		}
	}
	for _, p := range []string{"/var/www", "/var/www/", "/", "/home/user/very/long/path/that/goes/on/and/on/and/on/and/on/and/on/and/on/x"} {
		f := pullFile(p)
		if !ValidBackupFile(f) || !strings.HasPrefix(f, "pull-dir-") {
			t.Errorf("pullFile(%q) = %q, not a valid backup file", p, f)
		}
	}
	if pullFile("/var/www") == pullFile("/var-www") {
		t.Error("two paths share an archive name")
	}
	if shq("a'b") != `'a'\''b'` {
		t.Error("shq")
	}
	for _, f := range []string{"pull-mysql-acore_world.sql.gz", "pull-pgsql-App-1.dump", "pull-mysql-x.sql.gz.age"} {
		if !ValidBackupFile(f) {
			t.Errorf("%q refused", f)
		}
	}
}

func TestPullTarExcludeSlash(t *testing.T) {
	cmd, err := pullTar(BackupTarget{User: "root"}, "/srv/a", []string{"/srv/a/cache/", "tmp/"}, "--format=gnu")
	if err != nil || strings.Contains(cmd, "cache/") || strings.Contains(cmd, "tmp/") || !strings.Contains(cmd, "a/cache") {
		t.Error(cmd, err)
	}
}
