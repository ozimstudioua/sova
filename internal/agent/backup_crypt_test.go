package agent

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"testing"
)

func TestBackupEncryption(t *testing.T) {
	data := make([]byte, 3<<20)
	rand.Read(data)
	var enc bytes.Buffer
	if err := EncryptStream(&enc, bytes.NewReader(data), "correct horse"); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(enc.Bytes(), data[:64]) {
		t.Fatal("plain data in the output")
	}
	if _, err := DecryptStream(bytes.NewReader(enc.Bytes()), "wrong password"); !errors.Is(err, errWrongPassword) {
		t.Fatalf("wrong password: %v", err)
	}
	r, err := DecryptStream(bytes.NewReader(enc.Bytes()), "correct horse")
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(r)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("round trip: %v", err)
	}
	// A damaged archive must not decrypt silently.
	bad := append([]byte{}, enc.Bytes()...)
	bad[len(bad)-100] ^= 1
	r, err = DecryptStream(bytes.NewReader(bad), "correct horse")
	if err == nil {
		_, err = io.ReadAll(r)
	}
	if err == nil {
		t.Fatal("damaged archive accepted")
	}
	if !ValidBackupFile("site-example.com.tar.gz.age") || !ValidBackupFile("pgsql-db.dump.age") || ValidBackupFile("site-x.tar.gz.age.age") {
		t.Fatal("file names")
	}
}
