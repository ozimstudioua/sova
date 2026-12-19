package panel

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"time"

	"sova/internal/agent"
)

// The apps port uses the panel site's public certificate for its hostname.
// The private key remains in the agent, which handles TLS signatures.
type managedAppsSigner struct {
	ctx    context.Context
	client *agent.Client
	site   agent.PanelTLSRef
	public crypto.PublicKey
	keyID  [sha256.Size]byte
}

func (s managedAppsSigner) Public() crypto.PublicKey { return s.public }

// appsSignSlots bounds the signatures asked of the agent at once. Anybody
// may open a TLS connection to the apps port; a flood of handshakes must
// not keep the agent, which does the server's work as root, from the rest.
var appsSignSlots = make(chan struct{}, 16)

var errAppsSignBusy = errors.New("too many TLS handshakes at once")

func (s managedAppsSigner) Sign(_ io.Reader, digest []byte, opts crypto.SignerOpts) ([]byte, error) {
	select {
	case appsSignSlots <- struct{}{}:
		defer func() { <-appsSignSlots }()
	default:
		return nil, errAppsSignBusy
	}
	_, pss := opts.(*rsa.PSSOptions)
	request := agent.PanelTLSSignRequest{
		PanelTLSRef: s.site, PublicKey: s.keyID, Hash: opts.HashFunc(), PSS: pss, Digest: digest,
	}
	var signature []byte
	err := s.client.CallTimeout(s.ctx, 3*time.Second, "ssl.panel_sign", request, &signature)
	return signature, err
}

type appsTLSHost struct {
	agent.PanelTLSRef
	names []string
}

func (s *Server) appsTLSHosts(ctx context.Context) ([]appsTLSHost, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT s.id, s.domain, u.name, coalesce(
		(SELECT group_concat(a.name, ',') FROM site_aliases a WHERE a.site_id = s.id), '')
		FROM sites s JOIN sysusers u ON u.id = s.sysuser_id JOIN certificates c ON c.site_id = s.id
		WHERE s.mode = 'panel' AND s.enabled = 1 AND s.trashed = 0 AND c.not_after > unixepoch()`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var hosts []appsTLSHost
	for rows.Next() {
		var host appsTLSHost
		var aliases string
		if err := rows.Scan(&host.SiteID, &host.Domain, &host.Owner, &aliases); err != nil {
			return nil, err
		}
		host.names = append([]string{host.Domain, "www." + host.Domain}, strings.Split(aliases, ",")...)
		hosts = append(hosts, host)
	}
	return hosts, rows.Err()
}

func (s *Server) loadManagedAppsCert(ctx context.Context, site agent.PanelTLSRef) (*tls.Certificate, error) {
	var chain []byte
	if err := s.agent.CallTimeout(ctx, 3*time.Second, "ssl.panel_cert", site, &chain); err != nil {
		return nil, err
	}
	cert := &tls.Certificate{}
	for {
		block, rest := pem.Decode(chain)
		if block == nil {
			break
		}
		if block.Type == "CERTIFICATE" {
			cert.Certificate = append(cert.Certificate, block.Bytes)
		}
		chain = rest
	}
	if len(cert.Certificate) == 0 {
		return nil, errors.New("empty panel certificate chain")
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return nil, err
	}
	public, err := x509.MarshalPKIXPublicKey(leaf.PublicKey)
	if err != nil {
		return nil, err
	}
	cert.Leaf = leaf
	cert.PrivateKey = managedAppsSigner{
		ctx: ctx, client: s.agent, site: site, public: leaf.PublicKey,
		keyID: sha256.Sum256(public),
	}
	return cert, nil
}

func (s *Server) managedAppsCertificates(ctx context.Context) func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	var current atomic.Pointer[map[string]*tls.Certificate]
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			if hosts, err := s.appsTLSHosts(ctx); err == nil {
				certs := make(map[string]*tls.Certificate)
				for _, host := range hosts {
					if cert, err := s.loadManagedAppsCert(ctx, host.PanelTLSRef); err == nil {
						for _, name := range host.names {
							if name != "" && cert.Leaf.VerifyHostname(name) == nil {
								certs[name] = cert
							}
						}
					}
				}
				current.Store(&certs)
			}
			select {
			case <-ctx.Done():
				return
			case <-s.wakeTLS:
			case <-ticker.C:
			}
		}
	}()
	return func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		if certs := current.Load(); certs != nil {
			cert := (*certs)[strings.ToLower(strings.TrimSuffix(hello.ServerName, "."))]
			if cert != nil && time.Now().After(cert.Leaf.NotBefore) && time.Now().Before(cert.Leaf.NotAfter) {
				return cert, nil
			}
		}
		return nil, nil // the existing listener certificate handles IP access and other names
	}
}

func (s *Server) refreshAppsCertificates() {
	select {
	case s.wakeTLS <- struct{}{}:
	default:
	}
}
