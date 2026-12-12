package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// DNSSEC: BIND signs zones itself (dnssec-policy default: one ECDSA P-256
// key, no scheduled rollovers). The owner gives the registrar a DS record.

// zoneKeyFiles lists the key files BIND made for a zone.
func zoneKeyFiles(zone string) []string {
	if !ValidZoneName(zone) {
		return nil
	}
	files, _ := filepath.Glob(keysDir + "/K" + zone + ".+*")
	return files
}

// DNSSECKey is a signing key the parent zone should point at.
type DNSSECKey struct {
	Tag       int    `json:"tag"`
	Algorithm int    `json:"algorithm"`
	Flags     int    `json:"flags"`
	PublicKey string `json:"public_key"`
	DS        string `json:"ds"` // "tag alg 2 digest"
}

type DNSSECStatus struct {
	Signed bool        `json:"signed"`
	Keys   []DNSSECKey `json:"keys"`
}

func handleDNSSECStatus(ctx context.Context, params json.RawMessage) (any, error) {
	var p DNSRemoveParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if !ValidZoneName(p.Name) {
		return nil, errors.New("invalid zone name")
	}
	st := DNSSECStatus{Keys: []DNSSECKey{}}
	for _, f := range zoneKeyFiles(p.Name) {
		if !strings.HasSuffix(f, ".key") {
			continue
		}
		k, ok := readDNSKEY(f)
		if !ok || k.Flags != 257 {
			continue // zone-signing keys do not go to the parent
		}
		if out, err := run(ctx, 20*time.Second, "dnssec-dsfromkey", "-2", f); err == nil {
			// "zone. IN DS 12345 13 2 ABCD…"
			if fl := strings.Fields(string(out)); len(fl) >= 7 && fl[2] == "DS" {
				k.DS = strings.Join(fl[3:], " ")
			}
		}
		st.Keys = append(st.Keys, k)
	}
	out, err := run(ctx, 15*time.Second, "dig", "+dnssec", "+norecurse", "+time=3", "@127.0.0.1", p.Name, "SOA")
	st.Signed = err == nil && strings.Contains(string(out), "RRSIG")
	return st, nil
}

// readDNSKEY parses "zone. 3600 IN DNSKEY 257 3 13 base64…" from a .key file.
func readDNSKEY(path string) (DNSSECKey, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return DNSSECKey{}, false
	}
	var k DNSSECKey
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, ";") {
			continue
		}
		f := strings.Fields(l)
		for i, w := range f {
			if w == "DNSKEY" && len(f) >= i+5 {
				k.Flags, _ = strconv.Atoi(f[i+1])
				k.Algorithm, _ = strconv.Atoi(f[i+3])
				k.PublicKey = strings.Join(f[i+4:], "")
			}
		}
	}
	if m := keyNameRe.FindStringSubmatch(filepath.Base(path)); m != nil {
		k.Tag, _ = strconv.Atoi(m[3])
	}
	return k, k.PublicKey != ""
}

var keyNameRe = regexp.MustCompile(`^K(.+)\.\+(\d{3})\+(\d{5})\.(key|private|state)$`)

// ExportZoneKeys reads a zone's key files for a server move.
func ExportZoneKeys(zone string) map[string]string {
	out := map[string]string{}
	for _, f := range zoneKeyFiles(zone) {
		if b, err := os.ReadFile(f); err == nil && keyNameRe.MatchString(filepath.Base(f)) {
			out[filepath.Base(f)] = string(b)
		}
	}
	return out
}

type DNSSECImportParams struct {
	Zone  string            `json:"zone"`
	Files map[string]string `json:"files"`
}

// handleDNSSECImport puts the old server's keys in place before the zone is
// signed here, so the DS record at the registrar stays valid.
func handleDNSSECImport(_ context.Context, params json.RawMessage) (any, error) {
	var p DNSSECImportParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if !ValidZoneName(p.Zone) || len(p.Files) == 0 || len(p.Files) > 30 {
		return nil, errors.New("invalid key set")
	}
	for name, data := range p.Files {
		m := keyNameRe.FindStringSubmatch(name)
		if m == nil || m[1] != p.Zone || len(data) > 64<<10 {
			return nil, errors.New("invalid key file name")
		}
	}
	if err := signedDirs(); err != nil {
		return nil, err
	}
	uid, gid, _ := lookupIDs("bind")
	for name, data := range p.Files {
		path := keysDir + "/" + name
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			return nil, err
		}
		_ = os.Chmod(path, 0o600)
		_ = os.Chown(path, uid, gid)
	}
	return nil, nil
}
