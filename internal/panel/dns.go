package panel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"sova/internal/agent"
)

// ---- settings ----

func (s *Server) getSetting(key string, v any) bool {
	var raw string
	if s.db.QueryRow(`SELECT value FROM settings WHERE key = ?`, key).Scan(&raw) != nil {
		return false
	}
	return json.Unmarshal([]byte(raw), v) == nil
}

func (s *Server) setSetting(key string, v any) error {
	b, _ := json.Marshal(v)
	_, err := s.db.Exec(`INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, string(b))
	return err
}

// DNSSettings are the server-wide DNS defaults.
type DNSSettings struct {
	Nameservers []string `json:"nameservers"` // empty: ns1/ns2 inside each zone
	IP4         string   `json:"ip4"`         // the address sites resolve to
	IP6         string   `json:"ip6"`
	Secondaries []string `json:"secondaries"` // secondary servers allowed to transfer zones
}

func (s *Server) dnsSettings() DNSSettings {
	var d DNSSettings
	s.getSetting("dns", &d)
	if d.IP4 == "" && d.IP6 == "" {
		d.IP4, d.IP6 = detectIPs()
	}
	if d.Nameservers == nil {
		d.Nameservers = []string{}
	}
	if d.Secondaries == nil {
		d.Secondaries = []string{}
	}
	return d
}

// detectIPs picks the server's addresses, public ones first.
func detectIPs() (v4, v6 string) {
	addrs, _ := net.InterfaceAddrs()
	var priv4 string
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok || !ipn.IP.IsGlobalUnicast() {
			continue
		}
		ip := ipn.IP
		if ip.To4() != nil {
			if ip.IsPrivate() {
				if priv4 == "" {
					priv4 = ip.String()
				}
			} else if v4 == "" {
				v4 = ip.String()
			}
		} else if v6 == "" && !ip.IsPrivate() {
			v6 = ip.String()
		}
	}
	if v4 == "" {
		v4 = priv4
	}
	return
}

// ---- status ----

func (s *Server) dnsStatus(ctx context.Context) agent.DNSStatus {
	var st agent.DNSStatus
	_ = s.agent.Call(ctx, "dns.status", nil, &st)
	return st
}

// ---- zones ----

type Zone struct {
	ID        int64       `json:"id"`
	Name      string      `json:"name"`
	UserID    *int64      `json:"user_id"`
	Serial    int64       `json:"serial"`
	Status    string      `json:"status"`
	Error     string      `json:"error"`
	Records   int         `json:"records"`
	DNSSEC    string      `json:"dnssec"`
	UpdatedAt int64       `json:"updated_at"`
	List      []DNSRecord `json:"record_list,omitempty"`
}

type DNSRecord struct {
	ID int64 `json:"id"`
	agent.DNSRecord
	ACME bool `json:"acme"`
}

const zoneCols = `z.id, z.name, z.user_id, z.serial, z.status, z.error, z.updated_at, z.dnssec,
	(SELECT COUNT(*) FROM dns_records r WHERE r.zone_id = z.id AND r.acme = 0)`

func scanZone(row interface{ Scan(...any) error }) (*Zone, error) {
	var z Zone
	var uid sql.NullInt64
	if err := row.Scan(&z.ID, &z.Name, &uid, &z.Serial, &z.Status, &z.Error, &z.UpdatedAt, &z.DNSSEC, &z.Records); err != nil {
		return nil, err
	}
	if uid.Valid {
		z.UserID = &uid.Int64
	}
	return &z, nil
}

func (s *Server) zoneRecords(zoneID int64) []DNSRecord {
	rows, err := s.db.Query(`SELECT id, name, type, ttl, priority, weight, port, value, acme FROM dns_records WHERE zone_id = ? ORDER BY name = '@' DESC, name, type, priority, value`, zoneID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	list := []DNSRecord{}
	for rows.Next() {
		var r DNSRecord
		if rows.Scan(&r.ID, &r.Name, &r.Type, &r.TTL, &r.Priority, &r.Weight, &r.Port, &r.Value, &r.ACME) == nil {
			list = append(list, r)
		}
	}
	return list
}

// zoneSpec builds the agent's desired state; extra records are checked too.
func (s *Server) zoneSpec(z *Zone, serial uint32, extra ...agent.DNSRecord) *agent.DNSZoneSpec {
	spec, _ := s.zoneSpecChecked(z, serial, extra...)
	return spec
}

// zoneSpecChecked also says when the records could not all be read: a zone
// written from half of them would lose the rest.
func (s *Server) zoneSpecChecked(z *Zone, serial uint32, extra ...agent.DNSRecord) (*agent.DNSZoneSpec, error) {
	spec := &agent.DNSZoneSpec{Name: z.Name, Serial: serial, Hostmaster: "hostmaster." + z.Name, Secondaries: s.dnsSettings().Secondaries, DNSSEC: z.DNSSEC}
	rows, err := s.db.Query(`SELECT id, name, type, ttl, priority, weight, port, value, acme FROM dns_records WHERE zone_id = ? ORDER BY name = '@' DESC, name, type, priority, value`, z.ID)
	if err != nil {
		return spec, err
	}
	defer rows.Close()
	for rows.Next() {
		var r DNSRecord
		if err := rows.Scan(&r.ID, &r.Name, &r.Type, &r.TTL, &r.Priority, &r.Weight, &r.Port, &r.Value, &r.ACME); err != nil {
			return spec, err
		}
		spec.Records = append(spec.Records, r.DNSRecord)
	}
	if err := rows.Err(); err != nil {
		return spec, err
	}
	spec.Records = append(spec.Records, extra...)
	return spec, nil
}

func (s *Server) zoneFor(w http.ResponseWriter, r *http.Request) (*Zone, bool) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	z, err := scanZone(s.db.QueryRow(`SELECT `+zoneCols+` FROM dns_zones z WHERE z.id = ?`, id))
	u := userFrom(r)
	if err != nil || (!u.IsAdmin() && (z.UserID == nil || *z.UserID != u.ID)) {
		apiError(w, 404, "not_found")
		return nil, false
	}
	return z, true
}

// nextSerial follows the YYYYMMDDnn convention and always grows.
func nextSerial(old int64) uint32 {
	today := int64(time.Now().UTC().Year()*10000+int(time.Now().UTC().Month())*100+time.Now().UTC().Day()) * 100
	return uint32(max(old+1, today))
}

// zoneMu serialises zone applies done inside other tasks (ACME) with the worker.
var zoneMu sync.Mutex

func (s *Server) applyZone(ctx context.Context, zoneID int64, logf func(string, ...any)) error {
	zoneMu.Lock()
	defer zoneMu.Unlock()
	z, err := scanZone(s.db.QueryRow(`SELECT `+zoneCols+` FROM dns_zones z WHERE z.id = ?`, zoneID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	serial := nextSerial(z.Serial)
	spec, err := s.zoneSpecChecked(z, serial)
	if err != nil {
		return fmt.Errorf("reading the zone's records: %w", err)
	}
	// The serial is taken before it is published: a failed write after the
	// publish must not give the next, different version the same number.
	if _, err := s.db.Exec(`UPDATE dns_zones SET serial = ? WHERE id = ?`, serial, zoneID); err != nil {
		return fmt.Errorf("reserving the serial: %w", err)
	}
	var res struct{ Steps []string }
	if err := s.agent.CallTimeout(ctx, 5*time.Minute, "dns.apply", spec, &res); err != nil {
		_, _ = s.db.Exec(`UPDATE dns_zones SET status = 'error', error = ?, updated_at = unixepoch() WHERE id = ?`, err.Error(), zoneID)
		return err
	}
	for _, st := range res.Steps {
		logf("%s", st)
	}
	_, err = s.db.Exec(`UPDATE dns_zones SET serial = ?, status = 'active', error = '', updated_at = unixepoch() WHERE id = ? AND status <> 'deleting'`, serial, zoneID)
	return err
}

func queueZoneTx(tx *sql.Tx, zoneID int64, u *User, name string) error {
	res, err := tx.Exec("UPDATE dns_zones SET status='pending',updated_at=unixepoch() WHERE id=? AND name=? AND status<>'deleting'", zoneID, name)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errChanged
	}
	var queued bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM tasks WHERE kind='dns.apply' AND status='queued' AND target=? AND json_extract(params,'$.zone_id')=?)", name, zoneID).Scan(&queued); err != nil {
		return err
	}
	if queued {
		return nil
	}
	_, err = enqueueTx(tx, "dns.apply", nil, u, name, map[string]int64{"zone_id": zoneID})
	return err
}

func (s *Server) changeZone(id int64, u *User, name string, change func(*sql.Tx) error) error {
	err := s.inTx(func(tx *sql.Tx) error {
		if err := change(tx); err != nil {
			return err
		}
		return queueZoneTx(tx, id, u, name)
	})
	if err == nil {
		s.wakeFor("dns.apply")
	}
	return err
}

func (s *Server) templateRecords(zone string) []agent.DNSRecord {
	set := s.dnsSettings()
	var recs []agent.DNSRecord
	add := func(name, typ, value string) {
		recs = append(recs, agent.DNSRecord{Name: name, Type: typ, TTL: 3600, Value: value})
	}
	ns := set.Nameservers
	if len(ns) == 0 {
		ns = []string{"ns1." + zone, "ns2." + zone}
	}
	for _, n := range ns {
		add("@", "NS", n)
		if rel, ok := strings.CutSuffix(n, "."+zone); ok {
			if set.IP4 != "" {
				add(rel, "A", set.IP4)
			}
			if set.IP6 != "" {
				add(rel, "AAAA", set.IP6)
			}
		}
	}
	if set.IP4 != "" {
		add("@", "A", set.IP4)
	}
	if set.IP6 != "" {
		add("@", "AAAA", set.IP6)
	}
	add("www", "CNAME", "@")
	return recs
}

// createZone inserts a zone with its template and queues the apply.
func (s *Server) createZone(name string, owner any, u *User, template bool) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO dns_zones (name, user_id) VALUES (?, ?)`, name, owner)
	if err != nil {
		return 0, errZoneExists
	}
	id, _ := res.LastInsertId()
	recs := []agent.DNSRecord{}
	if template {
		recs = s.templateRecords(name)
	} else {
		for _, n := range s.templateRecords(name) {
			if n.Type == "NS" || (n.Type != "CNAME" && n.Name != "@") {
				recs = append(recs, n) // name servers and their addresses only
			}
		}
	}
	for _, r := range recs {
		if _, err := tx.Exec(`INSERT INTO dns_records (zone_id, name, type, ttl, priority, value) VALUES (?,?,?,?,?,?)`,
			id, r.Name, r.Type, r.TTL, r.Priority, r.Value); err != nil {
			return 0, err
		}
	}
	if err := queueZoneTx(tx, id, u, name); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	s.wakeFor("dns.apply")
	return id, nil
}

