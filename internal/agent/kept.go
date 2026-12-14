package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/user"
	"strings"
	"time"
)

// Kept owners: accounts that were on the server before the panel, made by
// another one, with /var/www/<name>/data as their home. The panel runs their
// sites and shows their files, but the account itself stays as it was: who
// owns its folders, how it signs in, what else runs under it. Programs and
// cron jobs of theirs may depend on any of that.

// KeptOwner tells whether an account is a kept one.
func KeptOwner(name string) bool {
	if !ValidSysUser(name) {
		return false
	}
	u, err := user.Lookup(name)
	return err == nil && u.HomeDir == WWWRoot+"/"+name+"/data"
}

// ownerHome reports whether an account's home is one a site owner has here.
func ownerHome(name, home string) bool {
	return home == WWWRoot+"/"+name || home == WWWRoot+"/"+name+"/data"
}

var errKeptOwner = errors.New("this account was here before the panel, which leaves its sign-in as it is: change it on the server")

// keptLogRoot: a kept owner's data/logs is theirs to write, and root must
// not open files where an owner can plant a link. Their sites log here.
const keptLogRoot = "/var/log/sova-sites"

// keptFolders checks the folders a kept owner could swap for links, and
// makes the missing ones, as the owner; what is there keeps its mode.
func keptFolders(ctx context.Context, su *sysUser) error {
	home := WWWRoot + "/" + su.Name
	for _, d := range []string{home, home + "/data", home + "/data/www", home + "/data/tmp"} {
		st, err := os.Lstat(d)
		if errors.Is(err, os.ErrNotExist) && d != home && d != home+"/data" {
			if out, err := asUser(ctx, su, nil, "mkdir", "-m", "0750", "--", d); err != nil {
				return fmt.Errorf("create %s: %s", d, strings.TrimSpace(string(out)))
			}
			continue
		}
		if err != nil {
			return err
		}
		if !st.IsDir() {
			return fmt.Errorf("%s is not a directory", d)
		}
	}
	if err := ensureRealDir(keptLogRoot, 0, 0, 0o755); err != nil {
		return err
	}
	if err := ensureRealDir(keptLogRoot+"/"+su.Name, 0, su.GID, 0o750); err != nil {
		return err
	}
	if out, err := run(ctx, time.Minute, "usermod", "--append", "--groups", su.Name, "www-data"); err != nil {
		return fmt.Errorf("usermod: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

// apacheModulePHP: Apache can run this site's PHP itself, as its owner.
func apacheModulePHP(s *SiteSpec) error {
	if !s.Kept() {
		return errors.New("PHP inside Apache is only for sites that ran so before the panel")
	}
	for _, m := range []string{"mpm_itk", "php" + s.PHPVersion} {
		if _, err := os.Stat("/etc/apache2/mods-enabled/" + m + ".load"); err != nil {
			return fmt.Errorf("Apache has no module %s here: choose PHP-FPM for this site", m)
		}
	}
	return nil
}

// htaccessPHP finds .htaccess files with PHP settings. PHP-FPM does not see
// them, and while Apache has its PHP module they are skipped without a word:
// a folder closed with auto_prepend_file would be open.
func htaccessPHP(ctx context.Context, su *sysUser, dir string) ([]string, error) {
	out, err := asUser(ctx, su, nil, "sh", "-c",
		`find -P "$1" -name .htaccess -type f -exec grep -liE '^[[:space:]]*php_(admin_)?(value|flag)[[:space:]]' -- {} +; [ $? -le 1 ]`, "sh", dir)
	if err != nil {
		return nil, fmt.Errorf("read .htaccess files: %s", strings.TrimSpace(string(out)))
	}
	return strings.FieldsFunc(string(out), func(r rune) bool { return r == '\n' }), nil
}

// HtaccessPHP is htaccessPHP for a command run by root.
func HtaccessPHP(ctx context.Context, owner, docRoot string) ([]string, error) {
	su, err := webpOwner(owner)
	if err != nil {
		return nil, err
	}
	return htaccessPHP(ctx, su, (&SiteSpec{User: owner, DocRoot: docRoot}).DocRootPath())
}

func errHtaccessPHP(files []string) error {
	n := len(files)
	if n > 5 {
		files = files[:5]
	}
	return fmt.Errorf("PHP-FPM does not read php_value and php_flag from .htaccess (%d files: %s): move them to .user.ini and remove them there first, or a folder they protect would be open", n, strings.Join(files, ", "))
}

// foreignCrontab: the account has a crontab the panel did not write.
func foreignCrontab(ctx context.Context, owner string) bool {
	out, err := run(ctx, time.Minute, "crontab", "-l", "-u", owner)
	return err == nil && stripConf(string(out)) != "" && !strings.Contains(string(out), crontabMark)
}

func stripConf(s string) string {
	var b strings.Builder
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" && l[0] != '#' {
			b.WriteString(l + "\n")
		}
	}
	return b.String()
}
