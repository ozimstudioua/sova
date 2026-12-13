package panel

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"sova/internal/agent"
)

// Zone import: preview what a zone file, a zone transfer or the current
// public DNS holds, then add the chosen records or replace the zone's own.

// Names tried when the old provider allows no zone transfer.
var lookupHosts = []string{
	"www", "mail", "webmail", "smtp", "imap", "pop", "pop3", "mx", "mx1", "mx2", "email",
	"ftp", "autodiscover", "autoconfig", "api", "app", "admin", "panel", "blog", "shop", "store",
	"dev", "staging", "test", "beta", "m", "cdn", "static", "img", "media", "files", "vpn",
	"remote", "portal", "cloud", "support", "help", "docs", "status", "git", "crm", "news",
	"forum", "wiki", "my", "secure", "office", "calendar", "ns1", "ns2", "ns3", "ns4",
}

var lookupTXT = []string{
	"_dmarc", "_mta-sts", "_smtp._tls", "_domainkey",
	"default._domainkey", "sova._domainkey", "dkim._domainkey", "mail._domainkey", "google._domainkey",
	"selector1._domainkey", "selector2._domainkey", "k1._domainkey", "k2._domainkey", "s1._domainkey",
	"s2._domainkey", "mandrill._domainkey", "mxvault._domainkey", "zoho._domainkey",
}

var lookupSRV = []string{
	"_autodiscover._tcp", "_submission._tcp", "_submissions._tcp", "_imap._tcp", "_imaps._tcp",
	"_pop3._tcp", "_pop3s._tcp", "_caldav._tcp", "_caldavs._tcp", "_carddav._tcp", "_carddavs._tcp",
	"_sip._tls", "_sip._tcp", "_sip._udp", "_sipfederationtls._tcp", "_xmpp-client._tcp",
	"_xmpp-server._tcp", "_matrix._tcp", "_minecraft._tcp",
}

// wildcardProbe is a name nobody uses: an answer for it means a wildcard.
const wildcardProbe = "sova-wildcard-probe-7f3a"

func lookupNames() []string {
	n := []string{"@ A", "@ AAAA", "@ MX", "@ TXT", "@ CAA", "@ NS", wildcardProbe + " A", wildcardProbe + " AAAA", wildcardProbe + " CNAME"}
	for _, h := range lookupHosts {
		n = append(n, h+" A", h+" AAAA", h+" MX", h+" TXT")
	}
	for _, h := range lookupTXT {
		n = append(n, h+" TXT")
	}
	for _, h := range lookupSRV {
		n = append(n, h+" SRV")
	}
	return n
}

type importRecord struct {
	agent.DNSRecord
	Exists bool `json:"exists"` // the zone has this record already
	Ours   bool `json:"ours"`   // NS at the apex: this server's name servers stay
}

type importPreview struct {
	Records []importRecord        `json:"records"`
	Skipped []agent.SkippedRecord `json:"skipped"`
	Server  string                `json:"server,omitempty"`
}