var errZoneExists = errors.New("zone exists")

// zoneOf finds the managed zone a host name belongs to (longest match) and
// the name relative to it ("@" for the apex).
func (s *Server) zoneOf(host string) (id int64, zone, rel string, ok bool) {
	rows, err := s.db.Query(`SELECT id, name FROM dns_zones WHERE status <> 'deleting'`)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var zid int64
		var zn string
		if rows.Scan(&zid, &zn) != nil {
			continue
		}
		if host == zn || strings.HasSuffix(host, "."+zn) {
			if len(zn) > len(zone) {
				id, zone, ok = zid, zn, true
			}
		}
	}
	if ok {
		rel = "@"
		if host != zone {
			rel = strings.TrimSuffix(host, "."+zone)
		}
	}
	return
}

// ---- API ----

func (s *Server) handleDNS(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	where, args := "", []any{}
	if !u.IsAdmin() {
		where, args = "WHERE z.user_id = ?", []any{u.ID}
	}
	rows, err := s.db.Query(`SELECT `+zoneCols+` FROM dns_zones z `+where+` ORDER BY z.name`, args...)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	zones := []*Zone{}
	for rows.Next() {
		if z, err := scanZone(rows); err == nil {
			zones = append(zones, z)
		}
	}
	rows.Close()
	out := map[string]any{"status": s.dnsStatus(r.Context()), "zones": zones}
	set := s.dnsSettings()
	if u.IsAdmin() {
		out["settings"] = set
	}
	ns := set.Nameservers
	out["nameservers"] = ns
	writeJSON(w, 200, out)
}

