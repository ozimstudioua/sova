package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"filippo.io/age"
	"filippo.io/age/armor"
)

func testKey(t *testing.T, seed []byte, pass string) []byte {
	t.Helper()
	rcp, err := age.NewScryptRecipient(pass)
	if err != nil {
		t.Fatal(err)
	}
	rcp.SetWorkFactor(10)
	var buf bytes.Buffer
	aw := armor.NewWriter(&buf)
	w, err := age.Encrypt(aw, rcp)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(w, base64.StdEncoding.EncodeToString(seed))
	_ = w.Close()
	_ = aw.Close()
	return buf.Bytes()
}

func TestOpenKey(t *testing.T) {
	seed := bytes.Repeat([]byte{7}, ed25519.SeedSize)
	data := testKey(t, seed, "right one")
	if k, err := openKey(data, "right one"); err != nil || !bytes.Equal(k.Seed(), seed) {
		t.Fatal(err)
	}
	for _, p := range []string{"", "wrong one"} {
		if _, err := openKey(data, p); !errors.Is(err, errPassphrase) {
			t.Fatal(p, err)
		}
	}
	// A damaged file must not ask for the passphrase for ever.
	if _, err := openKey([]byte("junk"), "right one"); err == nil || errors.Is(err, errPassphrase) {
		t.Fatal(err)
	}
}

// The passphrase is asked for once; a wrong one is never kept.
func TestWallet(t *testing.T) {
	path := filepath.Join(t.TempDir(), "release.key")
	if err := os.WriteFile(path, testKey(t, bytes.Repeat([]byte{7}, ed25519.SeedSize), "right one"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SOVA_RELEASE_KEY", path)
	t.Setenv("SOVA_RELEASE_PASSPHRASE", "")
	if _, err := walletRun("", "-r"); err == nil {
		t.Fatal("another key reached the wallet")
	}
	ask, tell, typed := askWallet, tellWallet, passphrase
	defer func() { askWallet, tellWallet, passphrase = ask, tell, typed }()
	for _, tc := range []struct {
		label, kept string
		typed       []string
		broken      bool
		want        string
	}{
		{"first time", "", []string{"right one"}, false, "right one"},
		{"kept", "right one", nil, false, "right one"},
		{"mistyped", "", []string{"wrong", "right one"}, false, "right one"},
		{"changed", "old one", []string{"right one"}, false, "right one"},
		{"no wallet", "", []string{"right one"}, true, ""},
	} {
		kept, left := tc.kept, tc.typed
		askWallet = func() string { return kept }
		tellWallet = func(p string) error {
			if tc.broken {
				return errors.New("no wallet")
			}
			kept = p
			return nil
		}
		passphrase = func(string, bool) (string, error) {
			if len(left) == 0 {
				return "", errors.New("asked once too often")
			}
			p := left[0]
			left = left[1:]
			return p, nil
		}
		if _, err := loadKey(); err != nil || kept != tc.want || len(left) > 0 {
			t.Errorf("%s: %v, kept %q, not asked %d", tc.label, err, kept, len(left))
		}
	}
}
