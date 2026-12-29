package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Firewall: one nftables table, "inet sova", with an input chain. It lives
// beside anything else in nftables (fail2ban, Docker); a packet dropped by any
// base chain is dropped. Persisted in FirewallFile and loaded at boot by a
// oneshot unit, before the network comes up.

const (
	FirewallFile = "/etc/sova/firewall.nft"
	firewallUnit = "/etc/systemd/system/sova-firewall.service"
	// ConfirmWindow: an applied ruleset not confirmed in time is rolled back.
	ConfirmWindow = 90 * time.Second
)

type FWRule struct {
	Action string `json:"action"` // allow | deny
	Proto  string `json:"proto"`  // tcp | udp | both | icmp | any
	Ports  string `json:"ports"`  // "", "80", "80,443", "8000-8100"
	Source string `json:"source"` // "", address or CIDR, v4 or v6
}

type FWSpec struct {
	Enabled bool     `json:"enabled"`
	Policy  string   `json:"policy"` // drop: only what is allowed; accept: all but what is denied
	Rules   []FWRule `json:"rules"`
	// DBRemote lets in what the guard of the database ports has let through.
	DBRemote bool `json:"db_remote,omitempty"`
	Confirm  bool `json:"confirm"` // roll back unless firewall.confirm comes in time
}

type FWStatus struct {
	Available bool     `json:"available"` // nft present
	Active    bool     `json:"active"`    // our table is loaded
	Conflicts []string `json:"conflicts"` // other firewalls that are on
	SSHPorts  []int    `json:"ssh_ports"`
	Pending   bool     `json:"pending"` // waiting for confirmation
	Hits      []int64  `json:"hits"`    // packets per rule, by index
	Applied   string   `json:"applied"` // sha256 of the saved ruleset, "" if none
}

// RulesetHash identifies a rendered ruleset ("" for none).
func RulesetHash(script string) string {
	if script == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(script))
	return hex.EncodeToString(sum[:])
}

func (r FWRule) Validate() error {
	if r.Action != "allow" && r.Action != "deny" {
		return errors.New("action must be allow or deny")
	}
	switch r.Proto {
	case "tcp", "udp", "both":
	case "icmp", "any":
		if r.Ports != "" {
			return errors.New("ports need tcp or udp")
		}
	default:
		return errors.New("unknown protocol")
	}
	if _, err := ParsePorts(r.Ports); err != nil {
		return err
	}
	if r.Source != "" {
		if _, err := ParseSource(r.Source); err != nil {
			return err
		}
	}
	if r.Proto != "icmp" && r.Proto != "any" && r.Ports == "" && r.Source == "" && r.Action == "allow" {
		// "allow tcp from anywhere to any port" turns the firewall off; say so.
		return errors.New("an allow rule needs ports or a source")
	}
	return nil
}

type portRange struct{ lo, hi int }

// Lo is the first port of the range.
func (p portRange) Lo() int { return p.lo }

// ParsePorts reads "80", "80,443", "8000-8100" (at most 30 items).
func ParsePorts(s string) ([]portRange, error) {
	if s == "" {
		return nil, nil
	}
	var out []portRange
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		lo, hi, isRange := strings.Cut(part, "-")
		a, err1 := strconv.Atoi(strings.TrimSpace(lo))
		b := a
		var err2 error
		if isRange {
			b, err2 = strconv.Atoi(strings.TrimSpace(hi))
		}
		if err1 != nil || err2 != nil || a < 1 || b > 65535 || a > b {
			return nil, fmt.Errorf("bad port %q", part)
		}
		out = append(out, portRange{a, b})
	}
	if len(out) > 30 {
		return nil, errors.New("too many ports")
	}
	return out, nil
}

// ParseSource reads an address or a network; host bits must be zero.
func ParseSource(s string) (netip.Prefix, error) {
	if a, err := netip.ParseAddr(s); err == nil {
		a = a.Unmap()
		return netip.PrefixFrom(a, a.BitLen()), nil
	}
	p, err := netip.ParsePrefix(s)
	if err != nil || p.Masked() != p {
		return netip.Prefix{}, fmt.Errorf("bad address %q", s)
	}
	return p, nil
}

// Covers tells whether the rule speaks about a protocol and port, whoever
// the source; port 0 stands for a protocol without ports (icmp).
func (r FWRule) Covers(proto string, port int) bool {
	r.Source = ""
	return r.matches(netip.IPv4Unspecified(), proto, port)
}

func (r FWRule) matches(ip netip.Addr, proto string, port int) bool {
	if r.Source != "" {
		p, _ := ParseSource(r.Source)
		if !p.Contains(ip.Unmap()) {
			return false
		}
	}
	switch r.Proto {
	case "any":
		return true
	case "icmp":
		return proto == "icmp"
	case "both":
		if proto != "tcp" && proto != "udp" {
			return false
		}
	default:
		if proto != r.Proto {
			return false
		}
	}
	ports, _ := ParsePorts(r.Ports)
	if len(ports) == 0 {
		return true
	}
	for _, pr := range ports {
		if port >= pr.lo && port <= pr.hi {
			return true
		}
	}
	return false
}

// Allows says what the ruleset does with a new connection.
func (s *FWSpec) Allows(ip netip.Addr, proto string, port int) bool {
	if !s.Enabled {
		return true
	}
	for _, r := range s.Rules {
		if r.matches(ip, proto, port) {
			return r.Action == "allow"
		}
	}
	return s.Policy == "accept"
}