func (s *Server) handleDNSInstall(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	id, _ := s.enqueue("dns.install", nil, u, "BIND", nil)
	s.audit(r, u, "dns.install", "", true, "")
	writeJSON(w, 202, map[string]int64{"task_id": id})
}

func (s *Server) handleDNSSettings(w http.ResponseWriter, r *http.Request) {
	var in DNSSettings
	if !readJSON(w, r, &in) {
		return
	}
	clean := func(list []string, check func(string) bool) ([]string, bool) {
		out := []string{}
		for _, v := range list {
			v = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(v)), ".")
			if v == "" {
				continue
			}
			if !check(v) {
				return nil, false
			}
			if !slices.Contains(out, v) {
				out = append(out, v)
			}
		}
		return out, true
	}
	var ok bool
	if in.Nameservers, ok = clean(in.Nameservers, agent.ValidDomain); !ok || len(in.Nameservers) == 1 {
		apiError(w, 400, "invalid_nameservers")
		return
	}
	isIP := func(v string) bool { return net.ParseIP(v) != nil }
	if in.Secondaries, ok = clean(in.Secondaries, isIP); !ok {
		apiError(w, 400, "invalid_ip")
		return
	}
	in.IP4, in.IP6 = strings.TrimSpace(in.IP4), strings.TrimSpace(in.IP6)
	if ip := net.ParseIP(in.IP4); in.IP4 != "" && (ip == nil || ip.To4() == nil) {
		apiError(w, 400, "invalid_ip", in.IP4)
		return
	}
	if ip := net.ParseIP(in.IP6); in.IP6 != "" && (ip == nil || ip.To4() != nil) {
		apiError(w, 400, "invalid_ip", in.IP6)
		return
	}
	u := userFrom(r)
	err := s.inTx(func(tx *sql.Tx) error {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		if _, err = tx.Exec("INSERT INTO settings(key,value) VALUES('dns',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", string(data)); err != nil {
			return err
		}
		rows, err := tx.Query("SELECT id,name FROM dns_zones WHERE status<>'deleting'")
		if err != nil {
			return err
		}
		defer rows.Close()
		var zones []Zone
		for rows.Next() {
			var z Zone
			if err := rows.Scan(&z.ID, &z.Name); err != nil {
				return err
			}
			zones = append(zones, z)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, z := range zones {
			if err := queueZoneTx(tx, z.ID, u, z.Name); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.wakeFor("dns.apply")
	s.audit(r, u, "dns.settings", "", true, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleZoneCreate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name     string `json:"name"`
		Template bool   `json:"template"`
		UserID   int64  `json:"user_id"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.Name = normDomain(in.Name)
	if !agent.ValidZoneName(in.Name) {
		apiError(w, 400, "invalid_domain")
		return
	}
	if err := s.checkLimit(userFrom(r), "dns_zones"); err != nil {
		limitError(w, err)
		return
	}
	if !s.dnsStatus(r.Context()).Installed {
		apiError(w, 409, "dns_not_installed")
		return
	}
	u := userFrom(r)
	var owner any
	if u.IsAdmin() {
		if in.UserID > 0 {
			owner = in.UserID
		}
	} else {
		// Users manage zones of their own sites' domains.
		var n int
		_ = s.db.QueryRow(`SELECT COUNT(*)`+siteFrom+`WHERE u.panel_user_id = ? AND (s.domain = ?2 OR s.domain LIKE '%.' || ?2)`, u.ID, in.Name).Scan(&n)
		if n == 0 || !s.domainFree(u, in.Name) {
			apiError(w, 403, "zone_not_yours")
			return
		}
		owner = u.ID
	}
	id, err := s.createZone(in.Name, owner, u, in.Template)
	if errors.Is(err, errZoneExists) {
		apiError(w, 409, "zone_exists")
		return
	}
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, u, "dns.zone_create", in.Name, true, "")
	writeJSON(w, 201, map[string]int64{"id": id})
}

func (s *Server) handleZone(w http.ResponseWriter, r *http.Request) {
	z, ok := s.zoneFor(w, r)
	if !ok {
		return
	}
	z.List = s.zoneRecords(z.ID)
	set := s.dnsSettings()
	// What the registrar needs: the NS names, plus glue for names inside the zone.
	type glue struct {
		Name string   `json:"name"`
		IPs  []string `json:"ips"`
	}
	var ns []string
	var glues []glue
	for _, rec := range z.List {
		if rec.Type == "NS" && rec.Name == "@" {
			n := strings.TrimSuffix(rec.Value, ".")
			ns = append(ns, n)
			if rel, ok := strings.CutSuffix(n, "."+z.Name); ok {
				g := glue{Name: n}
				for _, a := range z.List {
					if a.Name == rel && (a.Type == "A" || a.Type == "AAAA") {
						g.IPs = append(g.IPs, a.Value)
					}
				}
				glues = append(glues, g)
			}
		}
	}
	out := map[string]any{"zone": z, "nameservers": ns, "glue": glues, "ip4": set.IP4, "ip6": set.IP6}
	if z.DNSSEC != "" {
		var st agent.DNSSECStatus
		if err := s.agent.Call(r.Context(), "dns.dnssec_status", agent.DNSRemoveParams{Name: z.Name}, &st); err == nil {
			out["dnssec"] = st
		}
	}
	writeJSON(w, 200, out)
}

// handleZoneDNSSEC turns signing on, or withdraws it: the zone stays signed
// with the "insecure" policy until resolvers forget the keys, so a DS left at
// the registrar for a while does not break the domain at once.
func (s *Server) handleZoneDNSSEC(w http.ResponseWriter, r *http.Request) {
	z, ok := s.zoneFor(w, r)
	if !ok {
		return
	}
	if z.Status == "deleting" {
		apiError(w, 409, "zone_busy")
		return
	}
	// The state wanted, not a step: the same request sent twice (an answer
	// lost) must not go on from "insecure" to off while a DS may still be
	// at the registrar.
	var in struct {
		Mode    *string `json:"mode"` // on | insecure | off
		Enabled *bool   `json:"enabled"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	var mode string
	switch {
	case in.Mode != nil && *in.Mode == "on", in.Mode == nil && in.Enabled != nil && *in.Enabled:
		mode = "on"
	case in.Mode != nil && *in.Mode == "insecure", in.Mode == nil && in.Enabled != nil:
		mode = "insecure"
		if z.DNSSEC == "" {
			mode = "" // already off: nothing to wind down
		}
	case in.Mode != nil && *in.Mode == "off":
		// Stop signing: only from "insecure", once the DS is gone.
		if z.DNSSEC == "on" {
			apiError(w, 409, "dnssec_not_insecure")
			return
		}
		mode = ""
	default:
		apiError(w, 400, "bad_request")
		return
	}
	if mode == z.DNSSEC {
		writeJSON(w, 200, map[string]string{"dnssec": mode})
		return
	}
	if err := s.changeZone(z.ID, userFrom(r), z.Name, func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE dns_zones SET dnssec=? WHERE id=?", mode, z.ID)
		return err
	}); err != nil {
		apiError(w, 500, "internal")
		return
	}
	u := userFrom(r)

	s.audit(r, u, "dns.dnssec", z.Name, true, mode)
	writeJSON(w, 200, map[string]string{"dnssec": mode})
}

func (s *Server) handleZoneDelete(w http.ResponseWriter, r *http.Request) {
	z, ok := s.zoneFor(w, r)
	if !ok {
		return
	}
	u := userFrom(r)
	if err := s.changeAndQueue("dns.remove", nil, u, z.Name, map[string]any{"zone_id": z.ID, "name": z.Name}, func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE dns_zones SET status='deleting' WHERE id=?", z.ID)
		return err
	}); err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, u, "dns.zone_delete", z.Name, true, "")
	writeJSON(w, 202, map[string]bool{"ok": true})
}

type recordInput struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	TTL      int    `json:"ttl"`
	Priority int    `json:"priority"`
	Weight   int    `json:"weight"`
	Port     int    `json:"port"`
	Value    string `json:"value"`
}

