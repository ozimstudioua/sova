package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

// Zone import: records come from a pasted zone file, a zone transfer or
// lookups of common names, all in master file syntax (dig prints it too).

// SkippedRecord is a line the parser could not take, with the reason.
type SkippedRecord struct {
	Line   string `json:"line"`
	Reason string `json:"reason"`
}

// Reasons the importer gives; the panel translates them.
const (
	SkipUnsupported = "unsupported_type"
	SkipOutside     = "outside_zone"
	SkipInvalid     = "invalid"
	SkipDirective   = "directive"
	SkipACME        = "acme"
)

// ParseZoneText reads master file text for zone (lowercase, no final dot).
// SOA records are dropped silently: the panel writes its own.
func ParseZoneText(text, zone string) ([]DNSRecord, []SkippedRecord) {
	zone = strings.TrimSuffix(strings.ToLower(zone), ".")
	origin := zone + "."
	defTTL := 0
	owner := origin
	var recs []DNSRecord
	var skipped []SkippedRecord
	seen := map[DNSRecord]bool{}

	for _, ent := range zoneEntries(text) {
		toks, raw, indented := ent.toks, ent.raw, ent.indented
		if len(toks) == 0 {
			continue
		}
		skip := func(reason string) { skipped = append(skipped, SkippedRecord{Line: raw, Reason: reason}) }
		if d := strings.ToUpper(toks[0].s); strings.HasPrefix(d, "$") && !toks[0].quoted {
			switch {
			case d == "$ORIGIN" && len(toks) > 1:
				origin = absName(strings.ToLower(toks[1].s), origin)
			case d == "$TTL" && len(toks) > 1:
				if v, ok := parseTTL(toks[1].s); ok {
					defTTL = v
				}
			default:
				skip(SkipDirective)
			}
			continue
		}
		i := 0
		if !indented {
			owner = absName(strings.ToLower(toks[0].s), origin)
			i = 1
		}
		ttl := -1
		for ; i < len(toks); i++ {
			u := strings.ToUpper(toks[i].s)
			if u == "IN" || u == "CH" || u == "HS" || u == "CS" {
				continue
			}
			if v, ok := parseTTL(toks[i].s); ok && ttl < 0 {
				ttl = v
				continue
			}
			break
		}
		if i >= len(toks) {
			skip(SkipInvalid)
			continue
		}
		typ := strings.ToUpper(toks[i].s)
		data := toks[i+1:]
		if dnssecTypes[typ] {
			continue // signatures and keys: this server signs zones itself
		}
		if typ == "SOA" {
			if defTTL == 0 && len(data) >= 7 {
				if v, ok := parseTTL(data[6].s); ok {
					defTTL = v
				}
			}
			continue
		}
		if ttl < 0 {
			ttl = defTTL
		}
		if ttl <= 0 {
			ttl = 3600
		}
		ttl = max(60, min(ttl, 604800))

		var name string
		switch {
		case owner == zone+".":
			name = "@"
		case strings.HasSuffix(owner, "."+zone+"."):
			name = strings.TrimSuffix(owner, "."+zone+".")
		default:
			skip(SkipOutside)
			continue
		}
		if name == "_acme-challenge" || strings.HasPrefix(name, "_acme-challenge.") {
			skip(SkipACME)
			continue
		}
		r := DNSRecord{Name: name, Type: typ, TTL: ttl}
		host := func(t tok) string {
			h := absName(strings.ToLower(t.s), origin)
			if h == zone+"." {
				return "@"
			}
			return strings.TrimSuffix(h, ".")
		}
		num := func(t tok) (int, bool) {
			n, err := strconv.Atoi(t.s)
			return n, err == nil
		}
		ok := true
		switch typ {
		case "A", "AAAA":
			ok = len(data) == 1
			if ok {
				r.Value = data[0].s
			}
		case "CNAME", "NS":
			ok = len(data) == 1
			if ok {
				r.Value = host(data[0])
			}
		case "MX":
			ok = len(data) == 2
			if ok {
				r.Priority, ok = num(data[0])
				r.Value = host(data[1])
			}
		case "SRV":
			ok = len(data) == 4
			if ok {
				var ok1, ok2, ok3 bool
				r.Priority, ok1 = num(data[0])
				r.Weight, ok2 = num(data[1])
				r.Port, ok3 = num(data[2])
				ok = ok1 && ok2 && ok3
				r.Value = "."
				if data[3].s != "." {
					r.Value = host(data[3])
				}
			}
		case "TXT", "SPF":
			r.Type = "TXT"
			var b strings.Builder
			for _, t := range data {
				b.WriteString(t.s)
			}
			r.Value = b.String()
			ok = len(data) > 0
		case "CAA":
			ok = len(data) == 3
			if ok {
				r.Priority, ok = num(data[0])
				r.Value = strings.ToLower(data[1].s) + " " + data[2].s
			}
		default:
			skip(SkipUnsupported)
			continue
		}
		if !ok || r.Validate() != nil {
			skip(SkipInvalid)
			continue
		}
		if !seen[r] {
			seen[r] = true
			recs = append(recs, r)
		}
	}
	return recs, skipped
}

