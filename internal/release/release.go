// Package release signs and verifies SOVA releases.
//
// A release's SHA256SUMS is signed with the project's Ed25519 key, which
// never leaves the maintainer's computer; the signature is published next
// to it as SHA256SUMS.sig (one line, base64 of the 64-byte signature).
// Updates and the installer accept a release only when the signature
// verifies against a key in keys.txt, compiled into the binary and written
// into install.sh. Several keys may be listed, so a new key can be rolled
// out by a release that is still signed with the old one.
package release

import (
	"crypto/ed25519"
	_ "embed"
	"encoding/base64"
	"errors"
	"strings"
)

//go:embed keys.txt
var keysFile string

// SigName is the signature file published next to SHA256SUMS.
const SigName = "SHA256SUMS.sig"

// ErrNoKeys means this build trusts no release key (a development build).
var ErrNoKeys = errors.New("this build has no release key: it cannot verify releases")

// ErrBadSignature means no trusted key made the signature.
var ErrBadSignature = errors.New("the release is not signed with the project's key: refusing to install it")

// Keys returns the trusted public keys.
func Keys() []ed25519.PublicKey { return parseKeys(keysFile) }

func parseKeys(s string) []ed25519.PublicKey {
	var out []ed25519.PublicKey
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		b, err := base64.StdEncoding.DecodeString(strings.Fields(line)[0])
		if err == nil && len(b) == ed25519.PublicKeySize {
			out = append(out, ed25519.PublicKey(b))
		}
	}
	return out
}

// Verify checks sig (the contents of SHA256SUMS.sig) over msg.
func Verify(msg, sig []byte) error {
	return verifyWith(Keys(), msg, sig)
}

func verifyWith(keys []ed25519.PublicKey, msg, sig []byte) error {
	if len(keys) == 0 {
		return ErrNoKeys
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sig)))
	if err != nil || len(raw) != ed25519.SignatureSize {
		return ErrBadSignature
	}
	for _, k := range keys {
		if ed25519.Verify(k, msg, raw) {
			return nil
		}
	}
	return ErrBadSignature
}

// Sign returns the contents of a .sig file for msg.
func Sign(key ed25519.PrivateKey, msg []byte) []byte {
	return []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(key, msg)) + "\n")
}

// PublicLine is how a public key is written in keys.txt.
func PublicLine(pub ed25519.PublicKey) string {
	return base64.StdEncoding.EncodeToString(pub)
}