// Render produces an nft script that replaces the table atomically.
func (s *FWSpec) Render() (string, error) {
	if s.Policy != "drop" && s.Policy != "accept" {
		return "", errors.New("policy must be drop or accept")
	}
	if len(s.Rules) > 500 {
		return "", errors.New("too many rules")
	}
	var b strings.Builder
	b.WriteString("# Written by SOVA. Edit the rules in the panel, not here.\n")
	b.WriteString("table inet sova {}\ndelete table inet sova\n")
	b.WriteString("table inet sova {\n\tchain input {\n")
	fmt.Fprintf(&b, "\t\ttype filter hook input priority filter; policy %s;\n", s.Policy)
	b.WriteString("\t\tct state established,related accept\n")
	b.WriteString("\t\tct state invalid drop\n")
	b.WriteString("\t\tiif \"lo\" accept\n")
	// IPv6 cannot work without neighbour discovery.
	b.WriteString("\t\ticmpv6 type { nd-neighbor-solicit, nd-neighbor-advert, nd-router-advert, nd-router-solicit, packet-too-big, destination-unreachable, time-exceeded, parameter-problem } accept\n")
	b.WriteString("\t\ticmp type { destination-unreachable, time-exceeded, parameter-problem } accept\n")
	for i, r := range s.Rules {
		if err := r.Validate(); err != nil {
			return "", fmt.Errorf("rule %d: %w", i+1, err)
		}
		b.WriteString("\t\t")
		if r.Source != "" {
			p, _ := ParseSource(r.Source)
			fam := "ip"
			if p.Addr().Is6() {
				fam = "ip6"
			}
			fmt.Fprintf(&b, "%s saddr %s ", fam, p)
		}
		ports, _ := ParsePorts(r.Ports)
		var ps []string
		for _, pr := range ports {
			if pr.lo == pr.hi {
				ps = append(ps, strconv.Itoa(pr.lo))
			} else {
				ps = append(ps, fmt.Sprintf("%d-%d", pr.lo, pr.hi))
			}
		}
		set := strings.Join(ps, ", ")
		switch r.Proto {
		case "tcp", "udp":
			b.WriteString("meta l4proto " + r.Proto + " ")
			if set != "" {
				b.WriteString("th dport { " + set + " } ")
			}
		case "both":
			b.WriteString("meta l4proto { tcp, udp } ")
			if set != "" {
				b.WriteString("th dport { " + set + " } ")
			}
		case "icmp":
			b.WriteString("meta l4proto { icmp, ipv6-icmp } ")
		}
		verdict := "accept"
		if r.Action == "deny" {
			verdict = "drop"
		}
		fmt.Fprintf(&b, "counter %s comment \"r%d\"\n", verdict, i)
	}
	if s.DBRemote {
		b.WriteString("\t\tmeta mark " + remoteMark + " accept\n")
	}
	b.WriteString("\t}\n}\n")
	return b.String(), nil
}

const firewallUnitText = `[Unit]
Description=SOVA firewall
DefaultDependencies=no
Before=network-pre.target shutdown.target
Wants=network-pre.target
Conflicts=shutdown.target
ConditionPathExists=` + FirewallFile + `

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/sbin/nft -f ` + FirewallFile + `
ExecStop=-/usr/sbin/nft delete table inet sova

[Install]
WantedBy=sysinit.target
`

var fw struct {
	sync.Mutex
	timer   *time.Timer
	pending string // script waiting for confirmation
	prev    string // what to go back to ("" = no table)
}

