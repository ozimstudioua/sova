package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"strings"
	"time"
)

// phpMyAdmin from the distribution, run by its own system user in its own
// PHP-FPM pool, and served by nginx on loopback only. The panel proxies it
// at /phpmyadmin/ to signed-in users, so it is never exposed by itself.
const (
	pmaUser   = "sova-pma"
	pmaSocket = "/run/php/sova-pma.sock"
	pmaNginx  = "/etc/nginx/conf.d/sova-pma.conf"
	PMAListen = "127.0.0.1:8890"
	pmaVar    = "/var/lib/phpmyadmin"
)

const pmaNginxConf = `# Managed by SOVA: phpMyAdmin for the panel's proxy only.
server {
    listen ` + PMAListen + `;
    server_name _;
    client_max_body_size 256m;
    access_log off;

    location = /phpmyadmin { return 301 /phpmyadmin/; }
    location ~ ^/phpmyadmin/(libraries|templates|setup|vendor|sql|locale)/ { deny all; }
    location /phpmyadmin/ {
        alias /usr/share/phpmyadmin/;
        index index.php;
        location ~ ^/phpmyadmin/(.+\.php)$ {
            alias /usr/share/phpmyadmin/$1;
            include fastcgi_params;
            fastcgi_param SCRIPT_FILENAME /usr/share/phpmyadmin/$1;
            fastcgi_param HTTPS on;
            fastcgi_param SERVER_PORT $http_x_forwarded_port;
            fastcgi_pass unix:` + pmaSocket + `;
            fastcgi_read_timeout 600s;
        }
    }
}
`

const pmaConfig = `<?php
// Managed by SOVA
$cfg['Servers'][1]['host'] = 'localhost';
$cfg['Servers'][1]['AllowRoot'] = false;
$cfg['Servers'][1]['AllowNoPassword'] = false;
$cfg['TempDir'] = '` + pmaVar + `/tmp';
$cfg['VersionCheck'] = false;
$cfg['LoginCookieValidity'] = 3600;
$cfg['ShowServerInfo'] = false;
$cfg['ShowPhpInfo'] = false;
$cfg['PmaNoRelation_DisableWarning'] = true;

// phpMyAdmin shows library deprecation notices (Twig from the distro emits
// them) even when silenced; drop them before its own handler sees them.
if (!defined('SOVA_QUIET_DEPRECATIONS')) {
    define('SOVA_QUIET_DEPRECATIONS', true);
    $sovaPrev = set_error_handler(static function () { return false; });
    restore_error_handler();
    if (is_callable($sovaPrev)) {
        set_error_handler(static function ($no, $str, $file = '', $line = 0) use ($sovaPrev) {
            if ($no === E_DEPRECATED || $no === E_USER_DEPRECATED) {
                return true;
            }
            return $sovaPrev($no, $str, $file, $line);
        });
    }
    unset($sovaPrev);
}
`

func pmaPool(version string) string {
	return fmt.Sprintf(`; Managed by SOVA: phpMyAdmin
[sova-pma]
user = %[1]s
group = %[1]s
listen = %[2]s
listen.owner = www-data
listen.group = www-data
listen.mode = 0660
pm = ondemand
pm.max_children = 5
pm.process_idle_timeout = 60s
php_admin_value[open_basedir] = /usr/share/phpmyadmin/:/etc/phpmyadmin/:%[3]s/:/usr/share/php/:/usr/share/javascript/:/var/lib/phpmyadmin/
php_admin_value[upload_tmp_dir] = %[3]s/tmp
php_admin_value[session.save_path] = %[3]s/sessions
php_admin_value[sys_temp_dir] = %[3]s/tmp
php_admin_value[upload_max_filesize] = 256M
php_admin_value[post_max_size] = 256M
php_admin_value[memory_limit] = 512M
php_admin_value[max_execution_time] = 600
php_admin_value[session.gc_maxlifetime] = 3600
php_admin_flag[display_errors] = off
; E_ALL without E_DEPRECATED and E_USER_DEPRECATED: phpMyAdmin shows
; every reported notice, and distro Twig releases emit deprecations.
php_admin_value[error_reporting] = 8191
`, pmaUser, pmaSocket, pmaVar)
}

