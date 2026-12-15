package agent

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Databases can be used from other computers: from the addresses named for
// each database, over TLS only. Three things hold the door, and each would do
// alone: an nftables table of its own lets nobody else reach the port, the
// firewall of the panel on or off; the server knows the user at those
// addresses only; and it refuses them without TLS.
//
// The panel sends the whole wanted state every time and the agent makes it
// so. What the agent has made is written down: accounts and settings that
// somebody else made are never touched.

type DBRemoteAccess struct {
	Engine  string   `json:"engine"`
	Name    string   `json:"name"`
	Users   []string `json:"users"`
	Sources []string `json:"sources"`
}

type DBRemoteParams struct {
	MySQL bool `json:"mysql"`
	PgSQL bool `json:"pgsql"`
	// Restart: an administrator has just switched it, so a database server
	// may be restarted to listen or to stop listening.
	Restart bool             `json:"restart,omitempty"`
	Access  []DBRemoteAccess `json:"access"`
}

type DBRemoteEngine struct {
	On    bool   `json:"on"`
	Port  int    `json:"port,omitempty"`
	Error string `json:"error,omitempty"`
}

type DBRemoteStatus struct {
	MySQL DBRemoteEngine `json:"mysql"`
	PgSQL DBRemoteEngine `json:"pgsql"`
}

// remoteMark is put on packets the guard let through, for the panel's
// firewall to accept as well.
const remoteMark = "0x534f5641"

var (
	remoteState = "/var/lib/sova-agent/db-remote.json"
	remoteGuard = "/etc/sova/db-guard.nft"
)

const (
	remoteUnit    = "/etc/systemd/system/sova-db-guard.service"
	remoteTLSDir  = "/etc/mysql/sova"
	hbaBegin      = "# SOVA remote access: begin (written by the panel)"
	hbaEnd        = "# SOVA remote access: end"
	remoteMyConf  = "zz-sova-remote.cnf"
	remoteMaxRows = 5000
)

type remoteAccount struct {
	User  string   `json:"user"`
	Host  string   `json:"host"`
	DBs   []string `json:"dbs"`
	Print string   `json:"print"` // of the password and the databases it was given
}

type remoteSaved struct {
	MySQL    bool            `json:"mysql"` // the server listens because of us
	PgSQL    bool            `json:"pgsql"`
	Accounts []remoteAccount `json:"accounts"`
	Roles    []string        `json:"roles"` // PostgreSQL users let in last time
}

var remoteMu sync.Mutex

func loadRemote() (st remoteSaved, err error) {
	b, err := os.ReadFile(remoteState)
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &st)
	}
	return st, err
}

func (st *remoteSaved) save() error {
	b, _ := json.Marshal(st)
	tmp := remoteState + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, remoteState)
}

// RemoteSource reads an address a database may be used from: one address,
// or an IPv4 network no larger than /24.
func RemoteSource(s string) (netip.Prefix, error) {
	s = strings.TrimSpace(s)
	p, err := netip.ParsePrefix(s)
	if err != nil {
		a, aerr := netip.ParseAddr(s)
		if aerr != nil || a.Zone() != "" {
			return p, errors.New("not an IP address")
		}
		a = a.Unmap()
		p = netip.PrefixFrom(a, a.BitLen())
	}
	p = p.Masked()
	a := p.Addr()
	if a.Is4In6() || a.IsLoopback() || a.IsUnspecified() || a.IsMulticast() || a.IsLinkLocalUnicast() {
		return p, errors.New("not an address of another computer")
	}
	if a.Is4() && p.Bits() < 24 || a.Is6() && p.Bits() < 128 {
		return p, errors.New("the network is too large")
	}
	return p, nil
}

// SourceText is how the panel keeps and shows it.
func SourceText(p netip.Prefix) string {
	if p.IsSingleIP() {
		return p.Addr().String()
	}
	return p.String()
}

// mysqlHostOf writes it as the host of a MySQL account.
func mysqlHostOf(p netip.Prefix) string {
	if p.IsSingleIP() {
		return p.Addr().String()
	}
	return p.Addr().String() + "/" + net.IP(net.CIDRMask(p.Bits(), 32)).String()
}

