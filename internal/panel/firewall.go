package panel

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"sova/internal/agent"
)

// Firewall (administrators only). Every change is applied at once; the agent
// rolls it back unless the browser confirms it can still reach the panel.

type FWSettings struct {
	Enabled bool   `json:"enabled"`
	Policy  string `json:"policy"`
}

type FWRule struct {
	ID      int64  `json:"id"`
	Action  string `json:"action"`
	Proto   string `json:"proto"`
	Ports   string `json:"ports"`
	Source  string `json:"source"`
	Comment string `json:"comment"`
	Enabled bool   `json:"enabled"`
	Hits    *int64 `json:"hits"`
}

func (s *Server) fwSettings() FWSettings {
	st := FWSettings{Policy: "drop"}
	s.getSetting("firewall", &st)
	return st
}

// fwRules reads every rule or fails: half a list applied or saved back
// would drop the rest, the panel's own access among them.
func (s *Server) fwRules() ([]FWRule, error) {
	rows, err := s.db.Query(`SELECT id, action, proto, ports, source, comment, enabled FROM firewall_rules ORDER BY position, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []FWRule{}
	for rows.Next() {
		var r FWRule
		if err := rows.Scan(&r.ID, &r.Action, &r.Proto, &r.Ports, &r.Source, &r.Comment, &r.Enabled); err != nil {
			return nil, err
		}
		list = append(list, r)
	}
	return list, rows.Err()
}

// fwRulesFor reads the rules for a request, answering a failure itself.
func (s *Server) fwRulesFor(w http.ResponseWriter) ([]FWRule, bool) {
	rules, err := s.fwRules()
	if err != nil {
		apiError(w, 500, "internal")
		return nil, false
	}
	return rules, true
}

func (s *Server) panelPort() int {
	_, p, _ := net.SplitHostPort(s.cfg.Listen)
	n, _ := strconv.Atoi(p)
	if n == 0 {
		n = 8888
	}
	return n
}

func (s *Server) fwSpec(st FWSettings, rules []FWRule) *agent.FWSpec {
	spec := &agent.FWSpec{Enabled: st.Enabled, Policy: st.Policy, Rules: []agent.FWRule{}}
	remote := s.remoteSettings()
	spec.DBRemote = remote.MySQL || remote.PgSQL
	for _, r := range rules {
		if r.Enabled {
			spec.Rules = append(spec.Rules, agent.FWRule{Action: r.Action, Proto: r.Proto, Ports: r.Ports, Source: r.Source})
		}
	}
	return spec
}

func (s *Server) fwStatus(ctx context.Context) agent.FWStatus {
	var st agent.FWStatus
	if err := s.agent.Call(ctx, "firewall.status", nil, &st); err != nil {
		st.SSHPorts = []int{22}
	}
	if len(st.SSHPorts) == 0 {
		st.SSHPorts = []int{22}
	}
	// Lists, never null: the page reads their length.
	if st.Conflicts == nil {
		st.Conflicts = []string{}
	}
	if st.Hits == nil {
		st.Hits = []int64{}
	}
	return st
}

// fwKeepsPanel: a set applied without a person in front of it (a service
// opening its port) must still have the rule that lets the panel in.
func (s *Server) fwKeepsPanel(rules []FWRule) bool {
	for _, r := range rules {
		if r.Enabled && r.Action == "allow" && r.Comment == "SOVA" {
			return true
		}
	}
	return false
}

// fwApply checks that the admin keeps access, then applies.
func (s *Server) fwApply(w http.ResponseWriter, r *http.Request, st FWSettings, rules []FWRule) bool {
	spec := s.fwSpec(st, rules)
	if ip, err := netip.ParseAddr(clientIP(r)); err == nil && !ip.IsLoopback() {
		if !spec.Allows(ip, "tcp", s.panelPort()) {
			apiError(w, 409, "fw_lockout", "panel:"+ip.String())
			return false
		}
		for _, p := range s.fwStatus(r.Context()).SSHPorts {
			if !spec.Allows(ip, "tcp", p) && r.URL.Query().Get("ssh_ok") != "1" {
				apiError(w, 409, "fw_lockout_ssh", ip.String())
				return false
			}
		}
	}
	spec.Confirm = st.Enabled
	if err := s.agent.Call(r.Context(), "firewall.apply", spec, nil); err != nil {
		apiError(w, 400, "fw_failed", strings.TrimPrefix(err.Error(), "agent: "))
		return false
	}
	return true
}

// fwInSync: the rules the agent saved are the ones set in the panel.
func (s *Server) fwInSync(st FWSettings, rules []FWRule, now agent.FWStatus) bool {
	want := ""
	if st.Enabled {
		script, err := s.fwSpec(st, rules).Render()
		if err != nil {
			return false
		}
		want = agent.RulesetHash(script)
	}
	return want == now.Applied
}

func (s *Server) handleFirewall(w http.ResponseWriter, r *http.Request) {
	st := s.fwSettings()
	rules, ok := s.fwRulesFor(w)
	if !ok {
		return
	}
	status := s.fwStatus(r.Context())
	i := 0
	for k := range rules {
		if rules[k].Enabled && st.Enabled {
			if i < len(status.Hits) {
				h := status.Hits[i]
				rules[k].Hits = &h
			}
			i++
		}
	}
	writeJSON(w, 200, map[string]any{"settings": st, "rules": rules, "status": status, "client_ip": clientIP(r), "panel_port": s.panelPort(),
		"in_sync": s.fwInSync(st, rules, status), "web_closed": s.webClosed(st, rules)})
}

// visitor is an address no rule names on purpose: what it gets is what an
// ordinary visitor of the sites gets.
var visitor = netip.MustParseAddr("192.0.2.1")

// webClosed: the firewall is on, there are sites, and a visitor cannot reach
// port 80 or 443.
func (s *Server) webClosed(st FWSettings, rules []FWRule) bool {
	if !st.Enabled {
		return false
	}
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM sites WHERE enabled = 1`).Scan(&n)
	if n == 0 {
		return false
	}
	spec := s.fwSpec(st, rules)
	return !spec.Allows(visitor, "tcp", 80) || !spec.Allows(visitor, "tcp", 443)
}