func nftLoad(ctx context.Context, script string) error {
	f, err := os.CreateTemp("", "sova-fw-*.nft")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.WriteString(script); err != nil {
		f.Close()
		return err
	}
	f.Close()
	if out, err := run(ctx, 30*time.Second, "nft", "-f", f.Name()); err != nil {
		return fmt.Errorf("nft: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

// nftDrop removes the panel's table; a table already gone is no error.
func nftDrop(ctx context.Context) error {
	out, err := run(ctx, 30*time.Second, "nft", "delete", "table", "inet", "sova")
	if err != nil && !strings.Contains(string(out), "No such file") && !strings.Contains(string(out), "does not exist") {
		return fmt.Errorf("nft: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

// persist makes the kernel state survive reboots.
func fwPersist(ctx context.Context, script string) error {
	if script == "" {
		// Off must stay off after a reboot: both steps are checked.
		if err := os.Remove(FirewallFile); err != nil && !os.IsNotExist(err) {
			return err
		}
		if _, err := os.Stat(firewallUnit); err == nil {
			if out, err := run(ctx, 30*time.Second, "systemctl", "disable", "sova-firewall.service"); err != nil {
				return fmt.Errorf("systemctl disable: %s", strings.TrimSpace(string(out)))
			}
		}
		return nil
	}
	if err := os.MkdirAll("/etc/sova", 0o755); err != nil {
		return err
	}
	if _, err := writeIfChanged(FirewallFile, []byte(script), 0o600); err != nil {
		return err
	}
	if changed, err := writeIfChanged(firewallUnit, []byte(firewallUnitText), 0o644); err != nil {
		return err
	} else if changed {
		_, _ = run(ctx, 30*time.Second, "systemctl", "daemon-reload")
	}
	_, err := run(ctx, 30*time.Second, "systemctl", "enable", "sova-firewall.service")
	return err
}

func otherFirewalls(ctx context.Context) []string {
	list := []string{}
	if out, err := run(ctx, 10*time.Second, "ufw", "status"); err == nil && strings.Contains(string(out), "Status: active") {
		list = append(list, "ufw")
	}
	if out, _ := run(ctx, 10*time.Second, "systemctl", "is-active", "firewalld"); strings.TrimSpace(string(out)) == "active" {
		list = append(list, "firewalld")
	}
	return list
}

func decodeFWSpec(params json.RawMessage) (FWSpec, error) {
	// Only an explicit false may remove the firewall.
	var in struct {
		FWSpec
		Enabled *bool `json:"enabled"`
	}
	if err := decode(params, &in); err != nil {
		return FWSpec{}, err
	}
	if in.Enabled == nil {
		return FWSpec{}, errors.New("missing firewall enabled flag")
	}
	in.FWSpec.Enabled = *in.Enabled
	return in.FWSpec, nil
}

func handleFirewallApply(ctx context.Context, params json.RawMessage) (any, error) {
	spec, err := decodeFWSpec(params)
	if err != nil {
		return nil, err
	}
	if _, err := exec.LookPath("nft"); err != nil {
		if err := installQuietly(ctx, []string{"nftables"}); err != nil {
			return nil, fmt.Errorf("install nftables: %w", err)
		}
	}
	script := ""
	if spec.Enabled {
		if c := otherFirewalls(ctx); len(c) > 0 {
			return nil, fmt.Errorf("another firewall is on: %s", strings.Join(c, ", "))
		}
		if script, err = spec.Render(); err != nil {
			return nil, err
		}
		if out, err := checkScript(ctx, script); err != nil {
			return nil, fmt.Errorf("nft check: %s", out)
		}
	}

	fw.Lock()
	defer fw.Unlock()
	if fw.timer == nil {
		// The confirmed rules, to go back to.
		old, err := os.ReadFile(FirewallFile)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("reading confirmed firewall rules: %w", err)
		}
		fw.prev = string(old)
	}
	if script == "" {
		if err := nftDrop(ctx); err != nil {
			return nil, err
		}
	} else if err := nftLoad(ctx, script); err != nil {
		// Nothing changed: an earlier unconfirmed set keeps its rollback.
		return nil, err
	}
	// The new rules are in: the earlier rollback is replaced by this one's.
	if fw.timer != nil {
		fw.timer.Stop()
		fw.timer = nil
	}
	if !spec.Confirm || script == "" {
		fw.pending = ""
		_ = os.Remove(fwPendingMark)
		return nil, fwPersist(ctx, script)
	}
	fw.pending = script
	prev := fw.prev
	// The rollback lives in this process: if the agent restarts before the
	// confirmation, the next start must undo the unconfirmed rules.
	_ = os.WriteFile(fwPendingMark, nil, 0o600)
	var timer *time.Timer
	timer = time.AfterFunc(ConfirmWindow, func() {
		fw.Lock()
		defer fw.Unlock()
		// Stop cannot cancel a callback already waiting for this lock.
		if fw.timer != timer {
			return
		}
		fw.timer, fw.pending = nil, ""
		_ = os.Remove(fwPendingMark)
		bg := context.Background()
		if prev == "" {
			_ = nftDrop(bg)
		} else {
			_ = nftLoad(bg, prev)
		}
	})
	fw.timer = timer
	return nil, nil
}

func checkScript(ctx context.Context, script string) (string, error) {
	f, err := os.CreateTemp("", "sova-fw-*.nft")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	_, _ = f.WriteString(script)
	f.Close()
	out, err := run(ctx, 30*time.Second, "nft", "-c", "-f", f.Name())
	return strings.TrimSpace(string(out)), err
}

func handleFirewallConfirm(ctx context.Context, _ json.RawMessage) (any, error) {
	fw.Lock()
	defer fw.Unlock()
	if fw.timer == nil {
		return nil, errors.New("nothing to confirm (rolled back?)")
	}
	// Saved first: until the rules are on disk the rollback stays armed and
	// the confirmation can be sent again.
	if err := fwPersist(ctx, fw.pending); err != nil {
		return nil, err
	}
	fw.timer.Stop()
	fw.timer = nil
	fw.pending = ""
	_ = os.Remove(fwPendingMark)
	return nil, nil
}

// fwPendingMark exists while applied rules wait for confirmation. It is in
// /run (gone after a reboot, when the kernel rules are gone too) but not in
// the agent's RuntimeDirectory, which systemd empties on restart.
const fwPendingMark = "/run/sova-firewall-pending"

// fwRecover undoes rules left unconfirmed by an agent that stopped during
// the confirmation window: back to the saved ruleset, or none.
func fwRecover(ctx context.Context, log interface{ Warn(string, ...any) }) {
	if _, err := os.Stat(fwPendingMark); err != nil {
		return
	}
	fw.Lock()
	defer fw.Unlock()
	saved, err := os.ReadFile(FirewallFile)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Warn("firewall: reading confirmed rules", "err", err)
		return
	}
	if len(saved) > 0 {
		if err := nftLoad(ctx, string(saved)); err != nil {
			log.Warn("firewall: restoring the saved rules", "err", err)
			return
		}
	} else if err := nftDrop(ctx); err != nil {
		log.Warn("firewall: removing unconfirmed rules", "err", err)
		return
	}
	_ = os.Remove(fwPendingMark)
	log.Warn("firewall: unconfirmed rules from before the restart were rolled back")
}

func handleFirewallStatus(ctx context.Context, _ json.RawMessage) (any, error) {
	st := FWStatus{Conflicts: []string{}, SSHPorts: []int{}, Hits: []int64{}}
	_, err := exec.LookPath("nft")
	st.Available = err == nil
	st.Conflicts = otherFirewalls(ctx)
	st.SSHPorts = append(st.SSHPorts, sshdPorts(ctx)...)
	fw.Lock()
	st.Pending = fw.timer != nil
	fw.Unlock()
	if b, err := os.ReadFile(FirewallFile); err == nil {
		st.Applied = RulesetHash(string(b))
	}
	if !st.Available {
		return st, nil
	}
	out, err := run(ctx, 10*time.Second, "nft", "-j", "list", "table", "inet", "sova")
	if err != nil {
		return st, nil
	}
	st.Active = true
	st.Hits = parseHits(out)
	return st, nil
}

// parseHits reads the counters of rules tagged "rN" from nft -j output.
func parseHits(out []byte) []int64 {
	var doc struct {
		Nftables []struct {
			Rule *struct {
				Comment string            `json:"comment"`
				Expr    []json.RawMessage `json:"expr"`
			} `json:"rule"`
		} `json:"nftables"`
	}
	hits := []int64{}
	if json.Unmarshal(out, &doc) != nil {
		return hits
	}
	for _, it := range doc.Nftables {
		if it.Rule == nil || !strings.HasPrefix(it.Rule.Comment, "r") {
			continue
		}
		i, err := strconv.Atoi(it.Rule.Comment[1:])
		if err != nil || i < 0 || i > 1000 {
			continue
		}
		for _, e := range it.Rule.Expr {
			var c struct {
				Counter *struct {
					Packets int64 `json:"packets"`
				} `json:"counter"`
			}
			if json.Unmarshal(e, &c) == nil && c.Counter != nil {
				for len(hits) <= i {
					hits = append(hits, 0)
				}
				hits[i] = c.Counter.Packets
			}
		}
	}
	return hits
}

// ---------------------------------------------------------------- Fail2Ban

const (
	f2bJail         = "/etc/fail2ban/jail.d/sova.conf"
	f2bConfigFile   = "/etc/sova/f2b.json"
	f2bOldMail      = "/etc/fail2ban/jail.d/sova-mail.conf" // before the settings
	f2bFilter404    = "/etc/fail2ban/filter.d/sova-web-404.conf"
	f2bFilterScan   = "/etc/fail2ban/filter.d/sova-web-scan.conf"
	f2bFilterShield = "/etc/fail2ban/filter.d/sova-shield.conf"
	f2bNginxDeny    = "/etc/fail2ban/action.d/sova-nginx-deny.conf"
)

// F2BJailConf is one protection: how many failures within FindTime minutes
// earn a ban of BanTime minutes.
type F2BJailConf struct {
	Enabled  bool `json:"enabled"`
	MaxRetry int  `json:"maxretry"`
	FindTime int  `json:"findtime"` // minutes
	BanTime  int  `json:"bantime"`  // minutes
}

// F2BConfig is what the panel lets the administrator set.
type F2BConfig struct {
	Ignore []string               `json:"ignore"` // never banned
	Jails  map[string]F2BJailConf `json:"jails"`  // ssh | mail | web404 | webscan | recidive
	// Beside: the server had rules of its own when the panel's were turned
	// on. Then only the chosen ones are written, with nothing that would
	// change the others. The agent decides it, not the request.
	Beside bool `json:"beside,omitempty"`
	// Flood: how many requests for pages one address may send to the sites.
	Flood *FloodConf `json:"flood,omitempty"`
	// Shield: SOVA Shield names addresses to ban. Turned on with a site's
	// switch, not in these settings.
	Shield bool `json:"shield,omitempty"`
}

// F2BJailIDs in display order.
var F2BJailIDs = []string{"ssh", "mail", "web404", "webscan", "recidive"}

func DefaultF2BConfig() F2BConfig {
	flood := defaultFlood()
	return F2BConfig{Ignore: []string{}, Flood: &flood, Jails: map[string]F2BJailConf{
		"ssh":      {Enabled: true, MaxRetry: 5, FindTime: 10, BanTime: 60},
		"mail":     {Enabled: true, MaxRetry: 5, FindTime: 10, BanTime: 60},
		"web404":   {Enabled: false, MaxRetry: 30, FindTime: 1, BanTime: 60},
		"webscan":  {Enabled: true, MaxRetry: 3, FindTime: 10, BanTime: 1440},
		"recidive": {Enabled: true, MaxRetry: 5, FindTime: 1440, BanTime: 10080},
	}}
}

// Validate fills gaps with defaults and checks the ranges.
func (c *F2BConfig) Validate() error {
	def := DefaultF2BConfig()
	if c.Jails == nil {
		c.Jails = map[string]F2BJailConf{}
	}
	for k := range c.Jails {
		if _, ok := def.Jails[k]; !ok {
			return fmt.Errorf("unknown protection %q", k)
		}
	}
	for k, d := range def.Jails {
		j, ok := c.Jails[k]
		if !ok {
			c.Jails[k] = d
			continue
		}
		if j.MaxRetry < 1 || j.MaxRetry > 10000 || j.FindTime < 1 || j.FindTime > 43200 || j.BanTime < 1 || j.BanTime > 525600 {
			return fmt.Errorf("%s: attempts 1–10000, window 1–43200 min, ban 1–525600 min", k)
		}
	}
	if c.Flood == nil {
		// Settings saved before the limit: it waits to be turned on.
		f := defaultFlood()
		f.Enabled = false
		c.Flood = &f
	}
	if f := c.Flood; f.Rate < 1 || f.Rate > 1000 || f.Burst < 1 || f.Burst > 10000 || f.Conns < 1 || f.Conns > 1000 {
		return errors.New("flood: requests a second 1–1000, burst 1–10000, at once 1–1000")
	}
	ign := []string{}
	seen := map[string]bool{}
	for _, x := range c.Ignore {
		x = strings.TrimSpace(x)
		if x == "" {
			continue
		}
		p, err := ParseSource(x)
		if err != nil {
			return fmt.Errorf("not an address or network: %s", x)
		}
		if !seen[p.String()] {
			seen[p.String()] = true
			ign = append(ign, p.String())
		}
	}
	if len(ign) > 200 {
		return errors.New("too many addresses")
	}
	c.Ignore = ign
	return nil
}

func loadF2BConfig() F2BConfig {
	c := DefaultF2BConfig()
	if b, err := os.ReadFile(f2bConfigFile); err == nil {
		var x F2BConfig
		if json.Unmarshal(b, &x) == nil && x.Validate() == nil {
			c = x
		}
		return c
	}
	// Installed before the settings: keep the addresses it was told to spare.
	if b, err := os.ReadFile(f2bJail); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			if v, ok := strings.CutPrefix(line, "ignoreip = "); ok {
				for _, x := range strings.Fields(v) {
					if x != "127.0.0.1/8" && x != "::1" {
						c.Ignore = append(c.Ignore, x)
					}
				}
			}
		}
		_ = c.Validate()
	}
	return c
}

const f2bFilter404Text = `# Written by SOVA: many "not found" answers to one address.
[Definition]
failregex = ^<HOST> \S+ \S+ \[[^]]*\] "[A-Z]+ [^"]*" 404 
ignoreregex = ^\S+ \S+ \S+ \[[^]]*\] "[A-Z]+ [^" ]*\.(?:css|js|mjs|map|png|jpe?g|gif|ico|svg|webp|avif|woff2?|ttf|otf|eot|mp3|ogg)(?:\?[^" ]*)? [^"]*"
`

// The dot and the slash also come percent-encoded; "%%" is how a filter file
// writes one percent sign.
const f2bFilterScanText = `# Written by SOVA: probes for files no site should serve.
[Definition]
failregex = ^<HOST> \S+ \S+ \[[^]]*\] "[A-Z]+ /(?:[^" ]*(?:/|%%2[fF]))?(?:(?:\.|%%2[eE])(?:env(?:[._-][A-Za-z]+)?~?|git(?:/|%%2[fF])[^" ]*|git-credentials|svn(?:/|%%2[fF])[^" ]*|aws(?:/|%%2[fF])[^" ]*|ssh(?:/|%%2[fF])[^" ]*|kube(?:/|%%2[fF])config|docker(?:/|%%2[fF])config\.json|npmrc|netrc|pypirc|htpasswd|DS_Store)|wp-config\.php(?:\.[a-z]+|~)|phpinfo\.php|info\.php|server-status|shell\.php|eval-stdin\.php|vendor/phpunit/[^" ]*|cgi-bin/[^" ]*|boaform/[^" ]*|HNAP1/?|actuator/[^" ]*)(?:\?[^" ]*)? [^"]*" 40[0-9] 
ignoreregex =
`

// f2bNginxDenyText bans inside nginx. Behind a proxy such as Cloudflare the
// connection comes from the proxy, so the firewall never sees the visitor whose
// address nginx writes to the log. Each jail has a file of its own, emptied when
// the jail starts: a ban left over from a crash would otherwise last for good.
// nginx that is not running yet reads the file when it starts.
const f2bNginxDenyText = `# Written by SOVA: bans in nginx, for visitors who come through a proxy.
[Definition]
actionstart = if [ -s <denyfile> ]
              then : > <denyfile>
              nginx -t -q && systemctl try-reload-or-restart nginx
              else : > <denyfile>
              fi
actionstop = rm -f <denyfile>
             nginx -t -q && systemctl try-reload-or-restart nginx
actionflush = : > <denyfile>
              nginx -t -q && systemctl try-reload-or-restart nginx
actioncheck =
actionban = grep -qxF "deny <ip>;" <denyfile> || echo "deny <ip>;" >> <denyfile>
            nginx -t -q && systemctl try-reload-or-restart nginx
actionunban = sed -i "/^deny <ip>;$/d" <denyfile>
              nginx -t -q && systemctl try-reload-or-restart nginx
[Init]
denyfile = /etc/nginx/conf.d/sova-f2b-<name>.conf
`

var realIPRe = regexp.MustCompile(`(?m)^[^#\n]*\bset_real_ip_from\s`)

// behindProxy: nginx is told to take the visitor's address from a proxy. Only
// the configuration in use counts, not every file left in /etc/nginx.
func behindProxy(ctx context.Context) bool {
	out, err := run(ctx, 30*time.Second, "nginx", "-T", "-q")
	jails, _ := os.ReadFile(f2bJail)
	return proxiedBy(out, err, jails)
}

// proxiedBy reads the answer of nginx -T. Without one (the configuration is
// broken for the moment, say) the jails stay as they were written last.
func proxiedBy(conf []byte, err error, jails []byte) bool {
	if err != nil {
		return bytes.Contains(jails, []byte("sova-nginx-deny["))
	}
	return realIPRe.Match(conf)
}

// webLogs are the access logs the web jails read: nginx's own and every site's.
func webLogs() []string {
	var logs []string
	if _, err := os.Stat("/var/log/nginx/access.log"); err == nil {
		logs = append(logs, "/var/log/nginx/access.log")
	}
	if m, _ := filepath.Glob(WWWRoot + "/*/data/logs/*-frontend.access.log"); len(m) > 0 {
		logs = append(logs, WWWRoot+"/*/data/logs/*-frontend.access.log")
	}
	if m, _ := filepath.Glob(keptLogRoot + "/*/*-frontend.access.log"); len(m) > 0 {
		logs = append(logs, keptLogRoot+"/*/*-frontend.access.log")
	}
	return logs
}

// sshdPorts are the ports sshd listens on, as its effective configuration says.
func sshdPorts(ctx context.Context) []int {
	var ports []int
	if out, err := run(ctx, 10*time.Second, "sshd", "-T"); err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			if p, ok := strings.CutPrefix(line, "port "); ok {
				if n, err := strconv.Atoi(strings.TrimSpace(p)); err == nil {
					ports = append(ports, n)
				}
			}
		}
	}
	return ports
}

