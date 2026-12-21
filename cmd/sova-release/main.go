// sova-release keeps the release signing key and signs releases. It runs on
// the maintainer's computer only and is not part of the shipped binary.
//
//	go run ./cmd/sova-release keygen             make a key, add its public half to internal/release/keys.txt
//	go run ./cmd/sova-release sign SHA256SUMS    write SHA256SUMS.sig
//	go run ./cmd/sova-release verify SHA256SUMS  check SHA256SUMS.sig against keys.txt
//	go run ./cmd/sova-release forget             take the passphrase out of KDE's wallet
//
// The private key is stored encrypted with a passphrase (age, scrypt) in
// $SOVA_RELEASE_KEY or ~/.config/sova-release/release.key. Keep a copy of
// that file and the passphrase offline: without them no release can be
// published, and the servers accept nothing else. The passphrase is asked for
// once and then kept in KDE's wallet, where there is one (wallet.go).
package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"filippo.io/age"
	"filippo.io/age/armor"
	"golang.org/x/term"

	"sova/internal/release"
)

const keysTxt = "internal/release/keys.txt"

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "keygen":
		err = keygen()
	case "sign":
		if len(os.Args) != 3 {
			usage()
		}
		err = sign(os.Args[2])
	case "verify":
		if len(os.Args) != 3 {
			usage()
		}
		err = verify(os.Args[2])
	case "forget":
		if err = tellWallet(""); err == nil {
			fmt.Println("Forgotten: the next signing asks for the passphrase.")
		}
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: sova-release keygen | sign FILE | verify FILE | forget")
	os.Exit(2)
}

func keyPath() string {
	if p := os.Getenv("SOVA_RELEASE_KEY"); p != "" {
		return p
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "sova-release", "release.key")
}

// passphrase reads from the terminal; SOVA_RELEASE_PASSPHRASE is for
// scripts that have no terminal.
var passphrase = func(prompt string, confirm bool) (string, error) {
	if p := os.Getenv("SOVA_RELEASE_PASSPHRASE"); p != "" {
		return p, nil
	}
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return "", errors.New("no terminal for the passphrase (set SOVA_RELEASE_PASSPHRASE)")
	}
	defer tty.Close()
	read := func(p string) (string, error) {
		fmt.Fprint(tty, p)
		b, err := term.ReadPassword(int(tty.Fd()))
		fmt.Fprintln(tty)
		return string(b), err
	}
	p, err := read(prompt)
	if err != nil {
		return "", err
	}
	if confirm {
		if len(p) < 12 {
			return "", errors.New("use a passphrase of at least 12 characters")
		}
		again, err := read("Again: ")
		if err != nil {
			return "", err
		}
		if again != p {
			return "", errors.New("the passphrases differ")
		}
	}
	return p, nil
}

func keygen() error {
	path := keyPath()
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("%s exists: not overwriting a release key", path)
	}
	pass, err := passphrase("New passphrase for the release key: ", true)
	if err != nil {
		return err
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	rcp, err := age.NewScryptRecipient(pass)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	aw := armor.NewWriter(&buf)
	w, err := age.Encrypt(aw, rcp)
	if err != nil {
		return err
	}
	if _, err := io.WriteString(w, base64.StdEncoding.EncodeToString(priv.Seed())+"\n"); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	if err := aw.Close(); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	// Created only if absent (O_EXCL): a key made meanwhile by another run
	// is never overwritten.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if os.IsExist(err) {
			return fmt.Errorf("%s exists: not overwriting a release key", path)
		}
		return err
	}
	_, err = f.Write(buf.Bytes())
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(path)
		return err
	}
	line := release.PublicLine(pub)
	fmt.Println("Private key (encrypted):", path)
	fmt.Println("Public key:", line)
	added := false
	if f, err := os.OpenFile(keysTxt, os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
		_, werr := fmt.Fprintln(f, line)
		cerr := f.Close()
		added = werr == nil && cerr == nil
	}
	if added {
		fmt.Println("Added to", keysTxt, "- commit it before the next release.")
	} else {
		fmt.Println("Could not write", keysTxt+": add the public key there by hand.")
	}
	fmt.Println("Keep a copy of the key file and the passphrase offline.")
	return nil
}

var errPassphrase = errors.New("wrong passphrase")

// loadKey asks again after a mistyped passphrase: by then the release is
// built and tagged. Ctrl+C gives up.
func loadKey() (ed25519.PrivateKey, error) {
	data, err := os.ReadFile(keyPath())
	if err != nil {
		return nil, fmt.Errorf("no release key: %w", err)
	}
	given := os.Getenv("SOVA_RELEASE_PASSPHRASE") != ""
	if !given {
		if pass := askWallet(); pass != "" {
			key, err := openKey(data, pass)
			if !errors.Is(err, errPassphrase) {
				return key, err
			}
			fmt.Fprintln(os.Stderr, "The passphrase in the wallet does not fit this key.")
		}
	}
	for {
		pass, err := passphrase("Release key passphrase: ", false)
		if err != nil {
			return nil, err
		}
		key, err := openKey(data, pass)
		if err == nil && !given {
			if werr := tellWallet(pass); werr == nil {
				fmt.Fprintln(os.Stderr, "The passphrase is kept in KDE's wallet: it will not be asked for again.")
			} else {
				fmt.Fprintln(os.Stderr, "The passphrase is not kept (no KDE wallet): it will be asked for next time.")
			}
		}
		if !errors.Is(err, errPassphrase) || given {
			return key, err
		}
		fmt.Fprintln(os.Stderr, "Wrong passphrase, try again (Ctrl+C to stop).")
	}
}

func openKey(data []byte, pass string) (ed25519.PrivateKey, error) {
	if pass == "" {
		return nil, errPassphrase
	}
	id, err := age.NewScryptIdentity(pass)
	if err != nil {
		return nil, err
	}
	r, err := age.Decrypt(armor.NewReader(bytes.NewReader(data)), id)
	var wrong *age.NoIdentityMatchError
	if errors.As(err, &wrong) {
		return nil, errPassphrase
	}
	if err != nil {
		return nil, fmt.Errorf("damaged key file: %w", err)
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, errors.New("damaged key file")
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

func sign(file string) error {
	msg, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	key, err := loadKey()
	if err != nil {
		return err
	}
	pub := key.Public().(ed25519.PublicKey)
	trusted := false
	for _, k := range release.Keys() {
		if k.Equal(pub) {
			trusted = true
		}
	}
	if !trusted {
		return fmt.Errorf("this key (%s) is not in %s: servers would refuse the release", release.PublicLine(pub), keysTxt)
	}
	sig := release.Sign(key, msg)
	if err := release.Verify(msg, sig); err != nil {
		return err
	}
	out := filepath.Join(filepath.Dir(file), release.SigName)
	if err := os.WriteFile(out, sig, 0o644); err != nil {
		return err
	}
	fmt.Println("Signed:", out)
	return nil
}

func verify(file string) error {
	msg, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	sig, err := os.ReadFile(filepath.Join(filepath.Dir(file), release.SigName))
	if err != nil {
		return err
	}
	if err := release.Verify(msg, sig); err != nil {
		return err
	}
	fmt.Println("Signature OK")
	return nil
}
