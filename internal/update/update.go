// Package update finds and installs SOVA releases.
//
// Releases are GitHub releases of buildinfo.Repo, each tagged vX.Y.Z and
// carrying sova-X.Y.Z-linux-ARCH.tar.gz, SHA256SUMS, its signature
// SHA256SUMS.sig (see package release), install.sh and a file
// "latest" holding the version. The latest version is read from
// REPO/releases/latest/download/latest, which needs no GitHub API and is
// not rate limited.
package update

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"sova/internal/release"
)

var versionRe = regexp.MustCompile(`^[0-9]{1,4}\.[0-9]{1,4}\.[0-9]{1,4}$`)

// ValidVersion reports whether v looks like X.Y.Z.
func ValidVersion(v string) bool { return versionRe.MatchString(v) }

// Newer reports whether version a is newer than b. A b that is not X.Y.Z
// (a development build) is never updated automatically, but any release
// counts as newer than it for display.
func Newer(a, b string) bool {
	if !ValidVersion(a) {
		return false
	}
	if !ValidVersion(b) {
		return true
	}
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < 3; i++ {
		x, _ := strconv.Atoi(pa[i])
		y, _ := strconv.Atoi(pb[i])
		if x != y {
			return x > y
		}
	}
	return false
}

var httpc = &http.Client{Timeout: 10 * time.Minute}

func get(ctx context.Context, url string, w io.Writer, limit int64) error {
	return getWith(ctx, httpc, url, w, limit)
}

func getWith(ctx context.Context, c *http.Client, url string, w io.Writer, limit int64) error {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "sova-update")
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
	}
	n, err := io.Copy(w, io.LimitReader(resp.Body, limit+1))
	if err == nil && n > limit {
		err = fmt.Errorf("%s: larger than expected", url)
	}
	return err
}

// Latest returns the newest released version.
func Latest(ctx context.Context, repo string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var b strings.Builder
	if err := get(ctx, strings.TrimSuffix(repo, "/")+"/releases/latest/download/latest", &b, 64); err != nil {
		return "", err
	}
	v := strings.TrimSpace(b.String())
	if !ValidVersion(v) {
		return "", fmt.Errorf("the release server answered %q instead of a version", v)
	}
	return v, nil
}

// Install downloads release version, checks the signature of its
// SHA256SUMS and the archive against it, and runs
// its install.sh, which replaces the binary and restarts the services.
// It must run as root and outside the agent's and panel's units, since
// install.sh restarts both.
func Install(ctx context.Context, repo, version string, logf func(string, ...any)) error {
	if !ValidVersion(version) {
		return fmt.Errorf("bad version %q", version)
	}
	arch := runtime.GOARCH
	if arch != "amd64" && arch != "arm64" {
		return fmt.Errorf("unsupported architecture %s", arch)
	}
	base := strings.TrimSuffix(repo, "/") + "/releases/download/v" + version + "/"
	name := "sova-" + version + "-linux-" + arch

	tmp, err := os.MkdirTemp("", "sova-update-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	// Refuse before downloading anything big when this build can't verify.
	if len(release.Keys()) == 0 {
		return release.ErrNoKeys
	}
	logf("Downloading SOVA %s (%s)", version, arch)
	var sums, sig strings.Builder
	if err := get(ctx, base+"SHA256SUMS", &sums, 64<<10); err != nil {
		return err
	}
	// The checksums count only when signed with the project's key: a
	// release swapped on the server or a taken-over account cannot sign.
	if err := get(ctx, base+release.SigName, &sig, 4<<10); err != nil {
		return fmt.Errorf("%w (%v)", release.ErrBadSignature, err)
	}
	if err := release.Verify([]byte(sums.String()), []byte(sig.String())); err != nil {
		return err
	}
	logf("Signature OK")
	want := ""
	sc := bufio.NewScanner(strings.NewReader(sums.String()))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == name+".tar.gz" {
			want = f[0]
		}
	}
	if want == "" {
		return fmt.Errorf("SHA256SUMS has no entry for %s.tar.gz", name)
	}

	archive := filepath.Join(tmp, name+".tar.gz")
	f, err := os.Create(archive)
	if err != nil {
		return err
	}
	h := sha256.New()
	err = get(ctx, base+name+".tar.gz", io.MultiWriter(f, h), 512<<20)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return errors.New("checksum mismatch: the download is damaged or was tampered with")
	}
	logf("Checksum OK, unpacking")
	if err := untar(archive, tmp); err != nil {
		return err
	}
	logf("Running the installer")
	cmd := exec.CommandContext(ctx, filepath.Join(tmp, name, "install.sh"))
	cmd.Dir = filepath.Join(tmp, name)
	cmd.Env = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C.UTF-8", "HOME=/root", "DEBIAN_FRONTEND=noninteractive"}
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

// untar unpacks regular files and directories only, refusing paths that
// leave dst.
func untar(archive, dst string) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	// Bound the whole gzip stream (including tar metadata) as well as
	// logical file sizes, which can be larger for sparse tar members.
	const maxUnpacked = 1 << 30
	raw := &io.LimitedReader{R: gz, N: maxUnpacked + 1}
	tr := tar.NewReader(raw)
	remaining := int64(maxUnpacked)
	entries := 0
	for {
		hd, err := tr.Next()
		if raw.N == 0 {
			return errors.New("release archive too large")
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		entries++
		if entries > 4096 || hd.Size < 0 || hd.Size > remaining {
			return errors.New("release archive exceeds extraction limits")
		}
		remaining -= hd.Size
		clean := filepath.Clean(hd.Name)
		if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
			return fmt.Errorf("bad path in archive: %s", hd.Name)
		}
		p := filepath.Join(dst, clean)
		switch hd.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(p, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return err
			}
			out, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hd.Mode)&0o755)
			if err != nil {
				return err
			}
			_, err = io.Copy(out, tr)
			if cerr := out.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return err
			}
		}
	}
}
