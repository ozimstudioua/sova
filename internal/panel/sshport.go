package panel

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"sova/internal/agent"
)

// Changing the SSH port: "open" makes sshd listen on the current and a new
// port (the firewall lets both in), "keep" leaves one of the two. Between
// them the administrator checks a login on the new port.

func joinPorts(ps []int) string {
	var s []string
	for _, p := range ps {
		s = append(s, strconv.Itoa(p))
	}
	return strings.Join(s, ",")
}

// sshRules points the firewall's SSH rules at ports: the allow rules that
// name exactly the current SSH ports. With none such and the firewall on, a
// new rule lets them in, above all others.
func sshRules(rules []FWRule, cur, ports []int) (out []FWRule, changed []int, added bool) {
	want := normPortList(joinPorts(cur))
	for i, r := range rules {
		if r.Action == "allow" && (r.Proto == "tcp" || r.Proto == "both") && r.Source == "" && normPortList(r.Ports) == want {
			rules[i].Ports = joinPorts(ports)
			changed = append(changed, i)
		}
	}
	if len(changed) == 0 {
		rules = append([]FWRule{{Action: "allow", Proto: "tcp", Ports: joinPorts(ports), Comment: "SSH", Enabled: true}}, rules...)
		added = true
	}
	return rules, changed, added
}

func normPortList(s string) string {
	parts := strings.Split(strings.ReplaceAll(s, " ", ""), ",")
	slices.Sort(parts)
	return strings.Join(parts, ",")
}

func (s *Server) handleSSHPort(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Step string `json:"step"` // open | keep
		Port int    `json:"port"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Port < 1 || in.Port > 65535 {
		apiError(w, 400, "bad_request")
		return
	}
	cur := s.fwStatus(r.Context()).SSHPorts
	var ports []int
	switch in.Step {
	case "open":
		if len(cur) != 1 {
			apiError(w, 409, "ssh_port_pending")
			return
		}
		if cur[0] == in.Port {
			apiError(w, 400, "bad_request")
			return
		}
		if in.Port == s.panelPort() || in.Port == s.appsPort() || in.Port == 80 || in.Port == 443 {
			apiError(w, 400, "ssh_port_taken", strconv.Itoa(in.Port))
			return
		}
		ports = []int{cur[0], in.Port}
	case "keep":
		if !slices.Contains(cur, in.Port) || len(cur) < 2 {
			apiError(w, 400, "bad_request")
			return
		}
		ports = []int{in.Port}
	default:
		apiError(w, 400, "bad_request")
		return
	}

	st := s.fwSettings()
	before, ok := s.fwRulesFor(w)
	if !ok {
		return
	}
	rules, changed, added := sshRules(append([]FWRule(nil), before...), cur, ports)
	// Opening: the firewall first, so the new port is let in before sshd
	// listens there. Keeping one: sshd first, so the firewall never closes
	// the port a session may still use.
	applyFW := func() bool {
		if !st.Enabled {
			return true
		}
		return s.fwApply(w, r, st, rules)
	}
	if in.Step == "open" && !applyFW() {
		return
	}
	if err := s.agent.CallTimeout(r.Context(), 2*time.Minute, "ssh.port", agent.SSHPortParams{Ports: ports}, nil); err != nil {
		if in.Step == "open" && st.Enabled {
			_ = s.agent.Call(r.Context(), "firewall.apply", s.fwSpec(st, before), nil)
		}
		s.audit(r, userFrom(r), "ssh.port", joinPorts(ports), false, err.Error())
		apiError(w, 400, "ssh_port_failed", strings.TrimPrefix(err.Error(), "agent: "))
		return
	}
	if in.Step == "keep" && !applyFW() {
		return
	}
	for _, i := range changed {
		_, _ = s.db.Exec(`UPDATE firewall_rules SET ports = ? WHERE id = ?`, rules[i].Ports, rules[i].ID)
	}
	if added && st.Enabled {
		_, _ = s.db.Exec(`INSERT INTO firewall_rules (position, action, proto, ports, source, comment, enabled)
			VALUES ((SELECT COALESCE(MIN(position), 0) - 1 FROM firewall_rules), 'allow', 'tcp', ?, '', 'SSH', 1)`, rules[0].Ports)
	}
	s.audit(r, userFrom(r), "ssh.port", joinPorts(ports), true, in.Step)
	writeJSON(w, 200, map[string]any{"ports": ports, "confirm": st.Enabled})
}