func (p *DBRemoteParams) check() error {
	n := 0
	for _, a := range p.Access {
		if !ValidEngine(a.Engine) || !ValidDBName(a.Name) {
			return errors.New("invalid database")
		}
		for _, u := range a.Users {
			if !ValidDBUser(u) {
				return errors.New("invalid user name")
			}
		}
		for _, s := range a.Sources {
			if _, err := RemoteSource(s); err != nil {
				return err
			}
		}
		n += len(a.Users) * len(a.Sources)
	}
	if n > remoteMaxRows {
		return errors.New("too many addresses")
	}
	return nil
}

// sources lists every address of an engine once.
func (p *DBRemoteParams) sources(engine string) []netip.Prefix {
	seen := map[netip.Prefix]bool{}
	var list []netip.Prefix
	for _, a := range p.Access {
		if a.Engine != engine || len(a.Users) == 0 {
			continue
		}
		for _, s := range a.Sources {
			if x, err := RemoteSource(s); err == nil && !seen[x] {
				seen[x] = true
				list = append(list, x)
			}
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].String() < list[j].String() })
	return list
}

// ---------------------------------------------------------------- the guard

type guardPort struct {
	port    int
	sources []netip.Prefix
	// open: the server listened to other computers before the panel came,
	// and whoever uses it so goes on.
	open bool
}

func renderGuard(ports []guardPort) string {
	if len(ports) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("# Written by SOVA: who may reach the database servers from outside.\n")
	b.WriteString("table inet sova_db {}\ndelete table inet sova_db\ntable inet sova_db {\n\tchain input {\n")
	b.WriteString("\t\ttype filter hook input priority -10; policy accept;\n\t\tiif \"lo\" accept\n")
	for _, p := range ports {
		for _, s := range p.sources {
			fam := "ip"
			if s.Addr().Is6() {
				fam = "ip6"
			}
			fmt.Fprintf(&b, "\t\ttcp dport %d %s saddr %s meta mark set %s accept\n", p.port, fam, SourceText(s), remoteMark)
		}
		if !p.open {
			fmt.Fprintf(&b, "\t\ttcp dport %d drop\n", p.port)
		}
	}
	b.WriteString("\t}\n}\n")
	return b.String()
}

const remoteUnitText = `[Unit]
Description=SOVA guard of the database ports
DefaultDependencies=no
Before=network-pre.target shutdown.target
Wants=network-pre.target
Conflicts=shutdown.target
ConditionPathExists=/etc/sova/db-guard.nft

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/sbin/nft -f /etc/sova/db-guard.nft

[Install]
WantedBy=sysinit.target
`

// setGuard loads the table and keeps it over a reboot.
func setGuard(ctx context.Context, script string) error {
	if script == "" {
		if _, err := os.Stat(remoteGuard); err != nil {
			return nil
		}
		out, err := run(ctx, 30*time.Second, "nft", "delete", "table", "inet", "sova_db")
		if err != nil && !strings.Contains(string(out), "No such file") && !strings.Contains(string(out), "does not exist") {
			return fmt.Errorf("nft: %s", strings.TrimSpace(string(out)))
		}
		_, _ = run(ctx, 30*time.Second, "systemctl", "disable", "sova-db-guard.service")
		return os.Remove(remoteGuard)
	}
	if _, err := exec.LookPath("nft"); err != nil {
		if err := installQuietly(ctx, []string{"nftables"}); err != nil {
			return fmt.Errorf("install nftables: %w", err)
		}
	}
	if err := nftLoad(ctx, script); err != nil {
		return err
	}
	if _, err := writeIfChanged(remoteGuard, []byte(script), 0o600); err != nil {
		return err
	}
	changed, err := writeIfChanged(remoteUnit, []byte(remoteUnitText), 0o644)
	if err != nil {
		return err
	}
	if changed {
		_, _ = run(ctx, time.Minute, "systemctl", "daemon-reload")
	}
	if _, err := run(ctx, 30*time.Second, "systemctl", "is-enabled", "--quiet", "sova-db-guard.service"); err != nil {
		if out, err := run(ctx, time.Minute, "systemctl", "enable", "sova-db-guard.service"); err != nil {
			return fmt.Errorf("systemctl enable: %s", strings.TrimSpace(string(out)))
		}
	}
	return nil
}

// ---------------------------------------------------------------- servers

// localOnly: the addresses a server listens on are all of this computer.
func localOnly(list string) bool {
	for _, a := range strings.Split(list, ",") {
		a = strings.Trim(strings.TrimSpace(a), "'\"")
		if a == "" || strings.EqualFold(a, "localhost") {
			continue
		}
		if ip, err := netip.ParseAddr(a); err != nil || !ip.IsLoopback() {
			return false
		}
	}
	return true
}

