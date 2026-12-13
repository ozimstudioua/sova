package agent

import (
	"archive/zip"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// WordPress updates itself, its plugins, themes and translations, without the
// panel: hundreds of changed files that are no news. Trusting the folder would
// hide what an intruder leaves there, so each file is compared with what
// wordpress.org published for that version: the same file in the same place
// is WordPress's own, anything else stays a find.

const (
	wpAPI       = "https://api.wordpress.org"
	wpDownloads = "https://downloads.wordpress.org"
	wpLookups   = 60 // new requests to wordpress.org in one scan
	wpHashMax   = 20 << 20
)

var (
	wpVersionRe = regexp.MustCompile(`\$wp_version\s*=\s*'([0-9][0-9A-Za-z.\-]{0,30})'`)
	wpLocaleRe  = regexp.MustCompile(`\$wp_local_package\s*=\s*'([A-Za-z_]{2,20})'`)
	wpSlugRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,100}$`)
	wpPluginRe  = regexp.MustCompile(`(?mi)^[ \t/*#@]*Plugin Name:`)
	wpThemeRe   = regexp.MustCompile(`(?mi)^[ \t/*#@]*Theme Name:`)
	wpHeaderVer = regexp.MustCompile(`(?mi)^[ \t/*#@]*Version:[ \t]*([0-9A-Za-z][0-9A-Za-z.+_-]{0,30})[ \t]*\r?$`)
	wpMaintRe   = regexp.MustCompile(`^<\?php \$upgrading = \d+; \?>\s*$`)
	wpLangRe    = regexp.MustCompile(`^(?:(.+)-)?([a-z]{2,3}(?:_[A-Z]{2})?(?:_[a-z0-9]+)?)\.l10n\.php$`)
)

// digests of a published package: path in it -> hex MD5 or SHA-256 values.
type digests map[string][]string

type wpEntry struct {
	d     digests
	until time.Time
}

// wpCatalog remembers what wordpress.org answered.
type wpCatalog struct {
	mu    sync.Mutex
	known map[string]wpEntry
	fetch func(ctx context.Context, url string, max int64) (*os.File, error) // replaced in tests
}

var wpOfficial = &wpCatalog{fetch: wpFetch}

var errWPNone = errors.New("not published")

var wpHTTP = &http.Client{
	Timeout: 2 * time.Minute,
	CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if r.URL.Scheme != "https" || !strings.HasSuffix(r.URL.Hostname(), ".wordpress.org") || len(via) > 5 {
			return errors.New("redirected elsewhere")
		}
		return nil
	},
}

// wpFetch downloads to an unnamed temporary file.
func wpFetch(ctx context.Context, u string, max int64) (*os.File, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "sova-agent")
	resp, err := wpHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == 404 {
		return nil, errWPNone
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	f, err := os.CreateTemp("", ".sova-wp-")
	if err != nil {
		return nil, err
	}
	_ = os.Remove(f.Name())
	n, err := io.Copy(f, io.LimitReader(resp.Body, max+1))
	if err == nil && n > max {
		err = errors.New("too big")
	}
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func (c *wpCatalog) json(ctx context.Context, u string, v any) error {
	f, err := c.fetch(ctx, u, 16<<20)
	if err != nil {
		return err
	}
	defer f.Close()
	return json.NewDecoder(f).Decode(v)
}

// wpVerifier checks one owner's finds; budget bounds what it may ask for.
type wpVerifier struct {
	c      *wpCatalog
	ctx    context.Context
	root   string // the owner's data/
	budget int
	dirs   map[string]*wpDir // by path under root; nil: not a WordPress folder
	vers   map[string][]string
}

type wpDir struct {
	versions []string
	locale   string
}

// get returns a package's digests; load runs when they are not known yet.
func (v *wpVerifier) get(key string, load func() (digests, error)) digests {
	v.c.mu.Lock()
	e, ok := v.c.known[key]
	v.c.mu.Unlock()
	if ok && time.Now().Before(e.until) {
		return e.d
	}
	if v.budget <= 0 || v.ctx.Err() != nil {
		return nil
	}
	v.budget--
	d, err := load()
	keep := 6 * time.Hour
	switch {
	case errors.Is(err, errWPNone):
		keep = time.Hour
	case err != nil:
		if v.ctx.Err() != nil {
			return nil
		}
		keep = 5 * time.Minute
	}
	v.c.mu.Lock()
	defer v.c.mu.Unlock()
	if v.c.known == nil || len(v.c.known) > 400 {
		v.c.known = map[string]wpEntry{}
	}
	v.c.known[key] = wpEntry{d, time.Now().Add(keep)}
	return d
}

func (v *wpVerifier) core(version, locale string) digests {
	return v.get("core "+version+" "+locale, func() (digests, error) {
		var out struct {
			Checksums json.RawMessage `json:"checksums"` // false when there are none
		}
		if err := v.c.json(v.ctx, wpAPI+"/core/checksums/1.0/?version="+url.QueryEscape(version)+"&locale="+url.QueryEscape(locale), &out); err != nil {
			return nil, err
		}
		var m map[string]string
		if json.Unmarshal(out.Checksums, &m) != nil || len(m) == 0 {
			return nil, errWPNone
		}
		d := digests{}
		for p, h := range m {
			d[p] = []string{h}
		}
		return d, nil
	})
}

// oneOrMore is a hash, or several where a file was published more than once.
type oneOrMore []string

func (o *oneOrMore) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*o = []string{s}
		return nil
	}
	return json.Unmarshal(b, (*[]string)(o))
}

func (v *wpVerifier) plugin(slug, version string) digests {
	return v.get("plugin "+slug+" "+version, func() (digests, error) {
		var out struct {
			Files map[string]struct {
				SHA256 oneOrMore `json:"sha256"`
			} `json:"files"`
		}
		if err := v.c.json(v.ctx, wpDownloads+"/plugin-checksums/"+url.PathEscape(slug)+"/"+url.PathEscape(version)+".json", &out); err != nil {
			return nil, err
		}
		d := digests{}
		for p, f := range out.Files {
			d[p] = f.SHA256
		}
		return d, nil
	})
}

// unzip hashes what could run in a published archive.
func (v *wpVerifier) unzip(u string) (digests, error) {
	f, err := v.c.fetch(v.ctx, u, 120<<20)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	z, err := zip.NewReader(f, st.Size())
	if err != nil {
		return nil, err
	}
	d := digests{}
	left := int64(200 << 20)
	for _, x := range z.File {
		if _, runs := fileKind(path.Base(x.Name)); !runs || x.UncompressedSize64 > wpHashMax {
			continue
		}
		r, err := x.Open()
		if err != nil {
			return nil, err
		}
		h := sha256.New()
		n, err := io.Copy(h, io.LimitReader(r, wpHashMax+1))
		r.Close()
		if left -= n; err != nil || n > wpHashMax || left < 0 {
			return nil, errors.New("not a usable archive")
		}
		d[x.Name] = []string{hex.EncodeToString(h.Sum(nil))}
	}
	return d, nil
}

func (v *wpVerifier) theme(slug, version string) digests {
	return v.get("theme "+slug+" "+version, func() (digests, error) {
		all, err := v.unzip(wpDownloads + "/theme/" + url.PathEscape(slug+"."+version) + ".zip")
		if err != nil {
			return nil, err
		}
		d := digests{}
		for p, h := range all {
			if rest, ok := strings.CutPrefix(p, slug+"/"); ok {
				d[rest] = h
			}
		}
		return d, nil
	})
}

// translation: the language pack of the core (slug ""), a plugin or a theme.
func (v *wpVerifier) translation(kind, slug, version, lang string) digests {
	return v.get(strings.Join([]string{"lang", kind, slug, version, lang}, " "), func() (digests, error) {
		q := url.Values{}
		if slug != "" {
			q.Set("slug", slug)
		}
		if version != "" {
			q.Set("version", version)
		}
		var out struct {
			Translations []struct{ Language, Package string }
		}
		if err := v.c.json(v.ctx, wpAPI+"/translations/"+kind+"/1.0/?"+q.Encode(), &out); err != nil {
			return nil, err
		}
		for _, t := range out.Translations {
			if t.Language == lang && strings.HasPrefix(t.Package, wpDownloads+"/translation/") {
				return v.unzip(t.Package)
			}
		}
		return nil, errWPNone
	})
}

// openPlain opens a regular file reached without any symlink.
func openPlain(p string, flags uint64) *os.File {
	fd, err := unix.Openat2(unix.AT_FDCWD, p, &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_NONBLOCK | unix.O_CLOEXEC | unix.O_NOCTTY | flags,
		Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS,
	})
	if err != nil {
		return nil
	}
	return os.NewFile(uintptr(fd), p)
}

func (v *wpVerifier) names(rel string) []string {
	f := openPlain(v.root+"/"+rel, unix.O_DIRECTORY)
	if f == nil {
		return nil
	}
	defer f.Close()
	list, _ := f.Readdirnames(500)
	slices.Sort(list)
	return list
}

// dir describes the WordPress whose folder rel is, or returns nil.
func (v *wpVerifier) dir(rel string) *wpDir {
	if d, ok := v.dirs[rel]; ok {
		return d
	}
	var d *wpDir
	read := func(r string) {
		b, _ := sniff(v.root+"/"+r+"/wp-includes/version.php", 16<<10)
		m := wpVersionRe.FindSubmatch(b)
		if m == nil {
			return
		}
		if d == nil {
			d = &wpDir{locale: "en_US"}
			if l := wpLocaleRe.FindSubmatch(b); l != nil {
				d.locale = string(l[1])
			}
		}
		if s := string(m[1]); !slices.Contains(d.versions, s) {
			d.versions = append(d.versions, s)
		}
	}
	read(rel)
	if d != nil {
		// An update under way: the new version lies unpacked inside.
		for _, t := range v.names(rel + "/wp-content/upgrade") {
			read(rel + "/wp-content/upgrade/" + t + "/wordpress")
		}
	}
	v.dirs[rel] = d
	return d
}

// versions finds the versions of a plugin or theme in the folders given.
func (v *wpVerifier) versions(kind string, dirs ...string) []string {
	key := kind + " " + dirs[0]
	if l, ok := v.vers[key]; ok {
		return l
	}
	var out []string
	add := func(b []byte, is *regexp.Regexp) {
		if is.Match(b) {
			if m := wpHeaderVer.FindSubmatch(b); m != nil && !slices.Contains(out, string(m[1])) {
				out = append(out, string(m[1]))
			}
		}
	}
	for _, d := range dirs {
		if kind == "themes" {
			b, _ := sniff(v.root+"/"+d+"/style.css", 8<<10)
			add(b, wpThemeRe)
			continue
		}
		for _, n := range v.names(d) {
			if strings.HasSuffix(n, ".php") {
				b, _ := sniff(v.root+"/"+d+"/"+n, 8<<10)
				add(b, wpPluginRe)
			}
		}
	}
	v.vers[key] = out
	return out
}

func (d digests) has(p string, sums [2]string) bool {
	for _, h := range d[p] {
		if h = strings.ToLower(h); h == sums[0] || h == sums[1] {
			return true
		}
	}
	return false
}

// check names what a file is when wordpress.org published exactly it.
func (v *wpVerifier) check(rel string) string {
	segs := strings.Split(rel, "/")
	for i := len(segs) - 1; i > 0; i-- {
		home := strings.Join(segs[:i], "/")
		d := v.dir(home)
		if d == nil {
			continue
		}
		if name := v.checkIn(home, d, segs[i:], rel); name != "" {
			return name
		}
	}
	return ""
}

func (v *wpVerifier) checkIn(home string, d *wpDir, in []string, rel string) string {
	f := openPlain(v.root+"/"+rel, 0)
	if f == nil {
		return ""
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() || st.Size() > wpHashMax {
		return ""
	}
	m, s := md5.New(), sha256.New()
	head := &strings.Builder{}
	n, err := io.Copy(io.MultiWriter(m, s, headWriter{head}), io.LimitReader(f, wpHashMax+1))
	if err != nil || n > wpHashMax {
		return ""
	}
	sums := [2]string{hex.EncodeToString(m.Sum(nil)), hex.EncodeToString(s.Sum(nil))}

	sub := strings.Join(in, "/")
	if sub == ".maintenance" && wpMaintRe.MatchString(head.String()) {
		return "WordPress"
	}
	for _, ver := range d.versions {
		if v.core(ver, "en_US").has(sub, sums) || d.locale != "en_US" && v.core(ver, d.locale).has(sub, sums) {
			return "WordPress " + ver
		}
	}
	if in[0] != "wp-content" || len(in) < 3 {
		return ""
	}
	switch in[1] {
	case "languages":
		return v.checkLanguage(home, d, in[2:], sums)
	case "plugins", "themes":
		return v.checkAddon(home, in[1], in[2], in[3:], sums)
	case "upgrade-temp-backup": // the version an update replaces
		if len(in) > 4 && (in[2] == "plugins" || in[2] == "themes") {
			return v.checkAddon(home, in[2], in[3], in[4:], sums)
		}
	case "upgrade": // TMP/SLUG/…, being installed
		if len(in) > 4 {
			if name := v.checkAddon(home, "plugins", in[3], in[4:], sums); name != "" {
				return name
			}
			return v.checkAddon(home, "themes", in[3], in[4:], sums)
		}
	}
	return ""
}

func (v *wpVerifier) addonVersions(home, kind, slug string) []string {
	c := home + "/wp-content/"
	dirs := []string{c + kind + "/" + slug, c + "upgrade-temp-backup/" + kind + "/" + slug}
	for _, t := range v.names(c + "upgrade") {
		dirs = append(dirs, c+"upgrade/"+t+"/"+slug)
	}
	return v.versions(kind, dirs...)
}

func (v *wpVerifier) checkAddon(home, kind, slug string, rest []string, sums [2]string) string {
	if len(rest) == 0 || !wpSlugRe.MatchString(slug) {
		return ""
	}
	for _, ver := range v.addonVersions(home, kind, slug) {
		d := digests(nil)
		if kind == "plugins" {
			d = v.plugin(slug, ver)
		} else {
			d = v.theme(slug, ver)
		}
		if d.has(strings.Join(rest, "/"), sums) {
			return slug + " " + ver
		}
	}
	return ""
}

func (v *wpVerifier) checkLanguage(home string, d *wpDir, in []string, sums [2]string) string {
	m := wpLangRe.FindStringSubmatch(in[len(in)-1])
	if m == nil {
		return ""
	}
	name, slug, lang := m[0], m[1], m[2]
	if len(in) == 1 {
		for _, ver := range d.versions {
			if v.translation("core", "", ver, lang).has(name, sums) {
				return "WordPress " + ver
			}
		}
		return ""
	}
	if kind := in[0]; len(in) == 2 && (kind == "plugins" || kind == "themes") && wpSlugRe.MatchString(slug) {
		for _, ver := range append(v.addonVersions(home, kind, slug), "") {
			if v.translation(kind, slug, ver, lang).has(name, sums) {
				return slug
			}
		}
	}
	return ""
}

// headWriter keeps the first bytes.
type headWriter struct{ b *strings.Builder }

func (h headWriter) Write(p []byte) (int, error) {
	if left := 200 - h.b.Len(); left > 0 {
		h.b.Write(p[:min(left, len(p))])
	}
	return len(p), nil
}

// markOfficial names the finds that are published WordPress files, and drops
// what an update only unpacked for a moment and has already removed.
func (c *wpCatalog) markOfficial(ctx context.Context, root string, hits []FileHit) []FileHit {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	v := &wpVerifier{c: c, ctx: ctx, root: root, budget: wpLookups, dirs: map[string]*wpDir{}, vers: map[string][]string{}}
	out := hits[:0]
	for _, h := range hits {
		if strings.Contains(h.Path, "/wp-content/upgrade/") || strings.Contains(h.Path, "/wp-content/upgrade-temp-backup/") || strings.HasSuffix(h.Path, "/.maintenance") {
			if _, err := os.Lstat(root + "/" + h.Path); errors.Is(err, os.ErrNotExist) {
				continue
			}
		}
		h.Official = v.check(h.Path)
		out = append(out, h)
	}
	return out
}
