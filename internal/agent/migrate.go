package agent

import (
	"bufio"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"
)

// Moving a server: the old one hands out what the panel database does not
// hold (password hashes, certificates); the new one takes archives in and
// recreates accounts with the same hashes, so nothing has to be reset.

type DBUserRef struct {
	Engine string `json:"engine"`
	Name   string `json:"name"`
}

type MigrateSecretsParams struct {
	Owners  []string    `json:"owners"`
	DBUsers []DBUserRef `json:"db_users"`
	Sites   []int64     `json:"sites"`
	Mail    []string    `json:"mail"`  // domains whose DKIM keys go along
	Zones   []string    `json:"zones"` // signed zones whose keys go along
}

type CertPair struct {
	Cert string `json:"cert"`
	Key  string `json:"key"`
}

type DBAuth struct {
	Plugin string `json:"plugin,omitempty"` // MariaDB only
	Hash   string `json:"hash"`
}

type MigrateSecrets struct {
	Shadow map[string]string            `json:"shadow"`  // owner -> crypt hash
	DBAuth map[string]DBAuth            `json:"db_auth"` // "engine:user" -> hash
	Certs  map[string]CertPair          `json:"certs"`   // site id -> PEMs
	DKIM   map[string]string            `json:"dkim"`    // mail domain -> private key PEM
	DNSSEC map[string]map[string]string `json:"dnssec"`  // zone -> key file name -> content
}

var (
	cryptRe  = regexp.MustCompile(`^\$(1|5|6|y|gy|7|2[aby])\$[./0-9A-Za-z$=,]{8,300}$`)
	myHashRe = regexp.MustCompile(`^[*./0-9A-Za-z+=$]{0,200}$`)
	pgHashRe = regexp.MustCompile(`^(SCRAM-SHA-256\$[0-9]{1,7}:[A-Za-z0-9+/=]{1,100}\$[A-Za-z0-9+/=]{1,100}:[A-Za-z0-9+/=]{1,100}|md5[0-9a-f]{32})$`)
)

// ValidCryptHash accepts the hashes chpasswd -e / usermod -p take.
func ValidCryptHash(h string) bool { return cryptRe.MatchString(h) }

func validDBAuth(engine string, a DBAuth) bool {
	if engine == "mysql" {
		return (a.Plugin == "mysql_native_password" || a.Plugin == "ed25519") && a.Hash != "" && myHashRe.MatchString(a.Hash)
	}
	return pgHashRe.MatchString(a.Hash)
}

func handleMigrateSecrets(ctx context.Context, params json.RawMessage) (any, error) {
	var p MigrateSecretsParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	out := MigrateSecrets{Shadow: map[string]string{}, DBAuth: map[string]DBAuth{}, Certs: map[string]CertPair{}, DKIM: map[string]string{}, DNSSEC: map[string]map[string]string{}}
	for _, z := range p.Zones {
		if k := ExportZoneKeys(z); len(k) > 0 {
			out.DNSSEC[z] = k
		}
	}
	for _, d := range p.Mail {
		if ValidDomain(d) {
			if k, err := os.ReadFile(fmt.Sprintf("%s/%s.%s.key", rspamdDKIMDir, d, DKIMSelector)); err == nil {
				out.DKIM[d] = string(k)
			}
		}
	}

	want := map[string]bool{}
	for _, o := range p.Owners {
		if _, _, _, err := ownerAccount(o); err == nil {
			want[o] = true
		}
	}
	if len(want) > 0 {
		f, err := os.Open("/etc/shadow")
		if err != nil {
			return nil, err
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			parts := strings.SplitN(sc.Text(), ":", 3)
			if len(parts) == 3 && want[parts[0]] && ValidCryptHash(strings.TrimPrefix(parts[1], "!")) {
				out.Shadow[parts[0]] = strings.TrimPrefix(parts[1], "!")
			}
		}
		f.Close()
	}

	for _, u := range p.DBUsers {
		if !ValidEngine(u.Engine) || !ValidDBUser(u.Name) {
			continue
		}
		var a DBAuth
		if u.Engine == "mysql" {
			res, err := mysqlExec(ctx, fmt.Sprintf("SELECT IFNULL(JSON_VALUE(Priv, '$.plugin'), ''), IFNULL(JSON_VALUE(Priv, '$.authentication_string'), '') FROM mysql.global_priv WHERE User = '%s' AND Host = 'localhost';\n", u.Name))
			if err != nil {
				continue
			}
			plugin, hash, _ := strings.Cut(strings.TrimSpace(res), "\t")
			a = DBAuth{Plugin: plugin, Hash: hash}
		} else {
			res, err := pgExec(ctx, fmt.Sprintf("SELECT rolpassword FROM pg_authid WHERE rolname = %s;\n", pgLit(u.Name)))
			if err != nil {
				continue
			}
			a = DBAuth{Hash: strings.TrimSpace(res)}
		}
		if validDBAuth(u.Engine, a) {
			out.DBAuth[u.Engine+":"+u.Name] = a
		}
	}

	for _, id := range p.Sites {
		c, err1 := os.ReadFile(SSLCertPath(id))
		k, err2 := os.ReadFile(SSLKeyPath(id))
		if err1 == nil && err2 == nil {
			out.Certs[fmt.Sprint(id)] = CertPair{Cert: string(c), Key: string(k)}
		}
	}
	return out, nil
}