func mysqlListens(ctx context.Context) (addr string, port int, tls bool, err error) {
	out, err := mysqlExec(ctx, "SHOW GLOBAL VARIABLES WHERE Variable_name IN ('bind_address', 'port', 'have_ssl', 'ssl_cert', 'skip_networking');\n")
	if err != nil {
		return "", 0, false, err
	}
	v := map[string]string{}
	for _, l := range strings.Split(out, "\n") {
		k, x, _ := strings.Cut(strings.TrimSpace(l), "\t")
		v[k] = x
	}
	port, _ = strconv.Atoi(v["port"])
	// An empty one is MariaDB's word for every address.
	if addr = v["bind_address"]; addr == "" {
		addr = "*"
	}
	if v["skip_networking"] == "ON" || v["skip_networking"] == "1" {
		addr = "127.0.0.1"
	}
	if isMySQL() {
		tls = v["ssl_cert"] != ""
	} else {
		tls = v["have_ssl"] == "YES"
	}
	return addr, port, tls, nil
}

func mysqlConfDir() string {
	if isMySQL() {
		return "/etc/mysql/mysql.conf.d"
	}
	return "/etc/mysql/mariadb.conf.d"
}

func restartMySQL(ctx context.Context) error {
	unit := "mariadb"
	if isMySQL() {
		unit = "mysql"
	}
	if out, err := run(ctx, 5*time.Minute, "systemctl", "restart", unit); err != nil {
		return fmt.Errorf("%s: %s", unit, strings.TrimSpace(string(out)))
	}
	return nil
}

// ownCert makes the certificate MariaDB encrypts with. It says nothing about
// who the server is; it keeps the password and the data unread on the way.
func ownCert() error {
	crt, key := remoteTLSDir+"/server.crt", remoteTLSDir+"/server.key"
	if _, err := os.Stat(crt); err == nil {
		if _, err := os.Stat(key); err == nil {
			return nil
		}
	}
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return err
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 100))
	t := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "MariaDB"}, NotBefore: time.Now().Add(-24 * time.Hour), NotAfter: time.Now().AddDate(20, 0, 0),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, t, t, &k.PublicKey, k)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(remoteTLSDir, 0o755); err != nil {
		return err
	}
	_ = os.Chmod(remoteTLSDir, 0o755)
	if err := os.WriteFile(key, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}), 0o600); err != nil {
		return err
	}
	u, err := user.Lookup("mysql")
	if err != nil {
		return err
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	if err := os.Chown(key, uid, gid); err != nil {
		return err
	}
	if err := os.WriteFile(crt, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		return err
	}
	return os.Chmod(crt, 0o644)
}

func openMySQL(ctx context.Context, tls bool) error {
	dir := mysqlConfDir()
	if _, err := os.Stat(dir); err != nil {
		return err
	}
	conf := "# Managed by SOVA: remote access to databases, switched on the Databases page.\n[mysqld]\nbind-address = *\n"
	if !tls {
		if isMySQL() {
			return errors.New("MySQL runs without TLS: set ssl_cert and ssl_key in its settings first")
		}
		if err := ownCert(); err != nil {
			return err
		}
		conf += "ssl_cert = " + remoteTLSDir + "/server.crt\nssl_key = " + remoteTLSDir + "/server.key\n"
	}
	path := filepath.Join(dir, remoteMyConf)
	if err := os.WriteFile(path, []byte(conf), 0o644); err != nil {
		return err
	}
	_ = os.Chmod(path, 0o644)
	err := restartMySQL(ctx)
	if err == nil {
		var addr string
		addr, _, tls, err = mysqlListens(ctx)
		if err == nil && (localOnly(addr) || !tls) {
			err = errors.New("the server did not take the new settings: another file in /etc/mysql overrides them")
		}
	}
	if err != nil {
		// The sites need their databases more than anyone needs this.
		_ = os.Remove(path)
		back, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
		defer cancel()
		if rerr := restartMySQL(back); rerr != nil {
			return fmt.Errorf("%w; and after taking the settings back: %v", err, rerr)
		}
	}
	return err
}

func pgSetting(ctx context.Context, name string) (string, error) {
	out, err := pgExec(ctx, "SHOW "+name+";\n")
	return strings.TrimSpace(out), err
}