// proxied: the web jails are to ban in nginx as well.
func renderF2B(c F2BConfig, sshPorts []int, proxied bool) string {
	var b strings.Builder
	ignore := append([]string{"127.0.0.1/8", "::1"}, c.Ignore...)
	fmt.Fprintf(&b, "# Written by SOVA from %s; change it in the panel.\n", f2bConfigFile)
	common := fmt.Sprintf("ignoreip = %s\nbanaction = nftables-multiport\nbanaction_allports = nftables-allports\n", strings.Join(ignore, " "))
	if !c.Beside {
		b.WriteString("[DEFAULT]\n" + common + "backend = systemd\nbantime = 1h\nfindtime = 10m\nmaxretry = 5\n")
	}
	jail := func(name string, j F2BJailConf, extra string) {
		if c.Beside {
			if !j.Enabled {
				return // a disabled one could turn off theirs of the same name
			}
			if !strings.Contains(extra, "backend = ") {
				extra = "backend = systemd\n" + extra
			}
			own := common
			if strings.Contains(extra, "banaction = ") { // twice in a section is an error
				own = strings.Replace(common, "banaction = nftables-multiport\n", "", 1)
			}
			extra = own + extra
		}
		fmt.Fprintf(&b, "\n[%s]\nenabled = %t\nmaxretry = %d\nfindtime = %dm\nbantime = %dm\n%s", name, j.Enabled, j.MaxRetry, j.FindTime, j.BanTime, extra)
	}
	sshExtra := ""
	if len(sshPorts) > 0 && !(len(sshPorts) == 1 && sshPorts[0] == 22) {
		var ps []string
		for _, p := range sshPorts {
			ps = append(ps, strconv.Itoa(p))
		}
		sshExtra = "port = " + strings.Join(ps, ",") + "\n"
	}
	jail("sshd", c.Jails["ssh"], sshExtra)
	if installed("postfix") && installed("dovecot-core") {
		m := c.Jails["mail"]
		jail("postfix-sasl", m, "filter = postfix[mode=auth]\njournalmatch = _SYSTEMD_UNIT=postfix.service _SYSTEMD_UNIT=postfix@-.service\naction = %(banaction_allports)s\n")
		jail("dovecot", m, "action = %(banaction_allports)s\n")
	}
	if logs := webLogs(); len(logs) > 0 {
		lp := "logpath = " + strings.Join(logs, "\n          ") + "\n"
		action := func(name string) string {
			if !proxied {
				return ""
			}
			return "action = %(action_)s\n         sova-nginx-deny[name=" + name + "]\n"
		}
		jail("sova-web-404", c.Jails["web404"], "backend = auto\nfilter = sova-web-404\nport = http,https\n"+action("sova-web-404")+lp)
		jail("sova-web-scan", c.Jails["webscan"], "backend = auto\nfilter = sova-web-scan\nport = http,https\n"+action("sova-web-scan")+lp)
	}
	if c.Shield {
		// Reads nothing: the agent puts the addresses in.
		extra := "backend = systemd\nfilter = sova-shield\njournalmatch = SYSLOG_IDENTIFIER=sova-shield\nport = http,https\n"
		if proxied {
			extra += "action = %(action_)s\n         sova-nginx-deny[name=" + shieldJail + "]\n"
		}
		jail(shieldJail, F2BJailConf{Enabled: true, MaxRetry: 1, FindTime: 10, BanTime: 1440}, extra)
	}
	jail("recidive", c.Jails["recidive"], "banaction = nftables-allports\nbackend = auto\nlogpath = /var/log/fail2ban.log\n")
	return b.String()
}

