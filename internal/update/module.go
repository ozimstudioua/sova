package update

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"sova/internal/release"
)

// Panel modules: additions sold on the product site. A module's package is
// signed with the same offline key as SOVA's releases, so the site that hands
// it out (or whoever takes that site over) cannot put other code into it.

// ModulesURL is where modules are bought and taken from; SOVA_MODULES_URL
// (root's /etc/sova/sova.env) replaces it in tests.
func ModulesURL() string {
	if u := os.Getenv("SOVA_MODULES_URL"); u != "" {
		return strings.TrimSuffix(u, "/")
	}
	return "https://sovacp.pp.ua"
}

var moduleNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{1,30}$`)

// ValidModule reports whether name can be a module's.
func ValidModule(name string) bool { return moduleNameRe.MatchString(name) }

// ModuleHTTP asks over IPv4 where there is one: a module is bought for the
// server's address, which must not change between IPv4 and IPv6.
var ModuleHTTP = &http.Client{Timeout: 10 * time.Minute, Transport: &http.Transport{
	Proxy:               http.ProxyFromEnvironment,
	TLSHandshakeTimeout: 10 * time.Second,
	DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		d := net.Dialer{Timeout: 10 * time.Second}
		if c, err := d.DialContext(ctx, "tcp4", addr); err == nil {
			return c, nil
		}
		return d.DialContext(ctx, network, addr)
	},
}}

// FetchModule downloads a module's package, checks its signature and unpacks
// it into dir. The package holds one folder, the module's name.
func FetchModule(ctx context.Context, panel, name, version, dir string) error {
	if !ValidModule(name) || !ValidVersion(version) {
		return errors.New("bad module name or version")
	}
	if len(release.Keys()) == 0 {
		return release.ErrNoKeys
	}
	file := func(what string, w io.Writer, limit int64) error {
		q := url.Values{"panel": {panel}, "name": {name}, "version": {version}, "file": {what}}
		return getWith(ctx, ModuleHTTP, ModulesURL()+"/api/module?"+q.Encode(), w, limit)
	}
	var sums, sig strings.Builder
	if err := file("sums", &sums, 64<<10); err != nil {
		return err
	}
	if err := file("sig", &sig, 4<<10); err != nil {
		return err
	}
	if err := release.Verify([]byte(sums.String()), []byte(sig.String())); err != nil {
		return err
	}
	// The name in the signed list says what the package is: another module
	// or another version cannot stand in for it.
	want, pkg := "", "sova-module-"+name+"-"+version+"-linux-"+runtime.GOARCH+".tar.gz"
	for sc := bufio.NewScanner(strings.NewReader(sums.String())); sc.Scan(); {
		if f := strings.Fields(sc.Text()); len(f) == 2 && strings.TrimPrefix(f[1], "*") == pkg {
			want = f[0]
		}
	}
	if want == "" {
		return fmt.Errorf("the signed list has no %s", pkg)
	}
	archive := filepath.Join(dir, "package.tar.gz")
	f, err := os.OpenFile(archive, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	h := sha256.New()
	err = file(runtime.GOARCH, io.MultiWriter(f, h), 256<<20)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	defer os.Remove(archive)
	if hex.EncodeToString(h.Sum(nil)) != want {
		return errors.New("checksum mismatch: the download is damaged or was tampered with")
	}
	return untar(archive, dir)
}