func pgListen(ctx context.Context, on bool) error {
	sql := "ALTER SYSTEM RESET listen_addresses;\n"
	if on {
		sql = "ALTER SYSTEM SET listen_addresses = '*';\n"
	}
	if _, err := pgExec(ctx, sql); err != nil {
		return err
	}
	if out, err := run(ctx, 5*time.Minute, "systemctl", "restart", "postgresql"); err != nil {
		return fmt.Errorf("postgresql: %s", strings.TrimSpace(string(out)))
	}
	// The umbrella unit does not wait for the server.
	for try := 0; ; try++ {
		addr, err := pgSetting(ctx, "listen_addresses")
		if err == nil {
			if on == localOnly(addr) {
				return errors.New("PostgreSQL did not take the new settings")
			}
			return nil
		}
		if try == 60 || ctx.Err() != nil {
			return err
		}
		time.Sleep(time.Second)
	}
}

// ---------------------------------------------------------------- MySQL users

// wantedAccounts is who should be let in: a user at each address, with the
// databases it has there.
func (p *DBRemoteParams) wantedAccounts() []remoteAccount {
	m := map[[2]string]*remoteAccount{}
	for _, a := range p.Access {
		if a.Engine != "mysql" {
			continue
		}
		for _, u := range a.Users {
			for _, s := range a.Sources {
				x, err := RemoteSource(s)
				if err != nil {
					continue
				}
				k := [2]string{u, mysqlHostOf(x)}
				if m[k] == nil {
					m[k] = &remoteAccount{User: u, Host: k[1]}
				}
				if !slices.Contains(m[k].DBs, a.Name) {
					m[k].DBs = append(m[k].DBs, a.Name)
				}
			}
		}
	}
	list := []remoteAccount{}
	for _, x := range m {
		sort.Strings(x.DBs)
		list = append(list, *x)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].User+"@"+list[i].Host < list[j].User+"@"+list[j].Host })
	return list
}

func (a *remoteAccount) at() string { return myLit(a.User) + "@" + myLit(a.Host) }
func (a *remoteAccount) same(b remoteAccount) bool {
	return a.User == b.User && a.Host == b.Host
}

// dropRemoteAccount removes one, ends its connections, and hands what it
// made to the same user of this server: a view whose definer is gone fails.
func dropRemoteAccount(ctx context.Context, a remoteAccount) error {
	for _, db := range a.DBs {
		if here, err := dbExists(ctx, "mysql", db); err != nil {
			return err
		} else if here {
			if err := giveDefiners(ctx, db, a.User, a.Host, a.User); err != nil {
				return fmt.Errorf("%s: %w", db, err)
			}
		}
	}
	if _, err := mysqlExec(ctx, "DROP USER IF EXISTS "+a.at()+";\n"); err != nil {
		return err
	}
	out, err := mysqlExec(ctx, "SELECT ID, HOST FROM information_schema.PROCESSLIST WHERE USER = "+myLit(a.User)+";\n")
	if err != nil {
		return err
	}
	for _, l := range strings.Split(out, "\n") {
		id, from, _ := strings.Cut(strings.TrimSpace(l), "\t")
		if _, err := strconv.ParseUint(id, 10, 64); err == nil && a.covers(from) {
			_, _ = mysqlExec(ctx, "KILL "+id+";\n")
		}
	}
	return nil
}

// covers: a connection from "address:port" came in by this account.
func (a *remoteAccount) covers(from string) bool {
	i := strings.LastIndexByte(from, ':')
	if i < 0 {
		return false
	}
	ip, err := netip.ParseAddr(strings.Trim(from[:i], "[]"))
	if err != nil {
		return false
	}
	addr, mask, network := strings.Cut(a.Host, "/")
	base, err := netip.ParseAddr(addr)
	if err != nil {
		return false
	}
	bits := base.BitLen()
	if network {
		m, err := netip.ParseAddr(mask)
		if err != nil || !m.Is4() {
			return false
		}
		b := m.As4()
		bits, _ = net.IPMask(b[:]).Size()
	}
	return netip.PrefixFrom(base, bits).Contains(ip.Unmap())
}

