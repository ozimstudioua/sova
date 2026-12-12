package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// DNS zones are served by BIND 9. The panel's database is
// the source of truth; the agent writes each zone file whole from a spec.
const (
	bindDir      = "/etc/bind/sova"
	bindZonesDir = bindDir + "/zones"
	bindZonesCnf = bindDir + "/zones.conf"
	bindUnit     = "named"
	// Signed zones live where BIND may write: it keeps the signed copy,
	// journals and keys next to them.
	signedDir = "/var/lib/bind/sova"
	keysDir   = signedDir + "/keys"
	// dnssec-policy default sets max-zone-ttl to one day.
	dnssecMaxTTL = 86400
)

var (
	dnsLabelRe = regexp.MustCompile(`^[a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?$`)
	hostRe     = regexp.MustCompile(`^(?:[a-z0-9_](?:[a-z0-9_-]{0,61}[a-z0-9])?\.)*[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	caaValueRe = regexp.MustCompile(`^[\x21\x23-\x5b\x5d-\x7e]{1,255}$`) // printable, no quotes or backslashes
)

// DNSRecord is one resource record. Name is relative to the zone: "@" is
// the apex, "*" or "*.sub" are wildcards.
type DNSRecord struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	TTL      int    `json:"ttl"`
	Priority int    `json:"priority"` // MX, SRV
	Weight   int    `json:"weight"`   // SRV
	Port     int    `json:"port"`     // SRV
	Value    string `json:"value"`    // address, target host, text; CAA: "issue letsencrypt.org"
}

// DNSZoneSpec is the complete desired state of one zone.
type DNSZoneSpec struct {
	Name        string      `json:"name"`
	Serial      uint32      `json:"serial"`
	Hostmaster  string      `json:"hostmaster"` // host name form: hostmaster.example.com
	Records     []DNSRecord `json:"records"`
	Secondaries []string    `json:"secondaries"` // IPs allowed to transfer the zone and notified on change
	DNSSEC      string      `json:"dnssec"`      // "" | on | insecure (signatures being withdrawn)
}

// ValidZoneName accepts a lowercase ASCII domain (one label TLDs excluded).
func ValidZoneName(z string) bool { return ValidDomain(z) }

func validRecordName(n string) bool {
	if n == "@" {
		return true
	}
	if len(n) > 200 {
		return false
	}
	labels := strings.Split(n, ".")
	for i, l := range labels {
		if l == "*" && i == 0 {
			continue
		}
		if !dnsLabelRe.MatchString(l) {
			return false
		}
	}
	return true
}

// ValidHostTarget accepts a host name used as CNAME/MX/NS/SRV target, or "@".
func ValidHostTarget(h string) bool {
	h = strings.TrimSuffix(h, ".")
	return h == "@" || (len(h) <= 253 && hostRe.MatchString(h))
}

// Validate checks one record; zone is the zone it belongs to.
func (r *DNSRecord) Validate() error {
	if !validRecordName(r.Name) {
		return fmt.Errorf("invalid record name %q", r.Name)
	}
	if r.TTL < 60 || r.TTL > 604800 {
		return fmt.Errorf("%s: TTL must be 60…604800", r.Name)
	}
	v := r.Value
	switch r.Type {
	case "A":
		ip := net.ParseIP(v)
		if ip == nil || ip.To4() == nil || strings.Contains(v, ":") {
			return fmt.Errorf("%s: invalid IPv4 address", r.Name)
		}
	case "AAAA":
		ip := net.ParseIP(v)
		if ip == nil || !strings.Contains(v, ":") {
			return fmt.Errorf("%s: invalid IPv6 address", r.Name)
		}
	case "CNAME", "NS":
		if !ValidHostTarget(v) {
			return fmt.Errorf("%s: invalid host name %q", r.Name, v)
		}
		if r.Type == "CNAME" && r.Name == "@" {
			return errors.New("CNAME is not allowed at the zone apex")
		}
	case "MX":
		if !ValidHostTarget(v) || r.Priority < 0 || r.Priority > 65535 {
			return fmt.Errorf("%s: invalid MX record", r.Name)
		}
	case "SRV":
		if !ValidHostTarget(v) && v != "." {
			return fmt.Errorf("%s: invalid SRV target", r.Name)
		}
		if r.Priority < 0 || r.Priority > 65535 || r.Weight < 0 || r.Weight > 65535 || r.Port < 0 || r.Port > 65535 {
			return fmt.Errorf("%s: invalid SRV numbers", r.Name)
		}
	case "TXT":
		if len(v) == 0 || len(v) > 4000 {
			return fmt.Errorf("%s: TXT must be 1…4000 characters", r.Name)
		}
		for _, c := range v {
			if c < 0x20 || c > 0x7e {
				return fmt.Errorf("%s: TXT may contain printable ASCII only", r.Name)
			}
		}
	case "CAA":
		f := strings.Fields(v)
		if len(f) != 2 || (f[0] != "issue" && f[0] != "issuewild" && f[0] != "iodef") || !caaValueRe.MatchString(f[1]) {
			return fmt.Errorf("%s: CAA must look like \"issue letsencrypt.org\"", r.Name)
		}
		if r.Priority != 0 && r.Priority != 128 {
			return fmt.Errorf("%s: CAA flag must be 0 or 128", r.Name)
		}
	default:
		return fmt.Errorf("unsupported record type %q", r.Type)
	}
	return nil
}

func (z *DNSZoneSpec) Validate() error {
	if !ValidZoneName(z.Name) {
		return errors.New("invalid zone name")
	}
	if z.Serial == 0 {
		return errors.New("invalid serial")
	}
	if !ValidHostTarget(z.Hostmaster) || z.Hostmaster == "@" {
		return errors.New("invalid hostmaster")
	}
	if z.DNSSEC != "" && z.DNSSEC != "on" && z.DNSSEC != "insecure" {
		return errors.New("invalid DNSSEC mode")
	}
	if len(z.Records) > 5000 {
		return errors.New("too many records")
	}
	ns := 0
	cname := map[string]bool{}
	other := map[string]bool{}
	for i := range z.Records {
		r := &z.Records[i]
		if err := r.Validate(); err != nil {
			return err
		}
		if r.Type == "NS" && r.Name == "@" {
			ns++
		}
		if r.Type == "CNAME" {
			if cname[r.Name] || other[r.Name] {
				return fmt.Errorf("%s: a CNAME cannot share its name with other records", r.Name)
			}
			cname[r.Name] = true
		} else {
			if cname[r.Name] {
				return fmt.Errorf("%s: a CNAME cannot share its name with other records", r.Name)
			}
			other[r.Name] = true
		}
	}
	if ns == 0 {
		return errors.New("the zone needs at least one NS record at @")
	}
	for _, ip := range z.Secondaries {
		if net.ParseIP(ip) == nil {
			return fmt.Errorf("invalid secondary server %q", ip)
		}
	}
	return nil
}

// fqdn turns a target into an absolute name inside or outside the zone.
func fqdn(h, zone string) string {
	h = strings.TrimSuffix(h, ".")
	if h == "@" {
		return zone + "."
	}
	return h + "."
}

func txtChunks(v string) string {
	var parts []string
	for len(v) > 0 {
		n := min(255, len(v))
		chunk := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(v[:n])
		parts = append(parts, `"`+chunk+`"`)
		v = v[n:]
	}
	return strings.Join(parts, " ")
}

// RenderZone produces the zone file.
func RenderZone(z *DNSZoneSpec) []byte {
	var b bytes.Buffer
	primary := ""
	recs := append([]DNSRecord{}, z.Records...)
	sort.SliceStable(recs, func(i, j int) bool {
		if recs[i].Name != recs[j].Name {
			if recs[i].Name == "@" {
				return true
			}
			if recs[j].Name == "@" {
				return false
			}
			return recs[i].Name < recs[j].Name
		}
		return recs[i].Type < recs[j].Type
	})
	for _, r := range recs {
		if r.Type == "NS" && r.Name == "@" {
			primary = fqdn(r.Value, z.Name)
			break
		}
	}
	fmt.Fprintf(&b, "; Managed by SOVA: zone %s. Edits here are overwritten.\n", z.Name)
	fmt.Fprintf(&b, "$ORIGIN %s.\n$TTL 3600\n", z.Name)
	fmt.Fprintf(&b, "@\tIN\tSOA\t%s %s (\n\t\t%d ; serial\n\t\t3600 ; refresh\n\t\t900 ; retry\n\t\t1209600 ; expire\n\t\t300 ) ; negative TTL\n",
		primary, fqdn(z.Hostmaster, z.Name), z.Serial)
	for _, r := range recs {
		var data string
		switch r.Type {
		case "A", "AAAA":
			data = r.Value
		case "CNAME", "NS":
			data = fqdn(r.Value, z.Name)
		case "MX":
			data = fmt.Sprintf("%d %s", r.Priority, fqdn(r.Value, z.Name))
		case "SRV":
			target := "."
			if r.Value != "." {
				target = fqdn(r.Value, z.Name)
			}
			data = fmt.Sprintf("%d %d %d %s", r.Priority, r.Weight, r.Port, target)
		case "TXT":
			data = txtChunks(r.Value)
		case "CAA":
			f := strings.Fields(r.Value)
			data = fmt.Sprintf(`%d %s "%s"`, r.Priority, f[0], f[1])
		}
		ttl := r.TTL
		if z.DNSSEC != "" {
			ttl = min(ttl, dnssecMaxTTL) // the signing policy refuses longer TTLs
		}
		fmt.Fprintf(&b, "%s\t%d\tIN\t%s\t%s\n", r.Name, ttl, r.Type, data)
	}
	return b.Bytes()
}

func zoneFile(name string) string { return bindZonesDir + "/" + name + ".db" }

func signedZoneFile(name string) string { return signedDir + "/" + name + ".db" }

// specFile is where the zone's data goes for its DNSSEC mode.
func specFile(z *DNSZoneSpec) string {
	if z.DNSSEC != "" {
		return signedZoneFile(z.Name)
	}
	return zoneFile(z.Name)
}

// signedDirs makes the folders BIND writes signed zones and keys into.
func signedDirs() error {
	uid, gid, err := lookupIDs("bind")
	if err != nil {
		return errors.New("BIND user not found")
	}
	if err := os.MkdirAll(keysDir, 0o750); err != nil {
		return err
	}
	_ = os.Chown(signedDir, 0, gid)
	_ = os.Chmod(signedDir, 0o775)
	_ = os.Chown(keysDir, uid, gid)
	_ = os.Chmod(keysDir, 0o750)
	return nil
}

// removeSignedFiles drops what BIND wrote for a signed zone (keys excepted).
func removeSignedFiles(name string) {
	for _, suf := range []string{".signed", ".signed.jnl", ".jnl", ".jbk"} {
		_ = os.Remove(signedZoneFile(name) + suf)
	}
}
func zoneConf(name string) string { return bindZonesDir + "/" + name + ".conf" }

func renderZoneConf(z *DNSZoneSpec) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "zone \"%s\" {\n    type primary;\n    file \"%s\";\n", z.Name, specFile(z))
	switch z.DNSSEC {
	case "on":
		fmt.Fprintf(&b, "    dnssec-policy default;\n    inline-signing yes;\n    key-directory \"%s\";\n", keysDir)
	case "insecure":
		fmt.Fprintf(&b, "    dnssec-policy insecure;\n    inline-signing yes;\n    key-directory \"%s\";\n", keysDir)
	}
	if len(z.Secondaries) > 0 {
		ips := strings.Join(z.Secondaries, "; ") + ";"
		fmt.Fprintf(&b, "    allow-transfer { %s };\n    also-notify { %s };\n    notify explicit;\n", ips, ips)
	} else {
		b.WriteString("    allow-transfer { none; };\n    notify no;\n")
	}
	b.WriteString("};\n")
	return b.Bytes()
}

// writeZonesIndex lists every zone stanza file in zones.conf (BIND has no include globs).
func writeZonesIndex(cs *changeSet) (bool, error) {
	files, _ := filepath.Glob(bindZonesDir + "/*.conf")
	sort.Strings(files)
	var b bytes.Buffer
	b.WriteString("# Managed by SOVA\n")
	for _, f := range files {
		fmt.Fprintf(&b, "include \"%s\";\n", f)
	}
	return cs.write(bindZonesCnf, b.Bytes())
}

func bindInstalled() bool {
	_, err := os.Stat("/usr/sbin/named")
	return err == nil
}

func handleDNSApply(ctx context.Context, params json.RawMessage) (any, error) {
	var z DNSZoneSpec
	if err := decode(params, &z); err != nil {
		return nil, err
	}
	if err := z.Validate(); err != nil {
		return nil, err
	}
	if !bindInstalled() {
		return nil, errors.New("the DNS server is not installed")
	}
	configMu.Lock()
	defer configMu.Unlock()

	if z.DNSSEC != "" {
		if err := signedDirs(); err != nil {
			return nil, err
		}
	}
	var cs changeSet
	dataChanged, err := cs.write(specFile(&z), RenderZone(&z))
	if err != nil {
		cs.rollback()
		return nil, err
	}
	// The data moves between folders when DNSSEC is turned on or off.
	other := signedZoneFile(z.Name)
	if z.DNSSEC != "" {
		other = zoneFile(z.Name)
	}
	if moved, _ := cs.remove(other); moved {
		dataChanged = true
	}
	confChanged, err := cs.write(zoneConf(z.Name), renderZoneConf(&z))
	if err == nil {
		var idx bool
		idx, err = writeZonesIndex(&cs)
		confChanged = confChanged || idx
	}
	if err != nil {
		cs.rollback()
		return nil, err
	}
	if !dataChanged && !confChanged {
		return map[string]any{"steps": []string{"nothing to change"}}, nil
	}
	check := []string{"-q", z.Name, specFile(&z)}
	if z.DNSSEC != "" {
		check = append([]string{"-l", strconv.Itoa(dnssecMaxTTL)}, check...)
	}
	if out, err := run(ctx, time.Minute, "named-checkzone", check...); err != nil {
		cs.rollback()
		return nil, fmt.Errorf("zone check failed: %s", strings.TrimSpace(string(out)))
	}
	if out, err := run(ctx, time.Minute, "named-checkconf"); err != nil {
		cs.rollback()
		return nil, fmt.Errorf("BIND configuration: %s", strings.TrimSpace(string(out)))
	}
	if err := bindReload(ctx, z.Name, confChanged); err != nil {
		// Put the last working files back so the zone keeps being served.
		cs.rollback()
		_ = bindReload(ctx, z.Name, true)
		return nil, err
	}
	if z.DNSSEC == "" {
		removeSignedFiles(z.Name)
	}
	return map[string]any{"steps": []string{fmt.Sprintf("zone %s published, serial %d", z.Name, z.Serial)}}, nil
}

// bindReload loads new zone data; new or removed zones need reconfig.
func bindReload(ctx context.Context, zone string, reconfig bool) error {
	if _, err := run(ctx, 30*time.Second, "systemctl", "is-active", "--quiet", bindUnit); err != nil {
		if out, err := run(ctx, time.Minute, "systemctl", "restart", bindUnit); err != nil {
			return fmt.Errorf("start BIND: %s", strings.TrimSpace(string(out)))
		}
		return nil
	}
	if reconfig {
		if out, err := run(ctx, time.Minute, "rndc", "reconfig"); err != nil {
			return fmt.Errorf("rndc reconfig: %s", strings.TrimSpace(string(out)))
		}
	}
	if zone != "" {
		if out, err := run(ctx, time.Minute, "rndc", "reload", zone); err != nil && !strings.Contains(string(out), "up to date") {
			return fmt.Errorf("rndc reload: %s", strings.TrimSpace(string(out)))
		}
	}
	return nil
}

type DNSRemoveParams struct {
	Name string `json:"name"`
}

func handleDNSRemove(ctx context.Context, params json.RawMessage) (any, error) {
	var p DNSRemoveParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if !ValidZoneName(p.Name) {
		return nil, errors.New("invalid zone name")
	}
	configMu.Lock()
	defer configMu.Unlock()
	var cs changeSet
	c1, _ := cs.remove(zoneConf(p.Name))
	c2, _ := cs.remove(zoneFile(p.Name))
	c3, _ := cs.remove(signedZoneFile(p.Name))
	c2 = c2 || c3
	// A retry after a failed reload finds the files gone: it still checks
	// the index and reloads, so BIND really stops serving the zone.
	c4, err := writeZonesIndex(&cs)
	if err != nil {
		cs.rollback()
		return nil, err
	}
	if (c1 || c2 || c4) && bindInstalled() {
		if out, err := run(ctx, time.Minute, "named-checkconf"); err != nil {
			cs.rollback()
			return nil, fmt.Errorf("BIND configuration: %s", strings.TrimSpace(string(out)))
		}
		if err := bindReload(ctx, "", true); err != nil {
			cs.rollback()
			_ = bindReload(ctx, "", true)
			return nil, err
		}
	}
	// Journal files from dynamic updates, if any.
	_ = os.Remove(zoneFile(p.Name) + ".jnl")
	removeSignedFiles(p.Name)
	for _, f := range zoneKeyFiles(p.Name) {
		_ = os.Remove(f)
	}
	return map[string]any{"steps": []string{"zone " + p.Name + " removed"}}, nil
}

// ---------------------------------------------------------------- install

const bindOptions = `// Managed by SOVA: an authoritative-only server.
options {
    directory "/var/cache/bind";
    recursion no;
    allow-query { any; };
    allow-transfer { none; };
    version none;
    listen-on { any; };
    listen-on-v6 { any; };
    dnssec-validation no;
    minimal-responses yes;
};
`

func handleDNSInstall(ctx context.Context, _ json.RawMessage) (any, error) {
	configMu.Lock()
	defer configMu.Unlock()
	if err := installQuietly(ctx, []string{"bind9", "bind9-utils", "bind9-dnsutils"}); err != nil {
		return nil, err
	}
	opts := "/etc/bind/named.conf.options"
	if old, err := os.ReadFile(opts); err == nil && !bytes.Contains(old, []byte("Managed by SOVA")) {
		_ = os.WriteFile(opts+".sova-orig", old, 0o644)
	}
	if _, err := writeIfChanged(opts, []byte(bindOptions), 0o644); err != nil {
		return nil, err
	}
	for _, d := range []string{bindDir, bindZonesDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, err
		}
		_ = os.Chmod(d, 0o755)
	}
	if _, err := os.Stat(bindZonesCnf); err != nil {
		if _, err := writeIfChanged(bindZonesCnf, []byte("# Managed by SOVA\n"), 0o644); err != nil {
			return nil, err
		}
	}
	local := "/etc/bind/named.conf.local"
	b, _ := os.ReadFile(local)
	inc := `include "` + bindZonesCnf + `";`
	if !bytes.Contains(b, []byte(inc)) {
		b = append(b, []byte("\n"+inc+"\n")...)
		if _, err := writeIfChanged(local, b, 0o644); err != nil {
			return nil, err
		}
	}
	if out, err := run(ctx, time.Minute, "named-checkconf"); err != nil {
		return nil, fmt.Errorf("BIND configuration: %s", strings.TrimSpace(string(out)))
	}
	for _, args := range [][]string{{"enable", "--quiet", bindUnit}, {"restart", bindUnit}} {
		if out, err := run(ctx, 2*time.Minute, "systemctl", args...); err != nil {
			return nil, fmt.Errorf("systemctl %s: %s", args[0], strings.TrimSpace(string(out)))
		}
	}
	// Open port 53 when ufw is in use, as the installer does for 80/443.
	if out, err := run(ctx, 30*time.Second, "ufw", "status"); err == nil && bytes.Contains(out, []byte("Status: active")) {
		_, _ = run(ctx, 30*time.Second, "ufw", "allow", "53")
	}
	return map[string]any{"steps": []string{"BIND installed and running"}}, nil
}

// DNSStatus reports whether the DNS server is installed and running.
type DNSStatus struct {
	Installed bool `json:"installed"`
	Active    bool `json:"active"`
}

func handleDNSStatus(ctx context.Context, _ json.RawMessage) (any, error) {
	st := DNSStatus{Installed: bindInstalled()}
	if st.Installed {
		_, err := run(ctx, 10*time.Second, "systemctl", "is-active", "--quiet", bindUnit)
		st.Active = err == nil
	}
	return st, nil
}

// handleDNSQuery asks the local server, so the panel can see what it really serves.
type DNSQueryParams struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

func handleDNSQuery(ctx context.Context, params json.RawMessage) (any, error) {
	var p DNSQueryParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if !ValidHostTarget(p.Name) || p.Name == "@" || (p.Type != "TXT" && p.Type != "A" && p.Type != "NS" && p.Type != "SOA") {
		return nil, errors.New("invalid query")
	}
	out, err := run(ctx, 15*time.Second, "dig", "+short", "+norecurse", "@127.0.0.1", p.Name, p.Type)
	if err != nil {
		return nil, fmt.Errorf("dig: %s", strings.TrimSpace(string(out)))
	}
	var answers []string
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			if p.Type == "TXT" {
				if s, err := strconv.Unquote(strings.ReplaceAll(l, `" "`, "")); err == nil {
					l = s
				}
			}
			answers = append(answers, l)
		}
	}
	return map[string]any{"answers": answers}, nil
}