var dnssecTypes = map[string]bool{"RRSIG": true, "NSEC": true, "NSEC3": true, "NSEC3PARAM": true, "DNSKEY": true, "CDS": true, "CDNSKEY": true, "TYPE65534": true}

// absName resolves a name against the origin; the result ends with a dot.
func absName(n, origin string) string {
	switch {
	case n == "@":
		return origin
	case strings.HasSuffix(n, "."):
		return n
	case origin == ".":
		return n + "."
	}
	return n + "." + origin
}

// parseTTL takes seconds or BIND units: 3600, 1h, 1h30m, 2W.
func parseTTL(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	if n, err := strconv.Atoi(s); err == nil {
		return n, n >= 0
	}
	total, cur, digits := 0, 0, false
	for _, c := range strings.ToLower(s) {
		switch {
		case c >= '0' && c <= '9':
			cur = cur*10 + int(c-'0')
			digits = true
			if cur > 1<<30 {
				return 0, false
			}
		case digits && strings.ContainsRune("smhdw", c):
			total += cur * map[rune]int{'s': 1, 'm': 60, 'h': 3600, 'd': 86400, 'w': 604800}[c]
			cur, digits = 0, false
		default:
			return 0, false
		}
	}
	if digits {
		return 0, false
	}
	return total, true
}

type tok struct {
	s      string
	quoted bool
}

type zoneEntry struct {
	toks     []tok
	raw      string
	indented bool
}

// zoneEntries splits text into logical entries: comments removed,
// parentheses joined, quoted strings kept whole with escapes resolved.
func zoneEntries(text string) []zoneEntry {
	var out []zoneEntry
	var cur zoneEntry
	var raw []string
	depth := 0
	flush := func() {
		if len(cur.toks) > 0 {
			cur.raw = strings.Join(raw, " ")
			if len(cur.raw) > 200 {
				cur.raw = cur.raw[:200] + "…"
			}
			out = append(out, cur)
		}
		cur = zoneEntry{}
		raw = nil
	}
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r", ""), "\n") {
		if depth == 0 {
			flush()
			cur.indented = len(line) > 0 && (line[0] == ' ' || line[0] == '\t')
		}
		if t := strings.TrimSpace(line); t != "" && !strings.HasPrefix(t, ";") {
			raw = append(raw, t)
		}
		i := 0
		for i < len(line) {
			c := line[i]
			switch {
			case c == ';':
				i = len(line)
			case c == ' ' || c == '\t':
				i++
			case c == '(':
				depth++
				i++
			case c == ')':
				if depth > 0 {
					depth--
				}
				i++
			case c == '"':
				var b strings.Builder
				i++
				for i < len(line) && line[i] != '"' {
					i += unescape(line, i, &b)
				}
				i++
				cur.toks = append(cur.toks, tok{s: b.String(), quoted: true})
			default:
				var b strings.Builder
				for i < len(line) && !strings.ContainsRune(" \t;()\"", rune(line[i])) {
					i += unescape(line, i, &b)
				}
				cur.toks = append(cur.toks, tok{s: b.String()})
			}
		}
	}
	flush()
	return out
}