// normRecord tidies user input: names relative to the zone, lowercase hosts.
func normRecord(in recordInput, zone string) agent.DNSRecord {
	r := agent.DNSRecord{Type: strings.ToUpper(strings.TrimSpace(in.Type)), TTL: in.TTL, Priority: in.Priority, Weight: in.Weight, Port: in.Port, Value: strings.TrimSpace(in.Value)}
	n := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(in.Name)), ".")
	if n == "" || n == zone {
		n = "@"
	}
	n = strings.TrimSuffix(n, "."+zone)
	r.Name = n
	if r.TTL == 0 {
		r.TTL = 3600
	}
	switch r.Type {
	case "CNAME", "NS", "MX", "SRV":
		r.Value = strings.TrimSuffix(strings.ToLower(r.Value), ".")
		if r.Value == "" && r.Type == "SRV" {
			r.Value = "."
		}
	case "AAAA":
		if ip := net.ParseIP(r.Value); ip != nil {
			r.Value = ip.String()
		}
	case "TXT":
		// People paste values with the quotes from their provider's docs.
		if len(r.Value) >= 2 && strings.HasPrefix(r.Value, `"`) && strings.HasSuffix(r.Value, `"`) && !strings.Contains(r.Value[1:len(r.Value)-1], `"`) {
			r.Value = r.Value[1 : len(r.Value)-1]
		}
	case "CAA":
		r.Value = strings.Join(strings.Fields(strings.ReplaceAll(r.Value, `"`, " ")), " ")
	}
	return r
}

