package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"strings"
	"sync"

	"filippo.io/age"
)

// Backups with a password are encrypted with age (scrypt passphrase,
// ChaCha20-Poly1305): an open format, so an archive can be opened without
// the panel too: age -d -o site.tar.gz site.tar.gz.age
const encSuffix = ".age"

// scryptWorkFactor 2^17 needs 128 MB of memory: strong enough, and safe on
// small servers (age's default 2^18 needs 256 MB).
const scryptWorkFactor = 17

// MinBackupPassword is the shortest password the panel accepts.
const MinBackupPassword = 8

var errWrongPassword = errors.New("wrong backup password")

// One scrypt at a time: each takes 128 MB, and small servers have little.
var scryptMu sync.Mutex

func scryptDone() {
	debug.FreeOSMemory() // give the 128 MB back now, not at the next GC
	scryptMu.Unlock()
}

// EncryptStream encrypts r into w with the password.
func EncryptStream(w io.Writer, r io.Reader, password string) error {
	rcp, err := age.NewScryptRecipient(password)
	if err != nil {
		return err
	}
	rcp.SetWorkFactor(scryptWorkFactor)
	scryptMu.Lock()
	enc, err := age.Encrypt(w, rcp) // derives the key now
	scryptDone()
	if err != nil {
		return err
	}
	if _, err := io.Copy(enc, r); err != nil {
		return err
	}
	return enc.Close()
}

// DecryptStream checks the password at once and returns the plain stream.
func DecryptStream(r io.Reader, password string) (io.Reader, error) {
	id, err := age.NewScryptIdentity(password)
	if err != nil {
		return nil, err
	}
	// An archive asking for more work than SOVA uses is not SOVA's, and
	// could ask for gigabytes of memory.
	id.SetMaxWorkFactor(scryptWorkFactor + 1)
	scryptMu.Lock()
	pr, err := age.Decrypt(r, id) // derives the key now
	scryptDone()
	if err != nil {
		var nm *age.NoIdentityMatchError
		if errors.As(err, &nm) {
			return nil, errWrongPassword
		}
		return nil, fmt.Errorf("not a SOVA encrypted archive: %w", err)
	}
	return pr, nil
}

type BackupEncryptParams struct {
	Run      string `json:"run"`
	File     string `json:"file"`
	Password string `json:"password"`
}

// handleBackupEncrypt replaces a fresh archive with its encrypted copy.
func handleBackupEncrypt(_ context.Context, params json.RawMessage) (any, error) {
	var p BackupEncryptParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if !ValidRun(p.Run) || !ValidBackupFile(p.File) || strings.HasSuffix(p.File, encSuffix) {
		return nil, errors.New("invalid backup file")
	}
	if len(p.Password) < MinBackupPassword {
		return nil, errors.New("the backup password is too short")
	}
	src := runDir(p.Run) + "/" + p.File
	dst := src + encSuffix
	// Whatever goes wrong, the plain archive does not stay behind.
	in, err := os.Open(src)
	if err != nil {
		_ = os.Remove(src)
		return nil, err
	}
	defer in.Close()
	out, err := os.OpenFile(dst+".part", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		_ = os.Remove(src)
		return nil, err
	}
	bw := bufio.NewWriterSize(out, 1<<20)
	err = EncryptStream(bw, bufio.NewReaderSize(in, 1<<20), p.Password)
	if err == nil {
		err = bw.Flush()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(dst+".part", dst)
	}
	if err != nil {
		// Never leave the plain archive to be uploaded by mistake.
		_ = os.Remove(dst + ".part")
		_ = os.Remove(src)
		return nil, fmt.Errorf("encrypt %s: %w", p.File, err)
	}
	_ = os.Remove(src)
	return finishItem(dst)
}

// openBackup makes the archive available as a plain local file: fetched from
// storage when needed and decrypted when it is encrypted. done removes what
// was made for the occasion.
func openBackup(ctx context.Context, p BackupFileParams) (path string, done func(), err error) {
	if p.Repo != "" {
		return incArchive(ctx, p)
	}
	path, fetched, err := fetch(ctx, p)
	if err != nil {
		return "", nil, err
	}
	defer func() {
		if err != nil {
			fetched()
		}
	}()
	if p.SHA256 != "" {
		sum, err := fileSHA256(path)
		if err != nil {
			return "", nil, err
		}
		if sum != p.SHA256 {
			return "", nil, errors.New("the archive was changed after it was made: not restored")
		}
	}
	if !strings.HasSuffix(path, encSuffix) {
		return path, fetched, nil
	}
	in, err := os.Open(path)
	if err != nil {
		return "", nil, err
	}
	defer in.Close()
	pr, err := DecryptStream(bufio.NewReaderSize(in, 1<<20), p.Password)
	if err != nil {
		return "", nil, err
	}
	dir, err := fetchDir()
	if err != nil {
		return "", nil, err
	}
	done = func() {
		_ = os.RemoveAll(dir)
		fetched()
	}
	plain := dir + "/" + plainName(p.File)
	out, err := os.OpenFile(plain, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err == nil {
		bw := bufio.NewWriterSize(out, 1<<20)
		if _, err = io.Copy(bw, pr); err == nil {
			err = bw.Flush()
		}
		if cerr := out.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, fmt.Errorf("decrypt %s: %w", p.File, err)
	}
	return plain, done, nil
}

// plainName is the archive's name without the encryption suffix.
func plainName(f string) string { return strings.TrimSuffix(f, encSuffix) }