// handleFWOpenWeb puts "allow 80,443 from anywhere" first, above any rule
// that blocks them.
func (s *Server) handleFWOpenWeb(w http.ResponseWriter, r *http.Request) {
	in := FWRule{Action: "allow", Proto: "tcp", Ports: "80,443", Comment: "HTTP, HTTPS", Enabled: true}
	have, ok := s.fwRulesFor(w)
	if !ok {
		return
	}
	rules := append([]FWRule{in}, have...)
	st := s.fwSettings()
	if st.Enabled && !s.fwApply(w, r, st, rules) {
		return
	}
	_, _ = s.db.Exec(`INSERT INTO firewall_rules (position, action, proto, ports, source, comment, enabled)
		VALUES ((SELECT COALESCE(MIN(position), 0) - 1 FROM firewall_rules), 'allow', 'tcp', '80,443', '', ?, 1)`, in.Comment)
	s.audit(r, userFrom(r), "firewall.rule_create", "allow tcp 80,443 ", true, in.Comment)
	writeJSON(w, 200, map[string]any{"confirm": st.Enabled})
}

// defaultRules: what a fresh server needs to stay reachable.
func (s *Server) defaultRules(ctx context.Context) []FWRule {
	var ssh []string
	for _, p := range s.fwStatus(ctx).SSHPorts {
		ssh = append(ssh, strconv.Itoa(p))
	}
	list := []FWRule{
		{Action: "allow", Proto: "tcp", Ports: strings.Join(ssh, ","), Comment: "SSH", Enabled: true},
		{Action: "allow", Proto: "tcp", Ports: s.panelPorts(), Comment: "SOVA", Enabled: true},
		{Action: "allow", Proto: "tcp", Ports: "80,443", Comment: "HTTP, HTTPS", Enabled: true},
		{Action: "allow", Proto: "udp", Ports: "443", Comment: "HTTP/3", Enabled: true},
		{Action: "allow", Proto: "icmp", Comment: "ping", Enabled: true},
	}
	if s.dnsStatus(ctx).Installed {
		list = append(list, FWRule{Action: "allow", Proto: "both", Ports: "53", Comment: "DNS", Enabled: true})
	}
	if s.mailStatus(ctx).Installed {
		list = append(list, FWRule{Action: "allow", Proto: "tcp", Ports: mailPorts, Comment: "Mail", Enabled: true})
	}
	if s.ftpStatus(ctx).Installed {
		list = append(list, FWRule{Action: "allow", Proto: "tcp", Ports: "21," + agent.FTPPassive, Comment: "FTP", Enabled: true})
	}
	return list
}