// ---------------------------------------------------------------- receiving side

type BackupReceiveParams struct {
	Run  string `json:"run"`
	File string `json:"file"`
	Size int64  `json:"size"` // expected; -1 when unknown
}

// streamBackupReceive stores an archive coming from another server in a run
// folder, where the restore handlers pick it up as a local backup.
func streamBackupReceive(ctx context.Context, params json.RawMessage, in io.Reader, out io.Writer) error {
	var p BackupReceiveParams
	err := decode(params, &p)
	if err == nil && !ValidBackupFile(p.File) {
		err = errors.New("invalid archive name")
	}
	var dir string
	if err == nil {
		dir, err = ensureRunDir(p.Run)
	}
	if err != nil {
		writeResponse(out, nil, err)
		return err
	}
	path := dir + "/" + p.File
	f, err := os.OpenFile(path+".part", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		writeResponse(out, nil, err)
		return err
	}
	n, err := io.Copy(f, in)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && p.Size >= 0 && n != p.Size {
		err = fmt.Errorf("got %d of %d bytes", n, p.Size)
	}
	if err == nil {
		err = os.Rename(path+".part", path)
	}
	if err != nil {
		_ = os.Remove(path + ".part")
		writeResponse(out, nil, err)
		return err
	}
	writeResponse(out, BackupItem{File: p.File, Size: n}, nil)
	return nil
}

// setCryptHash puts an existing password hash on an owner account.
func setCryptHash(ctx context.Context, owner, hash string) error {
	if !ValidCryptHash(hash) {
		return errors.New("invalid password hash")
	}
	if out, err := run(ctx, time.Minute, "usermod", "-p", hash, owner); err != nil {
		return fmt.Errorf("usermod: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

type DKIMImportParams struct {
	Domain string `json:"domain"`
	Key    string `json:"key"` // PEM
}

// handleDKIMImport installs a domain's DKIM key from the old server, so the
// published DNS record stays valid.
func handleDKIMImport(_ context.Context, params json.RawMessage) (any, error) {
	var p DKIMImportParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if !ValidDomain(p.Domain) {
		return nil, errors.New("invalid domain")
	}
	blk, _ := pem.Decode([]byte(p.Key))
	if blk == nil {
		return nil, errors.New("not a PEM key")
	}
	if _, err := x509.ParsePKCS1PrivateKey(blk.Bytes); err != nil {
		if _, err := x509.ParsePKCS8PrivateKey(blk.Bytes); err != nil {
			return nil, errors.New("not an RSA key")
		}
	}
	if err := mailDirs(); err != nil {
		return nil, err
	}
	path := fmt.Sprintf("%s/%s.%s.key", rspamdDKIMDir, p.Domain, DKIMSelector)
	if err := os.WriteFile(path, pem.EncodeToMemory(blk), 0o640); err != nil {
		return nil, err
	}
	if uid, gid, err := lookupIDs("_rspamd"); err == nil {
		_ = os.Chown(path, uid, gid)
	}
	return nil, nil
}