func (s *Server) handleRecordSave(w http.ResponseWriter, r *http.Request) {
	z, ok := s.zoneFor(w, r)
	if !ok {
		return
	}
	if z.Status == "deleting" {
		apiError(w, 409, "zone_busy")
		return
	}
	var in recordInput
	if !readJSON(w, r, &in) {
		return
	}
	rec := normRecord(in, z.Name)
	if err := rec.Validate(); err != nil {
		apiError(w, 400, "invalid_record", err.Error())
		return
	}
	var rid int64
	if v := r.PathValue("rid"); v != "" {
		rid, _ = strconv.ParseInt(v, 10, 64)
		var n int
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM dns_records WHERE id = ? AND zone_id = ? AND acme = 0`, rid, z.ID).Scan(&n)
		if n == 0 {
			apiError(w, 404, "not_found")
			return
		}
	}
	// Check the whole zone with the change, as BIND would.
	spec := &agent.DNSZoneSpec{Name: z.Name, Serial: 1, Hostmaster: "hostmaster." + z.Name}
	for _, x := range s.zoneRecords(z.ID) {
		if x.ID != rid {
			spec.Records = append(spec.Records, x.DNSRecord)
		}
	}
	for _, x := range spec.Records {
		if x == rec {
			apiError(w, 409, "record_exists")
			return
		}
	}
	spec.Records = append(spec.Records, rec)
	if err := spec.Validate(); err != nil {
		apiError(w, 400, "invalid_record", err.Error())
		return
	}
	err := s.changeZone(z.ID, userFrom(r), z.Name, func(tx *sql.Tx) error {
		var err error
		if rid > 0 {
			_, err = tx.Exec(`UPDATE dns_records SET name=?, type=?, ttl=?, priority=?, weight=?, port=?, value=? WHERE id = ?`,
				rec.Name, rec.Type, rec.TTL, rec.Priority, rec.Weight, rec.Port, rec.Value, rid)
		} else {
			var res sql.Result
			res, err = tx.Exec(`INSERT INTO dns_records (zone_id, name, type, ttl, priority, weight, port, value) VALUES (?,?,?,?,?,?,?,?)`,
				z.ID, rec.Name, rec.Type, rec.TTL, rec.Priority, rec.Weight, rec.Port, rec.Value)
			if err == nil {
				rid, _ = res.LastInsertId()
			}
		}
		return err
	})
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	u := userFrom(r)

	s.audit(r, u, "dns.record_save", z.Name, true, fmt.Sprintf("%s %s %s", rec.Name, rec.Type, rec.Value))
	writeJSON(w, 200, map[string]int64{"id": rid})
}

func (s *Server) handleRecordDelete(w http.ResponseWriter, r *http.Request) {
	z, ok := s.zoneFor(w, r)
	if !ok {
		return
	}
	rid, _ := strconv.ParseInt(r.PathValue("rid"), 10, 64)
	var name, typ, value string
	if s.db.QueryRow(`SELECT name, type, value FROM dns_records WHERE id = ? AND zone_id = ? AND acme = 0`, rid, z.ID).Scan(&name, &typ, &value) != nil {
		apiError(w, 404, "not_found")
		return
	}
	// Deleted and counted in one transaction: two deletes at once cannot
	// leave the zone without a name server.
	errLastNS := errors.New("last NS")
	err := s.inTx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DELETE FROM dns_records WHERE id = ?`, rid); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM dns_records WHERE zone_id = ? AND type = 'NS' AND name = '@'`, z.ID).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return errLastNS
		}
		return queueZoneTx(tx, z.ID, userFrom(r), z.Name)
	})
	if errors.Is(err, errLastNS) {
		apiError(w, 400, "invalid_record", "the zone needs at least one NS record at @")
		return
	}
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	u := userFrom(r)

	s.wakeFor("dns.apply")
	s.audit(r, u, "dns.record_delete", z.Name, true, fmt.Sprintf("%s %s %s", name, typ, value))
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// ---- tasks ----

func (s *Server) taskDNS(ctx context.Context, kind, params string, logf func(string, ...any)) error {
	var p struct {
		ZoneID int64  `json:"zone_id"`
		Name   string `json:"name"`
	}
	_ = json.Unmarshal([]byte(params), &p)
	switch kind {
	case "dns.install":
		logf("installing BIND")
		err := s.agent.CallTimeout(ctx, 30*time.Minute, "dns.install", nil, nil)
		if err == nil {
			// Zones created while BIND was missing get published now.
			rows, _ := s.db.Query(`SELECT id FROM dns_zones`)
			var ids []int64
			for rows != nil && rows.Next() {
				var id int64
				if rows.Scan(&id) == nil {
					ids = append(ids, id)
				}
			}
			if rows != nil {
				rows.Close()
			}
			for _, id := range ids {
				if err := s.applyZone(ctx, id, logf); err != nil {
					logf("zone %d: %v", id, err)
				}
			}
		}
		return err
	case "dns.apply":
		return s.applyZone(ctx, p.ZoneID, logf)
	case "dns.remove":
		if err := s.agent.CallTimeout(ctx, 5*time.Minute, "dns.remove", agent.DNSRemoveParams{Name: p.Name}, nil); err != nil {
			_, _ = s.db.Exec(`UPDATE dns_zones SET status = 'error', error = ? WHERE id = ?`, err.Error(), p.ZoneID)
			return err
		}
		_, err := s.db.Exec(`DELETE FROM dns_zones WHERE id = ?`, p.ZoneID)
		logf("zone %s removed", p.Name)
		return err
	}
	return fmt.Errorf("unknown task %q", kind)
}

// siteDNS publishes a new site: a zone of its own, or records in the
// managed zone it falls under. Errors are logged, never fatal for the site.
func (s *Server) siteDNS(x *Site, u *User) {
	set := s.dnsSettings()
	if zid, zone, rel, ok := s.zoneOf(x.Domain); ok {
		names := []string{rel}
		if x.WWW != "none" {
			if rel == "@" {
				names = append(names, "www")
			} else {
				names = append(names, "www."+rel)
			}
		}
		err := s.inTx(func(tx *sql.Tx) error {
			changed := false
			for _, n := range names {
				var c int
				if err := tx.QueryRow(`SELECT COUNT(*) FROM dns_records WHERE zone_id = ? AND name = ?`, zid, n).Scan(&c); err != nil {
					return err
				}
				if c > 0 {
					continue
				}
				if set.IP4 != "" {
					if _, err := tx.Exec(`INSERT INTO dns_records (zone_id, name, type, value) VALUES (?, ?, 'A', ?)`, zid, n, set.IP4); err != nil {
						return err
					}
					changed = true
				}
				if set.IP6 != "" {
					if _, err := tx.Exec(`INSERT INTO dns_records (zone_id, name, type, value) VALUES (?, ?, 'AAAA', ?)`, zid, n, set.IP6); err != nil {
						return err
					}
					changed = true
				}
			}
			if changed {
				return queueZoneTx(tx, zid, u, zone)
			}
			return nil
		})
		if err != nil {
			s.log.Error("site DNS", "err", err)
		} else {
			s.wakeFor("dns.apply")
		}
		return
	}
	var owner any
	if !u.IsAdmin() {
		if s.checkLimit(u, "dns_zones") != nil {
			return // the plan's zones are used up: the site works without one
		}
		owner = u.ID
	} else {
		var pid sql.NullInt64
		if s.db.QueryRow(`SELECT panel_user_id FROM sysusers WHERE id = ?`, x.OwnerID).Scan(&pid) == nil && pid.Valid {
			owner = pid.Int64
		}
	}
	if _, err := s.createZone(x.Domain, owner, u, true); err != nil && !errors.Is(err, errZoneExists) {
		s.log.Warn("site zone", "domain", x.Domain, "err", err)
	}
}
