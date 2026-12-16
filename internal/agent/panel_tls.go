package agent

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"os"
)

// PanelTLSRef identifies a generated nginx site that serves the panel.
type PanelTLSRef struct {
	SiteID int64  `json:"site_id"`
	Domain string `json:"domain"`
	Owner  string `json:"owner"`
}

type PanelTLSSignRequest struct {
	PanelTLSRef
	PublicKey [sha256.Size]byte `json:"public_key"`
	Hash      crypto.Hash       `json:"hash"`
	PSS       bool              `json:"pss"`
	Digest    []byte            `json:"digest"`
}

func (p PanelTLSRef) valid() bool {
	return p.SiteID > 0 && ValidDomain(p.Domain) && ValidSysUser(p.Owner)
}

func (p PanelTLSRef) matches(config []byte) bool {
	header := fmt.Sprintf("# Managed by SOVA: site #%d %s. Edits here are overwritten.\n", p.SiteID, p.Domain)
	return bytes.HasPrefix(config, []byte(header)) &&
		bytes.Contains(config, []byte("\n        proxy_set_header X-Sova-Site panel;\n")) &&
		bytes.Contains(config, []byte("\n    ssl_certificate "+SSLCertPath(p.SiteID)+";\n")) &&
		bytes.Contains(config, []byte("\n    ssl_certificate_key "+SSLKeyPath(p.SiteID)+";\n"))
}

func (p PanelTLSRef) requirePanelSite() error {
	if !p.valid() {
		return errors.New("invalid panel TLS site")
	}
	config, err := os.ReadFile(nginxConf(&SiteSpec{ID: p.SiteID, Domain: p.Domain, User: p.Owner}))
	if err != nil || !p.matches(config) {
		return errors.New("certificate is not configured for a panel site")
	}
	return nil
}

func handlePanelTLSCert(_ context.Context, raw json.RawMessage) (any, error) {
	var p PanelTLSRef
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if err := p.requirePanelSite(); err != nil {
		return nil, err
	}
	return os.ReadFile(SSLCertPath(p.SiteID))
}

func handlePanelTLSSign(_ context.Context, raw json.RawMessage) (any, error) {
	var p PanelTLSSignRequest
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if err := p.requirePanelSite(); err != nil {
		return nil, err
	}
	keyPEM, err := os.ReadFile(SSLKeyPath(p.SiteID))
	if err != nil {
		return nil, err
	}
	key, err := parseKey(keyPEM)
	if err != nil {
		return nil, err
	}
	public, err := x509.MarshalPKIXPublicKey(key.Public())
	if err != nil || sha256.Sum256(public) != p.PublicKey {
		return nil, errors.New("panel TLS key changed")
	}
	opts, err := p.signOptions(key.Public())
	if err != nil {
		return nil, err
	}
	return key.Sign(rand.Reader, p.Digest, opts)
}

func (p PanelTLSSignRequest) signOptions(key crypto.PublicKey) (crypto.SignerOpts, error) {
	if _, ok := key.(ed25519.PublicKey); ok {
		// Ed25519 signs the raw TLS 1.3 server CertificateVerify input.
		prefix := append(bytes.Repeat([]byte{' '}, 64), "TLS 1.3, server CertificateVerify\x00"...)
		if p.Hash == 0 && !p.PSS && bytes.HasPrefix(p.Digest, prefix) &&
			(len(p.Digest) == len(prefix)+sha256.Size || len(p.Digest) == len(prefix)+crypto.SHA384.Size()) {
			return crypto.Hash(0), nil
		}
		return nil, errors.New("invalid Ed25519 TLS signature input")
	}
	switch p.Hash {
	case crypto.SHA256, crypto.SHA384, crypto.SHA512:
		if len(p.Digest) != p.Hash.Size() {
			return nil, errors.New("invalid TLS digest length")
		}
	default:
		return nil, errors.New("unsupported TLS signing hash")
	}
	if p.PSS {
		if _, ok := key.(*rsa.PublicKey); !ok {
			return nil, errors.New("RSA-PSS requires an RSA key")
		}
		return &rsa.PSSOptions{Hash: p.Hash, SaltLength: rsa.PSSSaltLengthEqualsHash}, nil
	}
	return p.Hash, nil
}
