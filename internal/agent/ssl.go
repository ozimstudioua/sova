package agent

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Certificates live with root only: /etc/sova/ssl/site-<id>/{fullchain,key}.pem.
// The panel never stores private keys: the agent makes the key and the CSR,
// the panel gets the certificate from the CA, the agent installs it.
const SSLRoot = "/etc/sova/ssl"

func SSLDir(siteID int64) string      { return fmt.Sprintf("%s/site-%d", SSLRoot, siteID) }
func SSLCertPath(siteID int64) string { return SSLDir(siteID) + "/fullchain.pem" }
func SSLKeyPath(siteID int64) string  { return SSLDir(siteID) + "/key.pem" }
func sslPendingKey(siteID int64) string {
	return SSLDir(siteID) + "/pending-key.pem"
}

var (
	wildcardRe  = regexp.MustCompile(`^\*\.`)
	acmeTokenRe = regexp.MustCompile(`^[A-Za-z0-9_-]{8,128}$`)
	acmeValueRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{8,300}$`)
)

// ValidCertName accepts a host name or a wildcard *.host name.
func ValidCertName(n string) bool {
	return ValidDomain(strings.TrimPrefix(n, "*.")) && strings.Count(n, "*") <= 1 && (!strings.Contains(n, "*") || wildcardRe.MatchString(n))
}

// CertInfo describes an installed certificate.
type CertInfo struct {
	Names     []string `json:"names"`
	Issuer    string   `json:"issuer"`
	NotBefore int64    `json:"not_before"`
	NotAfter  int64    `json:"not_after"`
	Serial    string   `json:"serial"`
}

func certInfo(c *x509.Certificate) *CertInfo {
	names := append([]string{}, c.DNSNames...)
	if len(names) == 0 && c.Subject.CommonName != "" {
		names = []string{c.Subject.CommonName}
	}
	issuer := c.Issuer.CommonName
	if len(c.Issuer.Organization) > 0 {
		issuer = strings.TrimSpace(c.Issuer.Organization[0] + " " + c.Issuer.CommonName)
	}
	return &CertInfo{Names: names, Issuer: issuer, NotBefore: c.NotBefore.Unix(), NotAfter: c.NotAfter.Unix(), Serial: c.SerialNumber.Text(16)}
}

// ---------------------------------------------------------------- CSR

type SSLCSRParams struct {
	SiteID int64    `json:"site_id"`
	Names  []string `json:"names"`
}

func handleSSLCSR(_ context.Context, params json.RawMessage) (any, error) {
	var p SSLCSRParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if p.SiteID <= 0 || len(p.Names) == 0 || len(p.Names) > 100 {
		return nil, errors.New("invalid certificate request")
	}
	for _, n := range p.Names {
		if !ValidCertName(n) {
			return nil, fmt.Errorf("invalid name %q", n)
		}
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject:  pkix.Name{CommonName: p.Names[0]},
		DNSNames: p.Names,
	}, key)
	if err != nil {
		return nil, err
	}
	kb, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	if err := writeSecret(sslPendingKey(p.SiteID), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb})); err != nil {
		return nil, err
	}
	return map[string]any{"csr": der}, nil
}

// ---------------------------------------------------------------- install

type SSLInstallParams struct {
	SiteID int64  `json:"site_id"`
	Cert   string `json:"cert"` // PEM chain, leaf first
	Key    string `json:"key"`  // PEM; empty: the key made by ssl.csr
	// Domain, when set, must be covered by the certificate (uploads: a
	// certificate for another name would only ever show browser errors).
	Domain string `json:"domain,omitempty"`
}

func handleSSLInstall(ctx context.Context, params json.RawMessage) (any, error) {
	var p SSLInstallParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if p.SiteID <= 0 || len(p.Cert) > 256<<10 || len(p.Key) > 64<<10 {
		return nil, errors.New("invalid certificate")
	}
	chain, err := parseChain([]byte(p.Cert))
	if err != nil {
		return nil, err
	}
	keyPEM := []byte(p.Key)
	pending := false
	if strings.TrimSpace(p.Key) == "" {
		if keyPEM, err = os.ReadFile(sslPendingKey(p.SiteID)); err != nil {
			return nil, errors.New("no pending key for this site: request the certificate again")
		}
		pending = true
	}
	key, err := parseKey(keyPEM)
	if err != nil {
		return nil, err
	}
	if !publicKeysEqual(chain[0].PublicKey, key.Public()) {
		return nil, errors.New("the private key does not match the certificate")
	}
	if time.Now().After(chain[0].NotAfter) {
		return nil, errors.New("the certificate has expired")
	}
	if p.Domain != "" {
		if !ValidDomain(p.Domain) {
			return nil, errors.New("invalid domain")
		}
		if err := chain[0].VerifyHostname(p.Domain); err != nil {
			return nil, fmt.Errorf("the certificate is not for %s (it covers: %s)", p.Domain, strings.Join(chain[0].DNSNames, ", "))
		}
	}

	var full bytes.Buffer
	for _, c := range chain {
		_ = pem.Encode(&full, &pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})
	}
	kb, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	configMu.Lock()
	defer configMu.Unlock()
	oldCert, _ := os.ReadFile(SSLCertPath(p.SiteID))
	oldKey, _ := os.ReadFile(SSLKeyPath(p.SiteID))
	// The pair changes together: a failure half way puts the old pair back
	// (or takes the half away), so nginx never finds a key without its
	// certificate.
	restore := func() {
		if oldKey != nil && oldCert != nil {
			_ = writeSecret(SSLKeyPath(p.SiteID), oldKey)
			_ = writeSecret(SSLCertPath(p.SiteID), oldCert)
		} else {
			_ = os.Remove(SSLKeyPath(p.SiteID))
			_ = os.Remove(SSLCertPath(p.SiteID))
		}
	}
	if err := writeSecret(SSLKeyPath(p.SiteID), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb})); err != nil {
		restore()
		return nil, err
	}
	if err := writeSecret(SSLCertPath(p.SiteID), full.Bytes()); err != nil {
		restore()
		return nil, err
	}
	if pending {
		_ = os.Remove(sslPendingKey(p.SiteID))
	}

	// A renewal of a live certificate: nginx must load the new files.
	if oldCert != nil && certInUse(p.SiteID) {
		if out, err := run(ctx, time.Minute, "nginx", "-t", "-q"); err != nil {
			restore()
			return nil, fmt.Errorf("nginx rejected the certificate: %s", strings.TrimSpace(string(out)))
		}
		if err := reloadServices(ctx, true, false, nil); err != nil {
			return nil, err
		}
	}
	return certInfo(chain[0]), nil
}

// certInUse reports whether some nginx site config points at the site's certificate.
func certInUse(siteID int64) bool {
	files, _ := filepath.Glob(nginxSites + "/*/*.conf")
	needle := []byte(SSLCertPath(siteID) + ";")
	for _, f := range files {
		if b, err := os.ReadFile(f); err == nil && bytes.Contains(b, needle) {
			return true
		}
	}
	return false
}

func parseChain(b []byte) ([]*x509.Certificate, error) {
	var out []*x509.Certificate
	for {
		var blk *pem.Block
		blk, b = pem.Decode(b)
		if blk == nil {
			break
		}
		if blk.Type != "CERTIFICATE" {
			continue
		}
		c, err := x509.ParseCertificate(blk.Bytes)
		if err != nil {
			return nil, fmt.Errorf("cannot read the certificate: %v", err)
		}
		out = append(out, c)
	}
	if len(out) == 0 {
		return nil, errors.New("no certificate found: paste it in PEM format (-----BEGIN CERTIFICATE-----)")
	}
	// Put the leaf first if it was pasted after the intermediates.
	for i, c := range out {
		if !c.IsCA && i > 0 {
			out[0], out[i] = out[i], out[0]
			break
		}
	}
	return out, nil
}

func parseKey(b []byte) (crypto.Signer, error) {
	blk, _ := pem.Decode(b)
	if blk == nil {
		return nil, errors.New("no private key found: paste it in PEM format (-----BEGIN PRIVATE KEY-----)")
	}
	if strings.Contains(blk.Type, "ENCRYPTED") {
		return nil, errors.New("the private key is password-protected: remove the password first")
	}
	if k, err := x509.ParsePKCS8PrivateKey(blk.Bytes); err == nil {
		if s, ok := k.(crypto.Signer); ok {
			return s, nil
		}
	}
	if k, err := x509.ParsePKCS1PrivateKey(blk.Bytes); err == nil {
		return k, nil
	}
	if k, err := x509.ParseECPrivateKey(blk.Bytes); err == nil {
		return k, nil
	}
	return nil, errors.New("unsupported private key format")
}

func publicKeysEqual(a, b crypto.PublicKey) bool {
	switch k := a.(type) {
	case *rsa.PublicKey:
		return k.Equal(b)
	case *ecdsa.PublicKey:
		return k.Equal(b)
	}
	if e, ok := a.(interface{ Equal(crypto.PublicKey) bool }); ok {
		return e.Equal(b)
	}
	return false
}

// writeSecret writes a root-only file atomically.
func writeSecret(path string, data []byte) error {
	if err := os.MkdirAll(SSLRoot, 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".sova-tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ---------------------------------------------------------------- remove

type SSLRemoveParams struct {
	SiteID int64 `json:"site_id"`
}

func handleSSLRemove(_ context.Context, params json.RawMessage) (any, error) {
	var p SSLRemoveParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if p.SiteID <= 0 {
		return nil, errors.New("invalid site")
	}
	configMu.Lock()
	defer configMu.Unlock()
	if certInUse(p.SiteID) {
		return nil, errors.New("the certificate is still in use: turn HTTPS off first")
	}
	return nil, os.RemoveAll(SSLDir(p.SiteID))
}

// ---------------------------------------------------------------- HTTP-01

type ACMEChallengeParams struct {
	Token string `json:"token"`
	Value string `json:"value"` // empty: remove
}

func handleACMEChallenge(_ context.Context, params json.RawMessage) (any, error) {
	var p ACMEChallengeParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if !acmeTokenRe.MatchString(p.Token) {
		return nil, errors.New("invalid token")
	}
	path := acmeRoot + "/.well-known/acme-challenge/" + p.Token
	if p.Value == "" {
		_ = os.Remove(path)
		return nil, nil
	}
	if !acmeValueRe.MatchString(p.Value) {
		return nil, errors.New("invalid challenge value")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, []byte(p.Value), 0o644); err != nil {
		return nil, err
	}
	// The agent runs with umask 027; nginx (www-data) must read the file.
	return nil, os.Chmod(path, 0o644)
}
