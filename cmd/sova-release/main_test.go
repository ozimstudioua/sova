package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"io"
	"testing"

	"filippo.io/age"
	"filippo.io/age/armor"
)

func TestOpenKey(t *testing.T) {
	seed := bytes.Repeat([]byte{7}, ed25519.SeedSize)
	rcp, err := age.NewScryptRecipient("right one")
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
	if k, err := openKey(buf.Bytes(), "right one"); err != nil || !bytes.Equal(k.Seed(), seed) {
		t.Fatal(err)
	}
	for _, p := range []string{"", "wrong one"} {
		if _, err := openKey(buf.Bytes(), p); !errors.Is(err, errPassphrase) {
			t.Fatal(p, err)
		}
	}
	// A damaged file must not ask for the passphrase for ever.
	if _, err := openKey([]byte("junk"), "right one"); err == nil || errors.Is(err, errPassphrase) {
		t.Fatal(err)
	}
}
