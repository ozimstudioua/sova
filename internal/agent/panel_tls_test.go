package agent

import (
	"crypto"
	"crypto/ed25519"
	"crypto/rsa"
	"testing"
)

func TestPanelTLSRefMatchesOnlyPanelSite(t *testing.T) {
	site := SiteSpec{
		ID: 7, Domain: "panel.example.com", User: "example_com_usr",
		Enabled: true, SSL: true, Mode: "panel",
	}
	ref := PanelTLSRef{SiteID: site.ID, Domain: site.Domain, Owner: site.User}
	conf, err := render("nginx-site.conf.tmpl", &site)
	if err != nil || !ref.matches(conf) {
		t.Fatalf("managed HTTPS panel site was rejected: %v", err)
	}
	for _, mode := range []string{"billing", "static"} {
		site.Mode = mode
		conf, err := render("nginx-site.conf.tmpl", &site)
		if err != nil || ref.matches(conf) {
			t.Fatalf("%s certificate accepted, render error: %v", mode, err)
		}
	}
	site.Mode, site.Enabled = "panel", false
	conf, err = render("nginx-site.conf.tmpl", &site)
	if err != nil || ref.matches(conf) {
		t.Fatalf("disabled panel site's certificate accepted, render error: %v", err)
	}
}

func TestPanelTLSSignOptions(t *testing.T) {
	p := PanelTLSSignRequest{Hash: crypto.SHA256, PSS: true, Digest: make([]byte, 32)}
	opts, err := p.signOptions(&rsa.PublicKey{})
	if err != nil || opts.(*rsa.PSSOptions).SaltLength != rsa.PSSSaltLengthEqualsHash {
		t.Fatalf("TLS RSA-PSS options: %v, %v", opts, err)
	}
	p.Digest = make([]byte, 31)
	if _, err := p.signOptions(&rsa.PublicKey{}); err == nil {
		t.Fatal("accepted a malformed digest")
	}
	p.Hash, p.PSS = 0, false
	if _, err := p.signOptions(ed25519.PublicKey{}); err == nil {
		t.Fatal("accepted an arbitrary Ed25519 signing message")
	}
}