// writeF2B renders the jails from the stored settings; true when anything changed.
func writeF2B(c F2BConfig) (bool, error) {
	if err := os.MkdirAll("/etc/fail2ban/jail.d", 0o755); err != nil {
		return false, err
	}
	if err := os.MkdirAll("/etc/fail2ban/filter.d", 0o755); err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(f2bNginxDeny), 0o755); err != nil {
		return false, err
	}
	changed := false
	if _, err := os.Stat(f2bOldMail); err == nil {
		_ = os.Remove(f2bOldMail)
		changed = true
	}
	for _, f := range []struct{ path, text string }{{f2bFilter404, f2bFilter404Text}, {f2bFilterScan, f2bFilterScanText}, {f2bFilterShield, f2bFilterShieldText}, {f2bNginxDeny, f2bNginxDenyText}, {f2bJail, renderF2B(c, sshdPorts(context.Background()), behindProxy(context.Background()))}} {
		ch, err := writeIfChanged(f.path, []byte(f.text), 0o644)
		if err != nil {
			return false, err
		}
		changed = changed || ch
	}
	return changed, nil
}

// reloadF2B makes Fail2Ban apply the jails. The jails are restarted: a plain
// reload keeps the firewall rules of running ones, so after a change of the
// SSH port the bans went on closing the old port only. Bans are kept.
func reloadF2B(ctx context.Context) error {
	var out []byte
	var err error
	// A fresh server needs a moment before it listens.
	for i := 0; i < 15; i++ {
		if out, err = run(ctx, time.Minute, "fail2ban-client", "reload", "--restart"); err == nil {
			return nil
		}
		time.Sleep(time.Second)
	}
	return fmt.Errorf("reload fail2ban: %v %s", err, strings.TrimSpace(string(out)))
}