func (s *Server) handleFirewallSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled *bool  `json:"enabled"`
		Policy  string `json:"policy"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Enabled == nil || (req.Policy != "drop" && req.Policy != "accept") {
		apiError(w, 400, "bad_request")
		return
	}
	in := FWSettings{Enabled: *req.Enabled, Policy: req.Policy}
	rules, ok := s.fwRulesFor(w)
	if !ok {
		return
	}
	var added []FWRule
	if in.Enabled && !s.fwSettings().Enabled {
		// Turning it on: what the server needs and no rule speaks about yet
		// (SSH, the panel, sites…) is let in; the admin's own rules stay as
		// they are and come first.
		added = missingRules(rules, s.defaultRules(r.Context()))
		rules = append(rules, added...)
	}
	if !s.fwApply(w, r, in, rules) {
		return
	}
	var last int
	_ = s.db.QueryRow(`SELECT COALESCE(MAX(position), 0) FROM firewall_rules`).Scan(&last)
	for i, x := range added {
		_, _ = s.db.Exec(`INSERT INTO firewall_rules (position, action, proto, ports, source, comment, enabled) VALUES (?,?,?,?,?,?,1)`,
			last+1+i, x.Action, x.Proto, x.Ports, x.Source, x.Comment)
	}
	_ = s.setSetting("firewall", in)
	action := "firewall.off"
	if in.Enabled {
		action = "firewall.on"
	}
	s.audit(r, userFrom(r), action, "", true, "policy="+in.Policy)
	writeJSON(w, 200, map[string]bool{"confirm": in.Enabled})
}

// missingRules returns the defaults whose ports no enabled allow rule
// mentions. A deny rule does not count: it stays above and still wins for
// what it blocks, but it must not stop the server's own ports from being
// let in (a "deny 80,443" once left SSH-only access to a web server).
func missingRules(have, defaults []FWRule) []FWRule {
	var out []FWRule
	for _, d := range defaults {
		protos := []string{d.Proto}
		if d.Proto == "both" {
			protos = []string{"tcp", "udp"}
		}
		ports := []int{0}
		if d.Proto != "icmp" {
			ports = ports[:0]
			ranges, _ := agent.ParsePorts(d.Ports)
			for _, pr := range ranges {
				ports = append(ports, pr.Lo())
			}
		}
		mentioned := false
		for _, h := range have {
			if !h.Enabled || h.Action != "allow" {
				continue
			}
			ar := agent.FWRule{Action: h.Action, Proto: h.Proto, Ports: h.Ports}
			for _, pr := range protos {
				for _, p := range ports {
					if ar.Covers(pr, p) {
						mentioned = true
					}
				}
			}
		}
		if !mentioned {
			out = append(out, d)
		}
	}
	return out
}

func normRule(x *FWRule) {
	x.Ports = strings.ReplaceAll(strings.TrimSpace(x.Ports), " ", "")
	x.Source = strings.TrimSpace(x.Source)
	x.Comment = strings.TrimSpace(x.Comment)
	if p, err := agent.ParseSource(x.Source); err == nil && x.Source != "" {
		if p.Bits() == p.Addr().BitLen() {
			x.Source = p.Addr().String()
		} else {
			x.Source = p.String()
		}
	}
}

func (s *Server) handleFWRuleSave(w http.ResponseWriter, r *http.Request) {
	var req struct {
		FWRule
		Enabled *bool `json:"enabled"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	in := req.FWRule
	if req.Enabled != nil {
		in.Enabled = *req.Enabled
	}
	normRule(&in)
	if err := (agent.FWRule{Action: in.Action, Proto: in.Proto, Ports: in.Ports, Source: in.Source}).Validate(); err != nil {
		apiError(w, 400, "fw_rule_invalid", err.Error())
		return
	}
	if len(in.Comment) > 100 {
		apiError(w, 400, "bad_request")
		return
	}
	rules, ok := s.fwRulesFor(w)
	if !ok {
		return
	}
	var id int64
	if v := r.PathValue("id"); v != "" {
		id, _ = strconv.ParseInt(v, 10, 64)
		found := false
		for i := range rules {
			if rules[i].ID == id {
				in.ID = id
				// An edit that omits enabled must not disable a live rule.
				if req.Enabled == nil {
					in.Enabled = rules[i].Enabled
				}
				rules[i] = in
				found = true
			}
		}
		if !found {
			apiError(w, 404, "not_found")
			return
		}
	} else if in.Action == "deny" {
		rules = append([]FWRule{in}, rules...) // blocks go first
	} else {
		rules = append(rules, in)
	}
	st := s.fwSettings()
	if st.Enabled && !s.fwApply(w, r, st, rules) {
		return
	}
	u := userFrom(r)
	desc := in.Action + " " + in.Proto + " " + in.Ports + " " + in.Source
	if id != 0 {
		_, _ = s.db.Exec(`UPDATE firewall_rules SET action=?, proto=?, ports=?, source=?, comment=?, enabled=? WHERE id=?`,
			in.Action, in.Proto, in.Ports, in.Source, in.Comment, in.Enabled, id)
		s.audit(r, u, "firewall.rule_update", desc, true, in.Comment)
	} else {
		pos := "(SELECT COALESCE(MAX(position), 0) + 1 FROM firewall_rules)"
		if in.Action == "deny" {
			pos = "(SELECT COALESCE(MIN(position), 0) - 1 FROM firewall_rules)"
		}
		res, err := s.db.Exec(`INSERT INTO firewall_rules (position, action, proto, ports, source, comment, enabled) VALUES (`+pos+`,?,?,?,?,?,?)`,
			in.Action, in.Proto, in.Ports, in.Source, in.Comment, in.Enabled)
		if err != nil {
			apiError(w, 500, "internal")
			return
		}
		id, _ = res.LastInsertId()
		s.audit(r, u, "firewall.rule_create", desc, true, in.Comment)
	}
	writeJSON(w, 200, map[string]any{"id": id, "confirm": st.Enabled})
}

