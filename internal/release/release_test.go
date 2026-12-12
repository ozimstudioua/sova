package release

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"testing"
)

func TestSignVerify(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	other, _, _ := ed25519.GenerateKey(rand.Reader)
	keys := parseKeys("# comment\n\n" + PublicLine(other) + "\n" + PublicLine(pub) + "  maintainer\n")
	if len(keys) != 2 {
		t.Fatalf("keys: %d", len(keys))
	}
	msg := []byte("abc  sova-1.0.0-linux-amd64.tar.gz\n")
	sig := Sign(priv, msg)
	if err := verifyWith(keys, msg, sig); err != nil {
		t.Fatal(err)
	}
	if err := verifyWith(keys, append(msg, 'x'), sig); !errors.Is(err, ErrBadSignature) {
		t.Fatal("changed message accepted")
	}
	if err := verifyWith(keys[:1], msg, sig); !errors.Is(err, ErrBadSignature) {
		t.Fatal("untrusted key accepted")
	}
	if err := verifyWith(nil, msg, sig); !errors.Is(err, ErrNoKeys) {
		t.Fatal("no keys must refuse")
	}
	if err := verifyWith(keys, msg, []byte("garbage")); !errors.Is(err, ErrBadSignature) {
		t.Fatal("garbage accepted")
	}
}
