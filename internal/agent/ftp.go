package agent

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// FTP is Pure-FTPd with virtual accounts (PureDB): each account works as a
// site owner's Linux user, locked into a folder of that owner's data.
const (
	ftpConfDir   = "/etc/pure-ftpd/conf"
	ftpAuthDir   = "/etc/pure-ftpd/auth"
	ftpPasswd    = "/etc/pure-ftpd/pureftpd.passwd"
	ftpDB        = "/etc/pure-ftpd/pureftpd.pdb"
	ftpCert      = "/etc/ssl/private/pure-ftpd.pem"
	FTPPassive   = "30000-30999"
	ftpUnit      = "pure-ftpd"
	ftpMaxPerIP  = "10"
	ftpMaxClient = "100"
)

var (
	ftpLoginRe = regexp.MustCompile(`^[a-z][a-z0-9._-]{1,31}$`)
	ftpDirRe   = regexp.MustCompile(`^[A-Za-z0-9._ @+-]+(/[A-Za-z0-9._ @+-]+)*$`)
)

func ValidFTPLogin(s string) bool { return ftpLoginRe.MatchString(s) }

// ValidFTPDir: a folder inside the owner's data folder, "" for data itself.
func ValidFTPDir(s string) bool {
	if s == "" {
		return true
	}
	if len(s) > 200 || !ftpDirRe.MatchString(s) {
		return false
	}
	for _, p := range strings.Split(s, "/") {
		if p == "." || p == ".." {
			return false
		}
	}
	return true
}

type FTPAccount struct {
	Login   string `json:"login"`
	Owner   string `json:"owner"`
	Dir     string `json:"dir"`  // relative to /var/www/<owner>/data
	Hash    string `json:"hash"` // SHA512-CRYPT
	Enabled bool   `json:"enabled"`
}

type FTPSpec struct {
	Accounts []FTPAccount `json:"accounts"`
}

type FTPStatus struct {
	Installed bool `json:"installed"`
	Active    bool `json:"active"`
}

func ftpInstalled() bool {
	_, err := os.Stat("/usr/sbin/pure-ftpd")
	return err == nil
}

func handleFTPStatus(ctx context.Context, _ json.RawMessage) (any, error) {
	st := FTPStatus{Installed: ftpInstalled()}
	if st.Installed {
		st.Active = ftpRunning("/proc")
	}
	return st, nil
}

// ftpRunning looks for the server itself. systemd calls its old-style service
// active even when the server ended at once, as when port 21 is taken.
func ftpRunning(proc string) bool {
	comms, _ := filepath.Glob(proc + "/[0-9]*/comm")
	for _, c := range comms {
		if b, _ := os.ReadFile(c); strings.TrimSpace(string(b)) == "pure-ftpd" {
			return true
		}
	}
	return false
}

