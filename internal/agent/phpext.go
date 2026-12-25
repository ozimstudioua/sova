package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"sort"
	"strings"
)

// PHP extensions are the distribution's (or the extra repository's)
// php<version>-<name> packages.

// ValidPHPExt reports whether the name can be an extension of the lists.
func ValidPHPExt(name string) bool { return phpExtRe.MatchString(name) && !phpCorePkgs[name] }

var phpExtRe = regexp.MustCompile(`^[a-z0-9][a-z0-9+._-]{0,40}$`)

// Packages that are PHP itself, not extensions.
var phpCorePkgs = map[string]bool{"fpm": true, "cli": true, "common": true, "cgi": true, "dev": true, "phpdbg": true,
	"dbg": true, "embed": true}

// Extensions the panel's sites rely on: removing them is refused.
var PHPRequiredExt = map[string]bool{"fpm": true, "cli": true, "common": true, "opcache": true, "mysql": true}

type PHPExtension struct {
	Name      string `json:"name"`
	Installed bool   `json:"installed"`
	Required  bool   `json:"required"`
}

type PHPExtParams struct {
	Version string `json:"version"`
	Name    string `json:"name"`
	Remove  bool   `json:"remove"`
}

func handlePHPExtensions(ctx context.Context, params json.RawMessage) (any, error) {
	var p PHPExtParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if !phpVerRe.MatchString(p.Version) {
		return nil, errors.New("invalid PHP version")
	}
	prefix := "php" + p.Version + "-"
	out, _ := exec.CommandContext(ctx, "apt-cache", "pkgnames", prefix).Output()
	names := map[string]bool{}
	for _, n := range strings.Fields(string(out)) {
		if ext := strings.TrimPrefix(n, prefix); phpExtRe.MatchString(ext) && !phpCorePkgs[ext] {
			names[ext] = true
		}
	}
	inst := map[string]bool{}
	out, _ = exec.CommandContext(ctx, "dpkg-query", "-W", "-f=${Package} ${Status}\n", prefix+"*").Output()
	for _, l := range strings.Split(string(out), "\n") {
		if f := strings.Fields(l); len(f) >= 4 && strings.Join(f[1:], " ") == "install ok installed" {
			if ext := strings.TrimPrefix(f[0], prefix); !phpCorePkgs[ext] {
				inst[ext] = true
				names[ext] = true
			}
		}
	}
	list := []PHPExtension{}
	for n := range names {
		list = append(list, PHPExtension{Name: n, Installed: inst[n], Required: PHPRequiredExt[n]})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return list, nil
}

// handlePHPExt installs or removes one extension and restarts that PHP's FPM.
func handlePHPExt(ctx context.Context, params json.RawMessage) (any, error) {
	var p PHPExtParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if !phpVerRe.MatchString(p.Version) || !phpExtRe.MatchString(p.Name) || phpCorePkgs[p.Name] {
		return nil, errors.New("invalid extension")
	}
	pkg := "php" + p.Version + "-" + p.Name
	if !installed("php" + p.Version + "-fpm") {
		return nil, fmt.Errorf("PHP %s is not installed", p.Version)
	}
	configMu.Lock()
	defer configMu.Unlock()
	if p.Remove {
		if PHPRequiredExt[p.Name] {
			return nil, errors.New("the panel's sites need this extension")
		}
		if err := aptGet(ctx, "remove", pkg); err != nil {
			return nil, err
		}
	} else if err := installQuietly(ctx, []string{pkg}); err != nil {
		return nil, err
	}
	return nil, restartPHP(ctx, p.Version)
}