type F2BJail struct {
	Name   string   `json:"name"`
	Banned []string `json:"banned"`
	Total  int      `json:"total"`  // bans since start
	Failed int      `json:"failed"` // since start
	// Own: written by the panel. For the others, the file and the limits.
	Own      bool   `json:"own"`
	File     string `json:"file,omitempty"`
	MaxRetry int    `json:"maxretry,omitempty"`
	FindTime int    `json:"findtime,omitempty"` // seconds
	BanTime  int    `json:"bantime,omitempty"`  // seconds
}

type F2BStatus struct {
	Installed bool      `json:"installed"`
	Active    bool      `json:"active"`
	Jails     []F2BJail `json:"jails"`
	Config    F2BConfig `json:"config"`
	Mail      bool      `json:"mail"` // the mail jails apply
	Web       bool      `json:"web"`  // the web jails apply
	// Foreign: there are rules from before the panel and the panel's own are
	// not turned on yet; Taken are the protections those rules have already.
	Foreign bool     `json:"foreign"`
	Taken   []string `json:"taken"`
}

// F2BInstallParams: addresses never to ban (the admin's own, say).
type F2BInstallParams struct {
	Ignore []string `json:"ignore"`
}

func handleF2BInstall(ctx context.Context, params json.RawMessage) (any, error) {
	var in F2BInstallParams
	if err := decode(params, &in); err != nil {
		return nil, err
	}
	if installed("fail2ban") && !ownF2B(f2bConfigFile, f2bJail) && len(foreignF2B(f2bDir)) > 0 {
		// Only start it: with its own rules, none of ours.
		if out, err := run(ctx, 2*time.Minute, "systemctl", "enable", "--now", "fail2ban"); err != nil {
			return nil, fmt.Errorf("start fail2ban: %v %s", err, strings.TrimSpace(string(out)))
		}
		return nil, nil
	}
	c := loadF2BConfig()
	if _, err := os.Stat(f2bConfigFile); err != nil {
		c.Ignore = append(c.Ignore, in.Ignore...)
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	if err := saveF2BConfig(c); err != nil {
		return nil, err
	}
	if err := applyFlood(ctx, c); err != nil {
		return nil, err
	}
	// The config goes in first, so the package starts with it; restarting a
	// fail2ban that is busy banning can leave its nftables rules orphaned.
	changed, err := writeF2B(c)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat("/var/log/fail2ban.log"); err != nil {
		_ = os.WriteFile("/var/log/fail2ban.log", nil, 0o640)
	}
	if !installed("fail2ban") {
		if err := installQuietly(ctx, []string{"fail2ban"}); err != nil {
			return nil, err
		}
	}
	if out, err := run(ctx, 2*time.Minute, "systemctl", "enable", "--now", "fail2ban"); err != nil {
		return nil, fmt.Errorf("start fail2ban: %v %s", err, strings.TrimSpace(string(out)))
	}
	if changed {
		return nil, reloadF2B(ctx)
	}
	return nil, nil
}

func saveF2BConfig(c F2BConfig) error {
	b, _ := json.MarshalIndent(c, "", "  ")
	if err := os.MkdirAll("/etc/sova", 0o755); err != nil {
		return err
	}
	_, err := writeIfChanged(f2bConfigFile, b, 0o640)
	return err
}

// handleF2BConfigure stores new settings and applies them; the old ones come
// back if fail2ban refuses the new.
func handleF2BConfigure(ctx context.Context, params json.RawMessage) (any, error) {
	var c F2BConfig
	if err := decode(params, &c); err != nil {
		return nil, err
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	old := loadF2BConfig()
	c.Beside, c.Shield = old.Beside, old.Shield
	first := !ownF2B(f2bConfigFile, f2bJail)
	foreign := foreignF2B(f2bDir)
	if first && installed("fail2ban") && len(foreign) > 0 {
		c.Beside = true
	}
	if c.Beside {
		for _, id := range takenF2B(foreign) {
			j := c.Jails[id]
			j.Enabled = false
			c.Jails[id] = j
		}
	}
	if err := saveF2BConfig(c); err != nil {
		return nil, err
	}
	// undo puts back what was there before settings that could not be applied.
	undo := func() {
		if first {
			_ = os.Remove(f2bConfigFile)
			_ = applyFlood(ctx, F2BConfig{})
			return
		}
		_ = saveF2BConfig(old)
		_ = applyFlood(ctx, old)
	}
	if err := applyFlood(ctx, c); err != nil {
		undo()
		return nil, err
	}
	if !installed("fail2ban") {
		return nil, nil
	}
	changed, err := writeF2B(c)
	if err != nil || !changed {
		return nil, err
	}
	if err := reloadF2B(ctx); err != nil {
		if first {
			for _, f := range []string{f2bConfigFile, f2bJail, f2bFilter404, f2bFilterScan, f2bFilterShield, f2bNginxDeny} {
				_ = os.Remove(f)
			}
			_ = applyFlood(ctx, F2BConfig{})
			_ = reloadF2B(ctx)
			return nil, err
		}
		_ = applyFlood(ctx, old)
		_ = saveF2BConfig(old)
		if _, e := writeF2B(old); e == nil {
			_ = reloadF2B(ctx)
		}
		return nil, err
	}
	return nil, nil
}

// refreshF2B re-renders the jails when what they watch changes: the mail
// server installed, a site added.
// f2bPendingMark: Fail2Ban has files it did not load yet (a failed
// reload): the next sync reloads even when the files are the same.
const f2bPendingMark = "/run/sova-f2b-pending"

// syncF2B writes the jails and reloads Fail2Ban when they changed or a
// reload is still owed.
func syncF2B(ctx context.Context) (bool, error) {
	c := loadF2BConfig()
	// Not a reason to leave the jails as they were.
	if err := applyFlood(ctx, c); err != nil {
		slog.Warn("request limit", "err", err)
	}
	changed, err := writeF2B(c)
	if err != nil {
		return false, err
	}
	if _, err := os.Stat(f2bPendingMark); err == nil {
		changed = true
	}
	if !changed {
		return false, nil
	}
	_ = os.WriteFile(f2bPendingMark, nil, 0o600)
	if err := reloadF2B(ctx); err != nil {
		return true, err
	}
	_ = os.Remove(f2bPendingMark)
	return true, nil
}

func refreshF2B(ctx context.Context) {
	if !installed("fail2ban") || !ownF2B(f2bConfigFile, f2bJail) {
		return
	}
	if _, err := syncF2B(ctx); err != nil {
		slog.Warn("fail2ban: reload", "err", err)
	}
}

// ownF2B: Fail2Ban is the panel's to set up, because someone turned it on
// here. One the server had before keeps the rules its administrator wrote:
// more jails would ban by rules they never chose, on every port at that.
func ownF2B(files ...string) bool {
	for _, f := range files {
		if _, err := os.Stat(f); err == nil {
			return true
		}
	}
	return false
}

const f2bDir = "/etc/fail2ban"

var f2bSectionRe = regexp.MustCompile(`(?m)^\[([^\]\n]+)\]`)

// foreignF2B finds the rules an administrator wrote: section name to file.
// What the package brings and the panel's own file do not count.
func foreignF2B(dir string) map[string]string {
	files := []string{dir + "/jail.local"}
	for _, ext := range []string{"conf", "local"} {
		l, _ := filepath.Glob(dir + "/jail.d/*." + ext)
		files = append(files, l...)
	}
	m := map[string]string{}
	for _, f := range files {
		if n := filepath.Base(f); n == "defaults-debian.conf" || n == filepath.Base(f2bJail) || n == filepath.Base(f2bOldMail) {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		for _, x := range f2bSectionRe.FindAllSubmatch(b, -1) {
			m[string(x[1])] = f
		}
	}
	return m
}

// takenF2B are the protections that rules from before the panel have.
func takenF2B(foreign map[string]string) []string {
	out := []string{}
	for _, x := range []struct{ id, jail string }{{"ssh", "sshd"}, {"mail", "postfix-sasl"}, {"mail", "dovecot"}, {"recidive", "recidive"}} {
		if foreign[x.jail] != "" && !slices.Contains(out, x.id) {
			out = append(out, x.id)
		}
	}
	return out
}

// writtenJails are the sections of the panel's own file.
func writtenJails(path string) map[string]bool {
	m := map[string]bool{}
	b, _ := os.ReadFile(path)
	for _, x := range f2bSectionRe.FindAllSubmatch(b, -1) {
		m[string(x[1])] = true
	}
	return m
}

// reloadWebJails makes the web jails see a new site's log.
func reloadWebJails(ctx context.Context) {
	if !installed("fail2ban") || !ownF2B(f2bConfigFile, f2bJail) {
		return
	}
	if changed, err := syncF2B(ctx); err != nil || changed {
		if err != nil {
			slog.Warn("fail2ban: reload", "err", err)
		}
		return
	}
	for _, j := range []string{"sova-web-404", "sova-web-scan"} {
		_, _ = run(ctx, time.Minute, "fail2ban-client", "reload", j)
	}
}

func handleF2BStatus(ctx context.Context, _ json.RawMessage) (any, error) {
	st := F2BStatus{Installed: installed("fail2ban"), Jails: []F2BJail{}, Config: loadF2BConfig(),
		Mail: installed("postfix") && installed("dovecot-core"), Web: len(webLogs()) > 0, Taken: []string{}}
	foreign, own := foreignF2B(f2bDir), writtenJails(f2bJail)
	st.Foreign = st.Installed && len(foreign) > 0 && !ownF2B(f2bConfigFile, f2bJail)
	if st.Foreign || st.Config.Beside {
		st.Taken = takenF2B(foreign)
	}
	if !st.Installed {
		return st, nil
	}
	out, err := run(ctx, 15*time.Second, "fail2ban-client", "status")
	if err != nil {
		return st, nil
	}
	st.Active = true
	var names []string
	for _, line := range strings.Split(string(out), "\n") {
		if _, list, ok := strings.Cut(line, "Jail list:"); ok {
			for _, n := range strings.Split(list, ",") {
				if n = strings.TrimSpace(n); n != "" {
					names = append(names, n)
				}
			}
		}
	}
	for _, n := range names {
		j := F2BJail{Name: n, Banned: []string{}}
		out, err := run(ctx, 15*time.Second, "fail2ban-client", "status", n)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(out), "\n") {
			k, v, ok := strings.Cut(line, ":")
			if !ok {
				continue
			}
			k = strings.Trim(k, " |`-")
			v = strings.TrimSpace(v)
			switch k {
			case "Total failed":
				j.Failed, _ = strconv.Atoi(v)
			case "Total banned":
				j.Total, _ = strconv.Atoi(v)
			case "Banned IP list":
				for _, ip := range strings.Fields(v) {
					if _, err := netip.ParseAddr(ip); err == nil {
						j.Banned = append(j.Banned, ip)
					}
				}
			}
		}
		if j.Own = own[n]; !j.Own {
			j.File = foreign[n]
			for k, dst := range map[string]*int{"maxretry": &j.MaxRetry, "findtime": &j.FindTime, "bantime": &j.BanTime} {
				if out, err := run(ctx, 15*time.Second, "fail2ban-client", "get", n, k); err == nil {
					*dst, _ = strconv.Atoi(strings.TrimSpace(string(out)))
				}
			}
		}
		st.Jails = append(st.Jails, j)
	}
	return st, nil
}

func handleF2BUnban(ctx context.Context, params json.RawMessage) (any, error) {
	var in struct {
		IP string `json:"ip"`
	}
	if err := decode(params, &in); err != nil {
		return nil, err
	}
	a, err := netip.ParseAddr(in.IP)
	if err != nil {
		return nil, errors.New("bad address")
	}
	if out, err := run(ctx, 30*time.Second, "fail2ban-client", "unban", a.String()); err != nil {
		return nil, fmt.Errorf("unban: %v %s", err, strings.TrimSpace(string(out)))
	}
	return nil, nil
}