// ftpDirPath checks the folder exists and reaches nothing through links.
func ftpDirPath(owner, dir string) (string, int, int, error) {
	uid, gid, home, err := ownerAccount(owner)
	if err != nil {
		return "", 0, 0, err
	}
	if !ValidFTPDir(dir) {
		return "", 0, 0, fmt.Errorf("invalid folder %q", dir)
	}
	p := home + "/data"
	if dir != "" {
		p += "/" + dir
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil || real != p {
		return "", 0, 0, fmt.Errorf("the folder %s does not exist", p)
	}
	if fi, err := os.Stat(p); err != nil || !fi.IsDir() {
		return "", 0, 0, fmt.Errorf("%s is not a folder", p)
	}
	return p, uid, gid, nil
}

// CheckFTPDir lets the panel check a folder before saving.
type FTPDirParams struct {
	Owner string `json:"owner"`
	Dir   string `json:"dir"`
}

func handleFTPCheckDir(_ context.Context, params json.RawMessage) (any, error) {
	var p FTPDirParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	_, _, _, err := ftpDirPath(p.Owner, p.Dir)
	return nil, err
}

// handleFTPApply writes every account and rebuilds the database Pure-FTPd
// reads on each login (no restart needed).
func handleFTPApply(ctx context.Context, params json.RawMessage) (any, error) {
	var p FTPSpec
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if !ftpInstalled() {
		return nil, errors.New("the FTP server is not installed")
	}
	sort.Slice(p.Accounts, func(i, j int) bool { return p.Accounts[i].Login < p.Accounts[j].Login })
	var b bytes.Buffer
	seen := map[string]bool{}
	var skipped []string
	for _, a := range p.Accounts {
		if !ValidFTPLogin(a.Login) || seen[a.Login] || !ValidCryptHash(a.Hash) {
			return nil, fmt.Errorf("invalid FTP account %q", a.Login)
		}
		seen[a.Login] = true
		if !a.Enabled {
			continue
		}
		dir, uid, gid, err := ftpDirPath(a.Owner, a.Dir)
		if err != nil {
			skipped = append(skipped, a.Login+": "+err.Error())
			continue
		}
		fmt.Fprintf(&b, "%s:%s:%d:%d::%s/./::::::::::::\n", a.Login, a.Hash, uid, gid, dir)
	}
	configMu.Lock()
	defer configMu.Unlock()
	old, _ := os.ReadFile(ftpPasswd)
	if _, err := writeIfChanged(ftpPasswd, b.Bytes(), 0o600); err != nil {
		return nil, err
	}
	if out, err := run(ctx, time.Minute, "pure-pw", "mkdb", ftpDB, "-f", ftpPasswd); err != nil {
		return nil, fmt.Errorf("pure-pw: %s", strings.TrimSpace(string(out)))
	}
	_ = os.Chmod(ftpDB, 0o600)
	if gone := ftpGone(old, b.Bytes()); len(gone) > 0 {
		if err := endFTP(ctx, gone); err != nil {
			// The next apply must find them again.
			_ = os.WriteFile(ftpPasswd, old, 0o600)
			return nil, err
		}
	}
	return map[string]any{"skipped": skipped}, nil
}

// ftpGone are the logins that may no longer do what they could: removed,
// turned off, with another password or folder.
func ftpGone(old, now []byte) map[string]bool {
	keep := map[string]bool{}
	for _, l := range strings.Split(string(now), "\n") {
		keep[l] = true
	}
	gone := map[string]bool{}
	for _, l := range strings.Split(string(old), "\n") {
		if login, _, ok := strings.Cut(l, ":"); ok && !keep[l] {
			gone[login] = true
		}
	}
	return gone
}

// ftpSessions finds the processes of these logins' sessions in the answer
// of pure-ftpwho -s: pid|login|...
func ftpSessions(who string, logins map[string]bool) []int {
	var pids []int
	for _, l := range strings.Split(who, "\n") {
		f := strings.Split(l, "|")
		if len(f) < 3 || !logins[strings.ReplaceAll(f[1], "\\", "")] {
			continue
		}
		if pid, err := strconv.Atoi(strings.TrimSpace(f[0])); err == nil && pid > 1 {
			pids = append(pids, pid)
		}
	}
	return pids
}

// endFTP ends the sessions these logins have open.
func endFTP(ctx context.Context, logins map[string]bool) error {
	out, err := run(ctx, 30*time.Second, "pure-ftpwho", "-s")
	if err != nil {
		if _, off := run(ctx, 10*time.Second, "systemctl", "is-active", "--quiet", ftpUnit); off != nil {
			return nil // not running: no sessions
		}
		return fmt.Errorf("pure-ftpwho: %v %s", err, strings.TrimSpace(string(out)))
	}
	for _, pid := range ftpSessions(string(out), logins) {
		// A number may have gone to another program meanwhile.
		if comm, _ := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid)); !strings.HasPrefix(string(comm), "pure-ftpd") {
			continue
		}
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && err != syscall.ESRCH {
			return fmt.Errorf("ending an FTP session: %w", err)
		}
	}
	return nil
}