func (s *Server) handleZoneImportPreview(w http.ResponseWriter, r *http.Request) {
	z, ok := s.zoneFor(w, r)
	if !ok {
		return
	}
	var in struct {
		Source string `json:"source"` // text | axfr | lookup
		Text   string `json:"text"`
		Server string `json:"server"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.Server = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(in.Server)), ".")
	text := in.Text
	var server string
	switch in.Source {
	case "text":
		if strings.TrimSpace(text) == "" {
			apiError(w, 400, "import_empty")
			return
		}
	case "axfr", "lookup":
		if in.Source == "axfr" && in.Server == "" {
			apiError(w, 400, "invalid_server")
			return
		}
		p := agent.DNSFetchParams{Zone: z.Name, Mode: in.Source, Server: in.Server}
		if in.Source == "lookup" {
			p.Names = lookupNames()
		}
		var res struct {
			Text   string `json:"text"`
			Server string `json:"server"`
		}
		if err := s.agent.CallTimeout(r.Context(), 4*time.Minute, "dns.fetch", p, &res); err != nil {
			apiError(w, 502, "import_fetch_failed", err.Error())
			return
		}
		text, server = res.Text, res.Server
	default:
		apiError(w, 400, "bad_request")
		return
	}
	recs, skipped := agent.ParseZoneText(text, z.Name)
	if in.Source == "lookup" {
		recs = foldWildcard(recs)
		// Lookups follow CNAMEs out of the zone; those answers are not records here.
		kept := skipped[:0]
		for _, sk := range skipped {
			if sk.Reason != agent.SkipOutside {
				kept = append(kept, sk)
			}
		}
		skipped = kept
	}
	have := map[agent.DNSRecord]bool{}
	for _, x := range s.zoneRecords(z.ID) {
		have[x.DNSRecord] = true
	}
	out := importPreview{Records: []importRecord{}, Skipped: skipped, Server: server}
	for _, rec := range recs {
		out.Records = append(out.Records, importRecord{DNSRecord: rec, Exists: have[sameTTL(rec, have)], Ours: rec.Type == "NS" && rec.Name == "@"})
	}
	if out.Skipped == nil {
		out.Skipped = []agent.SkippedRecord{}
	}
	writeJSON(w, 200, out)
}

// sameTTL returns rec with the TTL of an equal record the zone has, if any:
// a record differing only in TTL is not worth a second copy.
func sameTTL(rec agent.DNSRecord, have map[agent.DNSRecord]bool) agent.DNSRecord {
	for h := range have {
		x := h
		x.TTL = rec.TTL
		if x == rec {
			return h
		}
	}
	return rec
}

// foldWildcard turns the probe's answers into "*" records and drops looked-up
// names whose answers are exactly the wildcard's: the same types, and for
// each type the same set of values. A host with one of two wildcard
// addresses is a record of its own.
func foldWildcard(recs []agent.DNSRecord) []agent.DNSRecord {
	set := func(list []agent.DNSRecord) map[string]map[string]bool {
		m := map[string]map[string]bool{}
		for _, r := range list {
			if m[r.Type] == nil {
				m[r.Type] = map[string]bool{}
			}
			m[r.Type][r.Value] = true
		}
		return m
	}
	same := func(a, b map[string]map[string]bool) bool {
		if len(a) != len(b) {
			return false
		}
		for t, va := range a {
			vb := b[t]
			if len(va) != len(vb) {
				return false
			}
			for v := range va {
				if !vb[v] {
					return false
				}
			}
		}
		return true
	}
	var out, wildList []agent.DNSRecord
	for _, r := range recs {
		if r.Name == wildcardProbe {
			r.Name = "*"
			wildList = append(wildList, r)
			out = append(out, r)
		}
	}
	wild := set(wildList)
	byName := map[string][]agent.DNSRecord{}
	var order []string
	for _, r := range recs {
		if r.Name == wildcardProbe {
			continue
		}
		if _, ok := byName[r.Name]; !ok {
			order = append(order, r.Name)
		}
		byName[r.Name] = append(byName[r.Name], r)
	}
	for _, n := range order {
		if len(wild) > 0 && n != "@" && same(set(byName[n]), wild) {
			continue
		}
		out = append(out, byName[n]...)
	}
	return out
}

func (s *Server) handleZoneImport(w http.ResponseWriter, r *http.Request) {
	z, ok := s.zoneFor(w, r)
	if !ok {
		return
	}
	if z.Status == "deleting" {
		apiError(w, 409, "zone_busy")
		return
	}
	var in struct {
		Records []recordInput `json:"records"`
		Replace bool          `json:"replace"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if len(in.Records) == 0 || len(in.Records) > 5000 {
		apiError(w, 400, "import_empty")
		return
	}
	current := s.zoneRecords(z.ID)
	// Replacing keeps the apex NS and the addresses of in-zone name servers:
	// the zone must stay servable by this server.
	keep := func(x DNSRecord) bool {
		if x.ACME || !in.Replace {
			return true
		}
		if x.Type == "NS" && x.Name == "@" {
			return true
		}
		if x.Type == "A" || x.Type == "AAAA" {
			for _, n := range current {
				if n.Type == "NS" && n.Name == "@" && (n.Value == x.Name+"."+z.Name) {
					return true
				}
			}
		}
		return false
	}
	spec := &agent.DNSZoneSpec{Name: z.Name, Serial: 1, Hostmaster: "hostmaster." + z.Name}
	var drop []int64
	have := map[agent.DNSRecord]bool{}
	for _, x := range current {
		if keep(x) {
			spec.Records = append(spec.Records, x.DNSRecord)
			have[x.DNSRecord] = true
		} else {
			drop = append(drop, x.ID)
		}
	}
	var add []agent.DNSRecord
	for _, ri := range in.Records {
		rec := normRecord(ri, z.Name)
		if err := rec.Validate(); err != nil {
			apiError(w, 400, "invalid_record", err.Error())
			return
		}
		if have[sameTTL(rec, have)] {
			continue
		}
		have[rec] = true
		add = append(add, rec)
		spec.Records = append(spec.Records, rec)
	}
	if err := spec.Validate(); err != nil {
		apiError(w, 400, "invalid_record", err.Error())
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	defer tx.Rollback()
	for _, id := range drop {
		if _, err := tx.Exec(`DELETE FROM dns_records WHERE id = ?`, id); err != nil {
			apiError(w, 500, "internal")
			return
		}
	}
	for _, rec := range add {
		if _, err := tx.Exec(`INSERT INTO dns_records (zone_id, name, type, ttl, priority, weight, port, value) VALUES (?,?,?,?,?,?,?,?)`,
			z.ID, rec.Name, rec.Type, rec.TTL, rec.Priority, rec.Weight, rec.Port, rec.Value); err != nil {
			apiError(w, 500, "internal")
			return
		}
	}
	if err := queueZoneTx(tx, z.ID, userFrom(r), z.Name); err != nil {
		apiError(w, 500, "internal")
		return
	}
	if err := tx.Commit(); err != nil {
		apiError(w, 500, "internal")
		return
	}
	u := userFrom(r)
	s.wakeFor("dns.apply")
	s.audit(r, u, "dns.zone_import", z.Name, true, fmt.Sprintf("added %d, removed %d", len(add), len(drop)))
	writeJSON(w, 200, map[string]int{"added": len(add), "removed": len(drop)})
}