func syncMySQLAccounts(ctx context.Context, st *remoteSaved, want []remoteAccount) error {
	var problems []string
	kept := []remoteAccount{}
	for _, old := range st.Accounts {
		if slices.ContainsFunc(want, old.same) {
			kept = append(kept, old)
			continue
		}
		if err := dropRemoteAccount(ctx, old); err != nil {
			problems = append(problems, old.User+": "+err.Error())
			kept = append(kept, old)
		}
	}
	st.Accounts = kept
	if err := st.save(); err != nil {
		return err
	}
	if len(want) == 0 {
		return join(problems)
	}
	out, err := mysqlExec(ctx, "SELECT HEX(User), HEX(Host) FROM mysql.user WHERE Host <> 'localhost';\n")
	if err != nil {
		return err
	}
	here := map[string]bool{}
	for _, l := range strings.Split(out, "\n") {
		u, h, _ := strings.Cut(strings.TrimSpace(l), "\t")
		user, _ := unhex(u)
		host, _ := unhex(h)
		here[user+"@"+strings.ToLower(host)] = true
	}
	for _, w := range want {
		i := slices.IndexFunc(st.Accounts, w.same)
		exists := here[w.User+"@"+w.Host]
		if exists && i < 0 {
			problems = append(problems, w.User+"@"+w.Host+" was made by somebody else and is left as it is")
			continue
		}
		auth, err := mysqlUserAuth(ctx, w.User)
		if err == nil && auth.Hash == "" {
			err = errors.New("the user has no password here")
		}
		var by string
		if err == nil {
			by, err = identifiedBy(mysqlFlavor(), auth)
		}
		if err != nil {
			problems = append(problems, w.User+": "+err.Error())
			continue
		}
		sum := sha256.Sum256([]byte(by + "\n" + strings.Join(w.DBs, "\n")))
		w.Print = hex.EncodeToString(sum[:])
		if exists && st.Accounts[i].Print == w.Print {
			continue
		}
		sql := ""
		if !exists {
			sql = fmt.Sprintf("CREATE USER %s %s REQUIRE SSL;\n", w.at(), by)
		} else {
			sql = fmt.Sprintf("ALTER USER %s %s REQUIRE SSL;\nREVOKE ALL PRIVILEGES, GRANT OPTION FROM %s;\n", w.at(), by, w.at())
		}
		for _, db := range w.DBs {
			gn, err := grantName(ctx, db)
			if err != nil {
				return err
			}
			sql += fmt.Sprintf("GRANT ALL PRIVILEGES ON `%s`.* TO %s;\n", gn, w.at())
		}
		// Written down first: one half made is still ours to finish.
		unsure := w
		unsure.Print = ""
		if i < 0 {
			st.Accounts = append(st.Accounts, unsure)
			i = len(st.Accounts) - 1
		} else {
			unsure.DBs = union(st.Accounts[i].DBs, w.DBs)
			st.Accounts[i] = unsure
		}
		if err := st.save(); err != nil {
			return err
		}
		if _, err := mysqlExec(ctx, sql); err != nil {
			problems = append(problems, w.User+": "+err.Error())
			continue
		}
		st.Accounts[i] = w
		if err := st.save(); err != nil {
			return err
		}
	}
	return join(problems)
}

func union(a, b []string) []string {
	out := slices.Clone(a)
	for _, x := range b {
		if !slices.Contains(out, x) {
			out = append(out, x)
		}
	}
	return out
}

func join(problems []string) error {
	if len(problems) == 0 {
		return nil
	}
	return errors.New(strings.Join(problems, "; "))
}

// dropRemoteOf takes a MySQL database's remote accounts away before it is
// closed or dropped. Those with other databases come back at the next sync.
func dropRemoteOf(ctx context.Context, name string) error {
	remoteMu.Lock()
	defer remoteMu.Unlock()
	st, err := loadRemote()
	if err != nil {
		return err
	}
	kept := []remoteAccount{}
	for _, a := range st.Accounts {
		if !slices.Contains(a.DBs, name) {
			kept = append(kept, a)
		} else if err := dropRemoteAccount(ctx, a); err != nil {
			return err
		}
	}
	if len(kept) == len(st.Accounts) {
		return nil
	}
	st.Accounts = kept
	return st.save()
}

// ---------------------------------------------------------------- PostgreSQL

