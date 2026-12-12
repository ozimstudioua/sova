package agent

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"os/exec"
	"os/user"
	"strings"
	"time"
)

// Roundcube from the distribution, run by its own user in its own PHP-FPM
// pool and served by nginx on loopback only; the panel proxies it at
// /webmail/ to anyone (Roundcube has its own sign-in: mailbox and password).

const rcSova = "/etc/roundcube/sova.inc.php"

func execCommand(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C", "DEBIAN_FRONTEND=noninteractive"}
	return cmd
}

func selfSignedPair(host string) (certPEM, keyPEM []byte, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	tpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: host},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().AddDate(10, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{host},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return nil, nil, err
	}
	kb, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb}), nil
}

// rcDocRoot is Roundcube's public folder (Debian and Ubuntu, Roundcube 1.6).
func rcDocRoot() string {
	for _, p := range []string{"/var/lib/roundcube/public_html", "/usr/share/roundcube/public_html"} {
		if fileExists(p + "/index.php") {
			return p
		}
	}
	return "/var/lib/roundcube/public_html"
}

func rcNginxConf(root string) string {
	return `# Managed by SOVA: Roundcube for the panel's proxy only.
server {
    listen ` + RCListen + `;
    server_name _;
    client_max_body_size 50m;
    access_log off;
    root ` + root + `;

    location = /webmail { return 301 /webmail/; }
    location /webmail/ {
        alias ` + root + `/;
        index index.php;
        location ~ ^/webmail/(.+\.php)$ {
            alias ` + root + `/$1;
            include fastcgi_params;
            fastcgi_param SCRIPT_FILENAME ` + root + `/$1;
            fastcgi_param HTTPS on;
            fastcgi_pass unix:` + rcSocket + `;
            fastcgi_read_timeout 300s;
        }
    }
}
`
}

func rcPool() string {
	return fmt.Sprintf(`; Managed by SOVA: Roundcube
[sova-rc]
user = %[1]s
group = %[1]s
listen = %[2]s
listen.owner = www-data
listen.group = www-data
listen.mode = 0660
pm = ondemand
pm.max_children = 8
pm.process_idle_timeout = 60s
php_admin_value[upload_max_filesize] = 40M
php_admin_value[post_max_size] = 45M
php_admin_value[memory_limit] = 256M
php_admin_value[session.gc_maxlifetime] = 21600
php_admin_flag[display_errors] = off
`, rcUser, rcSocket)
}

func installRoundcube(ctx context.Context) error {
	v := defaultPHP()
	if v == "" {
		return fmt.Errorf("PHP is not installed")
	}
	configMu.Lock()
	defer configMu.Unlock()
	sel := "roundcube-core roundcube/dbconfig-install boolean true\n" +
		"roundcube-core roundcube/database-type select sqlite3\n" +
		"roundcube-core roundcube/reconfigure-webserver multiselect\n" +
		"roundcube-core roundcube/restart-webserver boolean false\n"
	if out, err := runInput(ctx, time.Minute, sel, "debconf-set-selections"); err != nil {
		return fmt.Errorf("debconf: %s", strings.TrimSpace(string(out)))
	}
	// Roundcube's PHP modules for the server's own PHP version first, so
	// the package does not pull in another PHP from an extra repository.
	mods := []string{"php" + v + "-intl", "php" + v + "-mbstring", "php" + v + "-xml", "php" + v + "-sqlite3", "php" + v + "-zip", "php" + v + "-gd", "php" + v + "-curl"}
	if err := installQuietly(ctx, mods); err != nil {
		return err
	}
	// With an extra PHP repository the package may still bring a newer PHP,
	// whose install switches the "php" command: switch it back.
	cli, _ := os.Readlink("/etc/alternatives/php")
	if err := installQuietly(ctx, []string{"roundcube-core", "roundcube-sqlite3", "roundcube-plugins"}); err != nil {
		return err
	}
	if now, _ := os.Readlink("/etc/alternatives/php"); cli != "" && now != cli {
		_, _ = run(ctx, time.Minute, "update-alternatives", "--set", "php", cli)
	}
	// The package may enable /roundcube for every Apache site: not here.
	if fileExists("/etc/apache2/conf-enabled/roundcube.conf") {
		_, _ = run(ctx, time.Minute, "a2disconf", "-q", "roundcube")
		_, _ = run(ctx, time.Minute, "systemctl", "reload", "apache2")
	}
	if _, err := user.Lookup(rcUser); err != nil {
		if out, err := run(ctx, time.Minute, "useradd", "--system", "--user-group", "--no-create-home",
			"--home-dir", "/nonexistent", "--shell", "/usr/sbin/nologin", rcUser); err != nil {
			return fmt.Errorf("useradd: %s", strings.TrimSpace(string(out)))
		}
	}
	if err := rcPermissions(ctx); err != nil {
		return err
	}
	pool := fmt.Sprintf("/etc/php/%s/fpm/pool.d/sova-rc.conf", v)
	if _, err := writeIfChanged(pool, []byte(rcPool()), 0o644); err != nil {
		return err
	}
	if _, err := writeIfChanged(rcNginx, []byte(rcNginxConf(rcDocRoot())), 0o644); err != nil {
		return err
	}
	if err := testConfigs(ctx, true, false, map[string]bool{v: true}); err != nil {
		_ = os.Remove(rcNginx)
		_ = os.Remove(pool)
		return err
	}
	return reloadServices(ctx, true, false, map[string]bool{v: true})
}