func handlePMAInstall(ctx context.Context, _ json.RawMessage) (any, error) {
	if _, err := os.Stat("/usr/sbin/mariadbd"); err != nil {
		return nil, errors.New("install MariaDB first")
	}
	v := defaultPHP()
	if v == "" {
		return nil, errors.New("PHP is not installed")
	}
	configMu.Lock()
	defer configMu.Unlock()

	// No database of its own, no web server reconfiguration by the package.
	sel := exec.CommandContext(ctx, "debconf-set-selections")
	sel.Stdin = strings.NewReader("phpmyadmin phpmyadmin/dbconfig-install boolean false\nphpmyadmin phpmyadmin/reconfigure-webserver multiselect\n")
	if out, err := sel.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("debconf: %s", strings.TrimSpace(string(out)))
	}
	if err := installQuietly(ctx, []string{"phpmyadmin"}); err != nil {
		return nil, err
	}

	if _, err := user.Lookup(pmaUser); err != nil {
		if out, err := run(ctx, time.Minute, "useradd", "--system", "--user-group", "--no-create-home",
			"--home-dir", "/nonexistent", "--shell", "/usr/sbin/nologin", pmaUser); err != nil {
			return nil, fmt.Errorf("useradd: %s", strings.TrimSpace(string(out)))
		}
	}
	u, err := user.Lookup(pmaUser)
	if err != nil {
		return nil, err
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	for _, d := range []string{pmaVar, pmaVar + "/tmp", pmaVar + "/sessions"} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			return nil, err
		}
	}
	for _, d := range []string{pmaVar + "/tmp", pmaVar + "/sessions"} {
		_ = os.Chown(d, uid, gid)
		_ = os.Chmod(d, 0o700)
	}
	_ = os.Chown(pmaVar, 0, gid)
	_ = os.Chmod(pmaVar, 0o750)
	// Secrets the package made readable by www-data; give them to our user instead.
	for _, f := range []string{pmaVar + "/blowfish_secret.inc.php", "/etc/phpmyadmin/config-db.php", "/etc/phpmyadmin/htpasswd.setup"} {
		if _, err := os.Stat(f); err == nil {
			_ = os.Chown(f, 0, gid)
			_ = os.Chmod(f, 0o640)
		}
	}

	if _, err := writeIfChanged("/etc/phpmyadmin/conf.d/sova.php", []byte(pmaConfig), 0o644); err != nil {
		return nil, err
	}
	pool := fmt.Sprintf("/etc/php/%s/fpm/pool.d/sova-pma.conf", v)
	if _, err := writeIfChanged(pool, []byte(pmaPool(v)), 0o644); err != nil {
		return nil, err
	}
	if _, err := writeIfChanged(pmaNginx, []byte(pmaNginxConf), 0o644); err != nil {
		return nil, err
	}
	if err := testConfigs(ctx, true, false, map[string]bool{v: true}); err != nil {
		_ = os.Remove(pmaNginx)
		_ = os.Remove(pool)
		return nil, err
	}
	if err := reloadServices(ctx, true, false, map[string]bool{v: true}); err != nil {
		return nil, err
	}
	return map[string]any{"steps": []string{"phpMyAdmin installed"}}, nil
}

// refreshConfigs brings files an older release wrote up to date after an
// update; anything not installed is left alone.
func refreshConfigs(ctx context.Context) {
	configMu.Lock()
	defer configMu.Unlock()
	if _, err := os.Stat("/etc/phpmyadmin/conf.d/sova.php"); err == nil {
		_, _ = writeIfChanged("/etc/phpmyadmin/conf.d/sova.php", []byte(pmaConfig), 0o644)
	}
	if v := defaultPHP(); v != "" {
		pool := fmt.Sprintf("/etc/php/%s/fpm/pool.d/sova-pma.conf", v)
		if _, err := os.Stat(pool); err == nil {
			if changed, err := writeIfChanged(pool, []byte(pmaPool(v)), 0o644); err == nil && changed {
				if testConfigs(ctx, false, false, map[string]bool{v: true}) == nil {
					_ = reloadServices(ctx, false, false, map[string]bool{v: true})
				}
			}
		}
	}
	refreshF2B(ctx)
}