// hbaLines: a password of the old md5 kind needs its own method.
func (p *DBRemoteParams) hbaLines(md5 map[string]bool) []string {
	var lines []string
	for _, a := range p.Access {
		if a.Engine != "pgsql" {
			continue
		}
		for _, u := range a.Users {
			for _, s := range a.Sources {
				x, err := RemoteSource(s)
				if err != nil {
					continue
				}
				method := "scram-sha-256"
				if md5[u] {
					method = "md5"
				}
				lines = append(lines, fmt.Sprintf("hostssl \"%s\" \"%s\" %s %s", a.Name, u, x, method))
			}
		}
	}
	sort.Strings(lines)
	return slices.Compact(lines)
}

// putHBA replaces the panel's lines at the end of pg_hba.conf.
func putHBA(text string, lines []string) string {
	if i := strings.Index(text, hbaBegin); i >= 0 {
		rest := ""
		if j := strings.Index(text[i:], hbaEnd); j >= 0 {
			rest = strings.TrimPrefix(text[i+j+len(hbaEnd):], "\n")
		}
		text = text[:i] + rest
	}
	if len(lines) == 0 {
		return text
	}
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	return text + hbaBegin + "\n" + strings.Join(lines, "\n") + "\n" + hbaEnd + "\n"
}

func syncPgHBA(ctx context.Context, st *remoteSaved, p *DBRemoteParams) error {
	path, err := pgSetting(ctx, "hba_file")
	if err != nil {
		return err
	}
	old, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	out, err := pgExec(ctx, "SELECT rolname FROM pg_authid WHERE rolpassword LIKE 'md5%';\n")
	if err != nil {
		return err
	}
	md5 := map[string]bool{}
	for _, r := range strings.Fields(out) {
		md5[r] = true
	}
	lines := p.hbaLines(md5)
	if text := putHBA(string(old), lines); text != string(old) {
		fi, err := os.Stat(path)
		if err != nil {
			return err
		}
		write := func(b []byte) error {
			tmp := path + ".sova"
			if err := os.WriteFile(tmp, b, 0o600); err != nil {
				return err
			}
			if o, ok := fi.Sys().(*syscall.Stat_t); ok {
				_ = os.Chown(tmp, int(o.Uid), int(o.Gid))
			}
			_ = os.Chmod(tmp, fi.Mode().Perm())
			return os.Rename(tmp, path)
		}
		if err := write([]byte(text)); err != nil {
			return err
		}
		// A file PostgreSQL cannot read would lock everybody out at the
		// next restart.
		bad, err := pgExec(ctx, "SELECT line_number || ': ' || error FROM pg_hba_file_rules WHERE error IS NOT NULL;\n")
		if err == nil && strings.TrimSpace(bad) != "" {
			err = errors.New("pg_hba.conf: " + strings.TrimSpace(bad))
		}
		if err != nil {
			return errors.Join(err, write(old))
		}
		if _, err := pgExec(ctx, "SELECT pg_reload_conf();\n"); err != nil {
			return err
		}
	}
	// End the connections of those let in before and not any more.
	roles := []string{}
	var allowed []string
	for _, a := range p.Access {
		if a.Engine != "pgsql" {
			continue
		}
		for _, u := range a.Users {
			for _, s := range a.Sources {
				if x, err := RemoteSource(s); err == nil {
					allowed = append(allowed, fmt.Sprintf("(datname = '%s' AND usename = '%s' AND client_addr <<= '%s')", a.Name, u, x))
					if !slices.Contains(roles, u) {
						roles = append(roles, u)
					}
				}
			}
		}
	}
	if all := union(st.Roles, roles); len(all) > 0 {
		sql := "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE client_addr IS NOT NULL AND NOT client_addr <<= '127.0.0.0/8' AND client_addr <> '::1' AND usename IN ('" + strings.Join(all, "', '") + "')"
		if len(allowed) > 0 {
			sql += " AND NOT (" + strings.Join(allowed, " OR ") + ")"
		}
		if _, err := pgExec(ctx, sql+";\n"); err != nil {
			return err
		}
	}
	st.Roles = roles
	return st.save()
}

// ---------------------------------------------------------------- the whole