// unescape writes one character at line[i] (\X or \DDD) and returns its length.
func unescape(line string, i int, b *strings.Builder) int {
	if line[i] != '\\' || i+1 >= len(line) {
		b.WriteByte(line[i])
		return 1
	}
	if i+3 < len(line) {
		if n, err := strconv.Atoi(line[i+1 : i+4]); err == nil && n < 256 {
			b.WriteByte(byte(n))
			return 4
		}
	}
	b.WriteByte(line[i+1])
	return 2
}

// ---------------------------------------------------------------- fetching

// DNSFetchParams asks for a zone's records from elsewhere: "axfr" from
// Server, or "lookup" of the given names (relative, "@" for the apex).
type DNSFetchParams struct {
	Zone   string   `json:"zone"`
	Mode   string   `json:"mode"`
	Server string   `json:"server"`
	Names  []string `json:"names"` // "name TYPE"
}

func handleDNSFetch(ctx context.Context, params json.RawMessage) (any, error) {
	var p DNSFetchParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if !ValidZoneName(p.Zone) {
		return nil, errors.New("invalid zone name")
	}
	if p.Server != "" && (!ValidHostTarget(p.Server) || p.Server == "@") && !isIP(p.Server) {
		return nil, errors.New("invalid server")
	}
	args := []string{"+noall", "+answer", "+time=4", "+tries=2"}
	switch p.Mode {
	case "axfr":
		if p.Server == "" {
			return nil, errors.New("a server is needed for a zone transfer")
		}
		args = append(args, "@"+p.Server, "AXFR", p.Zone)
		out, err := run(ctx, 2*time.Minute, "dig", args...)
		text := string(out)
		if err != nil || strings.Contains(text, "Transfer failed") || !strings.Contains(text, "SOA") {
			return nil, fmt.Errorf("zone transfer refused or failed: %s", firstLine(text))
		}
		return map[string]any{"text": text, "server": p.Server}, nil
	case "lookup":
		if len(p.Names) == 0 || len(p.Names) > 400 {
			return nil, errors.New("invalid name list")
		}
		server := p.Server
		if server == "" {
			// Ask the zone's own name servers, so caches do not matter.
			out, _ := run(ctx, 20*time.Second, "dig", "+short", "+time=3", "+tries=2", "NS", p.Zone, "@1.1.1.1")
			for _, l := range strings.Fields(string(out)) {
				if h := strings.TrimSuffix(l, "."); ValidHostTarget(h) {
					server = h
					break
				}
			}
		}
		if server == "" {
			server = "1.1.1.1"
		} else {
			args = append(args, "+norecurse")
		}
		args = append(args, "@"+server)
		for _, n := range p.Names {
			f := strings.Fields(n)
			if len(f) != 2 || !validRecordName(f[0]) || !lookupTypes[f[1]] {
				return nil, errors.New("invalid name list")
			}
			q := p.Zone
			if f[0] != "@" {
				q = f[0] + "." + p.Zone
			}
			args = append(args, q, f[1])
		}
		out, err := run(ctx, 3*time.Minute, "dig", args...)
		if err != nil && len(out) == 0 {
			return nil, fmt.Errorf("lookup failed: %s", firstLine(string(out)))
		}
		return map[string]any{"text": string(out), "server": server}, nil
	}
	return nil, errors.New("invalid mode")
}

var lookupTypes = map[string]bool{"A": true, "AAAA": true, "CNAME": true, "MX": true, "TXT": true, "SRV": true, "CAA": true, "NS": true}

func isIP(s string) bool { return net.ParseIP(s) != nil }

func firstLine(s string) string {
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(strings.TrimLeft(l, "; ")); l != "" {
			return l
		}
	}
	return "no answer"
}