// ftpOptions are Debian's one-file-per-option settings of pure-ftpd-wrapper.
var ftpOptions = map[string]string{
	"ChrootEveryone":       "yes",
	"NoAnonymous":          "yes",
	"PureDB":               ftpDB,
	"UnixAuthentication":   "no",
	"PAMAuthentication":    "no",
	"PassivePortRange":     strings.Replace(FTPPassive, "-", " ", 1),
	"TLS":                  "1",
	"MinUID":               "1000",
	"DontResolve":          "yes",
	"Umask":                "133 022",
	"MaxClientsPerIP":      ftpMaxPerIP,
	"MaxClientsNumber":     ftpMaxClient,
	"CreateHomeDir":        "no",
	"ProhibitDotFilesRead": "no",
	"AltLog":               "clf:/var/log/pure-ftpd/transfer.log",
}

func handleFTPInstall(ctx context.Context, _ json.RawMessage) (any, error) {
	configMu.Lock()
	defer configMu.Unlock()
	if err := installQuietly(ctx, []string{"pure-ftpd"}); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(ftpConfDir, 0o755); err != nil {
		return nil, err
	}
	for k, v := range ftpOptions {
		if _, err := writeIfChanged(ftpConfDir+"/"+k, []byte(v+"\n"), 0o644); err != nil {
			return nil, err
		}
	}
	// Only our database: no logins with Linux or PAM passwords.
	for _, l := range []string{"65unix", "70pam"} {
		_ = os.Remove(ftpAuthDir + "/" + l)
	}
	_ = os.MkdirAll(ftpAuthDir, 0o755)
	if _, err := os.Lstat(ftpAuthDir + "/50pure"); err != nil {
		if err := os.Symlink("../conf/PureDB", ftpAuthDir+"/50pure"); err != nil {
			return nil, err
		}
	}
	if _, err := os.Stat(ftpPasswd); err != nil {
		if err := os.WriteFile(ftpPasswd, nil, 0o600); err != nil {
			return nil, err
		}
	}
	if out, err := run(ctx, time.Minute, "pure-pw", "mkdb", ftpDB, "-f", ftpPasswd); err != nil {
		return nil, fmt.Errorf("pure-pw: %s", strings.TrimSpace(string(out)))
	}
	if err := ftpSelfSigned(); err != nil {
		return nil, err
	}
	_ = os.MkdirAll("/var/log/pure-ftpd", 0o755)
	for _, args := range [][]string{{"enable", "--quiet", ftpUnit}, {"restart", ftpUnit}} {
		if out, err := run(ctx, 2*time.Minute, "systemctl", args...); err != nil {
			return nil, fmt.Errorf("systemctl %s: %s", args[0], strings.TrimSpace(string(out)))
		}
	}
	for try := 0; !ftpRunning("/proc"); try++ {
		if try == 10 {
			return nil, errors.New("Pure-FTPd is installed but does not stay running: another program probably holds port 21. Remove it, then restart pure-ftpd on the services page")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	if out, err := run(ctx, 30*time.Second, "ufw", "status"); err == nil && bytes.Contains(out, []byte("Status: active")) {
		_, _ = run(ctx, 30*time.Second, "ufw", "allow", "21/tcp")
		_, _ = run(ctx, 30*time.Second, "ufw", "allow", strings.Replace(FTPPassive, "-", ":", 1)+"/tcp")
	}
	return map[string]any{"steps": []string{"Pure-FTPd installed and running"}}, nil
}

// ftpSelfSigned makes the certificate for FTPS once (cert and key in one file).
func ftpSelfSigned() error {
	if _, err := os.Stat(ftpCert); err == nil {
		return nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	host, _ := os.Hostname()
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	tpl := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: host}, DNSNames: []string{host},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(10, 0, 0),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return err
	}
	kb, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return err
	}
	data := append(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	if err := os.MkdirAll(filepath.Dir(ftpCert), 0o710); err != nil {
		return err
	}
	return os.WriteFile(ftpCert, data, 0o600)
}