func handleDBRemote(ctx context.Context, params json.RawMessage) (any, error) {
	var p DBRemoteParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if err := p.check(); err != nil {
		return nil, err
	}
	remoteMu.Lock()
	defer remoteMu.Unlock()
	st, err := loadRemote()
	if err != nil {
		return nil, err
	}
	var res DBRemoteStatus
	var guard []guardPort
	var after []func() error // once the guard stands

	// What the panel does not want any more goes first, then the guard is
	// set, and only behind it a server begins to listen.
	if !p.MySQL && !st.MySQL && len(st.Accounts) == 0 {
		// nothing of ours there
	} else if addr, port, tls, err := mysqlListens(ctx); err != nil {
		res.MySQL.Error = err.Error()
		if st.MySQL {
			guard = append(guard, guardPort{port: 3306}) // nobody, until it answers
		}
	} else {
		res.MySQL.Port = port
		foreign := !localOnly(addr) && !st.MySQL
		g := guardPort{port: port, open: foreign}
		if p.MySQL {
			g.sources = p.sources("mysql")
			res.MySQL.On = true
			fail := func(err error) error {
				res.MySQL.On, res.MySQL.Error = false, err.Error()
				return nil
			}
			after = append(after, func() error {
				if localOnly(addr) {
					if !p.Restart {
						return fail(errors.New("the server does not listen to other computers: switch remote access off and on"))
					}
					st.MySQL = true
					if err := st.save(); err != nil {
						return err
					}
					if err := openMySQL(ctx, tls); err != nil {
						st.MySQL = false
						_ = st.save()
						return fail(err)
					}
				} else if !tls {
					return fail(errors.New("the server runs without TLS"))
				}
				if err := syncMySQLAccounts(ctx, &st, p.wantedAccounts()); err != nil {
					res.MySQL.Error = err.Error()
				}
				return nil
			})
		} else {
			if err := syncMySQLAccounts(ctx, &st, nil); err != nil {
				res.MySQL.Error = err.Error()
			}
			if st.MySQL && p.Restart {
				path := filepath.Join(mysqlConfDir(), remoteMyConf)
				if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
					return nil, err
				}
				if err := restartMySQL(ctx); err != nil {
					return nil, err
				}
				st.MySQL = false
				if err := st.save(); err != nil {
					return nil, err
				}
			}
		}
		if p.MySQL || st.MySQL {
			guard = append(guard, g)
		}
	}

	if !p.PgSQL && !st.PgSQL && len(st.Roles) == 0 {
		// nothing of ours there
	} else if addr, err := pgSetting(ctx, "listen_addresses"); err != nil {
		res.PgSQL.Error = err.Error()
		if st.PgSQL {
			guard = append(guard, guardPort{port: 5432})
		}
	} else {
		v, err := pgSetting(ctx, "port")
		if err != nil {
			return nil, err
		}
		port, _ := strconv.Atoi(v)
		res.PgSQL.Port = port
		foreign := !localOnly(addr) && !st.PgSQL
		g := guardPort{port: port, open: foreign}
		if p.PgSQL {
			g.sources = p.sources("pgsql")
			res.PgSQL.On = true
			fail := func(err error) error {
				res.PgSQL.On, res.PgSQL.Error = false, err.Error()
				return nil
			}
			after = append(after, func() error {
				if v, err := pgSetting(ctx, "ssl"); err != nil || v != "on" {
					return fail(errors.New("PostgreSQL runs without TLS: turn ssl on in its settings first"))
				}
				if localOnly(addr) {
					if !p.Restart {
						return fail(errors.New("the server does not listen to other computers: switch remote access off and on"))
					}
					st.PgSQL = true
					if err := st.save(); err != nil {
						return err
					}
					if err := pgListen(ctx, true); err != nil {
						back, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
						defer cancel()
						if pgListen(back, false) == nil {
							st.PgSQL = false
							_ = st.save()
						}
						return fail(err)
					}
				}
				if err := syncPgHBA(ctx, &st, &p); err != nil {
					res.PgSQL.Error = err.Error()
				}
				return nil
			})
		} else {
			if err := syncPgHBA(ctx, &st, &DBRemoteParams{}); err != nil {
				res.PgSQL.Error = err.Error()
			}
			if st.PgSQL && p.Restart {
				if err := pgListen(ctx, false); err != nil {
					return nil, err
				}
				st.PgSQL = false
				if err := st.save(); err != nil {
					return nil, err
				}
			}
		}
		if p.PgSQL || st.PgSQL {
			guard = append(guard, g)
		}
	}

	if err := setGuard(ctx, renderGuard(guard)); err != nil {
		return nil, err
	}
	for _, f := range after {
		if err := f(); err != nil {
			return nil, err
		}
	}
	return res, nil
}