// rcPermissions gives Roundcube's writable places and secrets to its user
// (the package gives them to www-data).
func rcPermissions(ctx context.Context) error {
	for _, p := range []string{"/var/lib/dbconfig-common/sqlite3/roundcube", "/var/lib/roundcube/temp", "/var/log/roundcube"} {
		if fileExists(p) {
			if out, err := run(ctx, time.Minute, "chown", "-R", rcUser+":"+rcUser, p); err != nil {
				return fmt.Errorf("chown %s: %s", p, strings.TrimSpace(string(out)))
			}
		}
	}
	g, err := user.LookupGroup(rcUser)
	if err != nil {
		return err
	}
	var gid int
	fmt.Sscan(g.Gid, &gid)
	for _, f := range []string{"/etc/roundcube/config.inc.php", "/etc/roundcube/debian-db-roundcube.php", "/etc/roundcube/debian-db.php"} {
		if fileExists(f) {
			_ = os.Chown(f, 0, gid)
			_ = os.Chmod(f, 0o640)
		}
	}
	return nil
}

func writeRoundcubeConfig(hostname string) error {
	conf := `<?php
// Managed by SOVA
$config['imap_host'] = 'localhost:143';
$config['smtp_host'] = 'tls://localhost:587';
$config['smtp_user'] = '%u';
$config['smtp_pass'] = '%p';
$config['smtp_conn_options'] = ['ssl' => ['verify_peer' => false, 'verify_peer_name' => false, 'allow_self_signed' => true]];
$config['product_name'] = 'Webmail ` + hostname + `';
$config['request_path'] = '/webmail/';
$config['use_https'] = true;
$config['identities_level'] = 1;
$config['username_domain_forced'] = false;
$config['login_autocomplete'] = 2;
$config['skin'] = 'elastic';
$config['plugins'] = ['archive', 'zipdownload', 'markasjunk'];
$config['draft_autosave'] = 60;
$config['enable_installer'] = false;
$config['support_url'] = '';
`
	if _, err := writeIfChanged(rcSova, []byte(conf), 0o644); err != nil {
		return err
	}
	main := "/etc/roundcube/config.inc.php"
	b, err := os.ReadFile(main)
	if err != nil {
		return err
	}
	line := "include_once '" + rcSova + "'; // SOVA"
	if !strings.Contains(string(b), line) {
		s := strings.TrimRight(string(b), "\n")
		s = strings.TrimSuffix(s, "?>")
		if err := os.WriteFile(main, []byte(s+"\n"+line+"\n"), 0o640); err != nil {
			return err
		}
	}
	return rcPermissions(context.Background())
}

func handleWebmailInstall(ctx context.Context, _ json.RawMessage) (any, error) {
	if !mailInstalled() {
		return nil, fmt.Errorf("install the mail server first")
	}
	if err := installRoundcube(ctx); err != nil {
		return nil, err
	}
	host := systemFQDN(ctx)
	if b, err := os.ReadFile("/etc/mailname"); err == nil && ValidDomain(strings.TrimSpace(string(b))) {
		host = strings.TrimSpace(string(b))
	}
	return nil, writeRoundcubeConfig(host)
}