func (s *Server) handleFWRuleDelete(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	rules, ok := s.fwRulesFor(w)
	if !ok {
		return
	}
	var kept []FWRule
	var gone *FWRule
	for i := range rules {
		if rules[i].ID == id {
			gone = &rules[i]
		} else {
			kept = append(kept, rules[i])
		}
	}
	if gone == nil {
		apiError(w, 404, "not_found")
		return
	}
	st := s.fwSettings()
	if st.Enabled && !s.fwApply(w, r, st, kept) {
		return
	}
	_, _ = s.db.Exec(`DELETE FROM firewall_rules WHERE id = ?`, id)
	s.audit(r, userFrom(r), "firewall.rule_delete", gone.Action+" "+gone.Proto+" "+gone.Ports+" "+gone.Source, true, gone.Comment)
	writeJSON(w, 200, map[string]any{"confirm": st.Enabled})
}

func (s *Server) handleFWOrder(w http.ResponseWriter, r *http.Request) {
	var in struct {
		IDs []int64 `json:"ids"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	rules, ok := s.fwRulesFor(w)
	if !ok {
		return
	}
	byID := map[int64]FWRule{}
	for _, x := range rules {
		byID[x.ID] = x
	}
	if len(in.IDs) != len(rules) {
		apiError(w, 400, "bad_request")
		return
	}
	var ordered []FWRule
	for _, id := range in.IDs {
		x, ok := byID[id]
		if !ok {
			apiError(w, 400, "bad_request")
			return
		}
		ordered = append(ordered, x)
		delete(byID, id)
	}
	st := s.fwSettings()
	if st.Enabled && !s.fwApply(w, r, st, ordered) {
		return
	}
	for i, x := range ordered {
		_, _ = s.db.Exec(`UPDATE firewall_rules SET position = ? WHERE id = ?`, i, x.ID)
	}
	s.audit(r, userFrom(r), "firewall.reorder", "", true, "")
	writeJSON(w, 200, map[string]any{"confirm": st.Enabled})
}

func (s *Server) handleFWConfirm(w http.ResponseWriter, r *http.Request) {
	if err := s.agent.Call(r.Context(), "firewall.confirm", nil, nil); err != nil {
		apiError(w, 409, "fw_not_pending", err.Error())
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// ---------------------------------------------------------------- Fail2Ban

func (s *Server) handleF2B(w http.ResponseWriter, r *http.Request) {
	var st agent.F2BStatus
	if err := s.agent.Call(r.Context(), "f2b.status", nil, &st); err != nil {
		apiError(w, 502, "agent_error", err.Error())
		return
	}
	writeJSON(w, 200, st)
}

func (s *Server) handleF2BInstall(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	var ignore []string
	if ip, err := netip.ParseAddr(clientIP(r)); err == nil && !ip.IsLoopback() {
		ignore = append(ignore, ip.String())
	}
	tid, qerr := s.enqueue("f2b.install", nil, u, "fail2ban", agent.F2BInstallParams{Ignore: ignore})
	if qerr != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, u, "f2b.install", "", true, "")
	writeJSON(w, 202, map[string]int64{"task_id": tid})
}

func (s *Server) handleF2BUnban(w http.ResponseWriter, r *http.Request) {
	var in struct {
		IP string `json:"ip"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if err := s.agent.Call(r.Context(), "f2b.unban", in, nil); err != nil {
		apiError(w, 400, "fw_failed", strings.TrimPrefix(err.Error(), "agent: "))
		return
	}
	s.audit(r, userFrom(r), "f2b.unban", in.IP, true, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleF2BConfig(w http.ResponseWriter, r *http.Request) {
	var in struct {
		agent.F2BConfig
		// Confirm: the administrator was told that rules of their own are there.
		Confirm bool `json:"confirm"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	c := in.F2BConfig
	if !in.Confirm {
		var st agent.F2BStatus
		if err := s.agent.Call(r.Context(), "f2b.status", nil, &st); err != nil {
			apiError(w, 502, "agent_error", err.Error())
			return
		}
		if st.Foreign {
			apiError(w, 409, "f2b_foreign")
			return
		}
	}
	if err := c.Validate(); err != nil {
		apiError(w, 400, "f2b_invalid", err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	if err := s.agent.CallTimeout(ctx, 2*time.Minute, "f2b.configure", c, nil); err != nil {
		apiError(w, 400, "fw_failed", strings.TrimPrefix(err.Error(), "agent: "))
		return
	}
	s.audit(r, userFrom(r), "f2b.configure", "", true, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// openFirewall adds an allow rule for a service just installed, unless the
// ports are already in a rule; an active firewall is updated at once.
func (s *Server) openFirewall(ctx context.Context, proto, ports, comment string, logf func(string, ...any)) {
	rules, err := s.fwRules()
	if err != nil {
		logf("firewall: the rules could not be read, %s %s not opened: %v", comment, ports, err)
		return
	}
	if len(rules) == 0 {
		return // the default rules, made when the firewall is turned on, include it
	}
	for _, r := range rules {
		if r.Ports == ports && r.Action == "allow" {
			return
		}
	}
	var pos int
	_ = s.db.QueryRow(`SELECT COALESCE(MAX(position), 0) + 1 FROM firewall_rules`).Scan(&pos)
	if _, err := s.db.Exec(`INSERT INTO firewall_rules (position, action, proto, ports, source, comment, enabled) VALUES (?,?,?,?,?,?,1)`,
		pos, "allow", proto, ports, "", comment); err != nil {
		return
	}
	if s.fwReapply(ctx, logf) {
		logf("firewall: opened %s %s", comment, ports)
	}
}

// fwReapply loads the saved rules without a person to confirm them; false:
// the firewall is off, or it could not be done.
func (s *Server) fwReapply(ctx context.Context, logf func(string, ...any)) bool {
	st := s.fwSettings()
	if !st.Enabled {
		return false
	}
	rules, err := s.fwRules()
	if err != nil || !s.fwKeepsPanel(rules) {
		logf("firewall: not applied, the rules could not be checked")
		return false
	}
	if err := s.agent.Call(ctx, "firewall.apply", s.fwSpec(st, rules), nil); err != nil {
		logf("firewall: %v", err)
		return false
	}
	// Confirm is false here. The agent already persisted the rules, and
	// a separate confirmation might accept a subsequent interactive edit.
	return true
}
