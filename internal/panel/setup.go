package panel

import (
	"context"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"sova/internal/agent"
)

// The first-run tour: what a new server needs set for the panel to work
// well, step by step. Each step's state is read from the server as it is,
// so a step done elsewhere shows done here, and the tour resumes where the
// administrator stopped. A step may be skipped; the tour may be hidden for
// good.

type SetupState struct {
	Hidden  bool     `json:"hidden"`
	Step    string   `json:"step"`           // where the user was
	Skipped []string `json:"skipped"`        // steps left as they are on purpose
	Seen    []string `json:"seen,omitempty"` // steps that only tell, read
}

type setupCheck struct {
	Key   string `json:"key"`
	OK    bool   `json:"ok"`
	Value string `json:"value,omitempty"`
}

type setupStep struct {
	ID     string       `json:"id"`
	State  string       `json:"state"` // done | skipped | todo
	Checks []setupCheck `json:"checks"`
}

var setupSteps = []string{"server", "admin", "panel", "ssh", "firewall", "mail", "notify", "backups", "updates"}

// A client's tour: their own account and what they have here.
var userSetupSteps = []string{"account", "security", "notify_me", "sites", "mailboxes", "copies", "tools"}

// setupIDs: the steps of u's tour, those that apply to them now.
func (s *Server) setupIDs(u *User) []string {
	if u.IsAdmin() {
		return setupSteps
	}
	var out []string
	for _, id := range userSetupSteps {
		switch id {
		case "notify_me":
			if s.tg == nil || !s.tg.ready() {
				continue
			}
		case "mailboxes":
			var n int
			_ = s.db.QueryRow(`SELECT COUNT(*) FROM mail_domains WHERE user_id = ?`, u.ID).Scan(&n)
			if n == 0 {
				continue
			}
		}
		out = append(out, id)
	}
	return out
}

func setupKey(u *User) string {
	if u.IsAdmin() {
		return "setup"
	}
	return "setup.user." + strconv.FormatInt(u.ID, 10)
}

func (s *Server) setupState(u *User) SetupState {
	var st SetupState
	s.getSetting(setupKey(u), &st)
	if st.Skipped == nil {
		st.Skipped = []string{}
	}
	return st
}

func (s *Server) setupSteps(ctx context.Context, u *User) []setupStep {
	st := s.setupState(u)
	var out []setupStep
	for _, id := range s.setupIDs(u) {
		checks := s.setupChecks(ctx, id, u, st)
		state := "done"
		for _, c := range checks {
			if !c.OK {
				state = "todo"
			}
		}
		if state == "todo" && slices.Contains(st.Skipped, id) {
			state = "skipped"
		}
		out = append(out, setupStep{ID: id, State: state, Checks: checks})
	}
	return out
}

func (s *Server) setupChecks(ctx context.Context, id string, u *User, st SetupState) []setupCheck {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	c := func(key string, ok bool, v string) setupCheck { return setupCheck{key, ok, v} }
	switch id {
	case "server":
		var sys agent.SystemSettings
		if err := s.agent.Call(ctx, "system.settings", nil, &sys); err != nil {
			return []setupCheck{c("agent", false, "")}
		}
		utc := sys.Timezone == "" || sys.Timezone == "UTC" || sys.Timezone == "Etc/UTC"
		return []setupCheck{c("zone", !utc, sys.Timezone), c("ntp", sys.NTP, ""), c("hostname", strings.Contains(sys.Hostname, "."), sys.Hostname)}
	case "admin":
		var email string
		var totp bool
		_ = s.db.QueryRow(`SELECT email, totp_enabled FROM users WHERE id = ?`, u.ID).Scan(&email, &totp)
		return []setupCheck{c("email", email != "", email), c("totp", totp, "")}
	case "panel":
		var domain string
		var notAfter int64
		_ = s.db.QueryRow(`SELECT s.domain, COALESCE(c.not_after, 0) FROM sites s LEFT JOIN certificates c ON c.site_id = s.id
			WHERE s.mode = 'panel' AND s.trashed = 0 ORDER BY s.id LIMIT 1`).Scan(&domain, &notAfter)
		return []setupCheck{c("domain", domain != "", domain), c("cert", notAfter > time.Now().Unix(), "")}
	case "ssh":
		ports := s.fwStatus(ctx).SSHPorts
		moved := len(ports) == 1 && ports[0] != 22
		v := strings.Join(intsText(ports), ", ")
		return []setupCheck{c("port", moved, v)}
	case "firewall":
		// What the agent has loaded counts, not what the panel asked for.
		st := s.fwSettings()
		var now agent.FWStatus
		if err := s.agent.Call(ctx, "firewall.status", nil, &now); err != nil {
			return []setupCheck{c("agent", false, "")}
		}
		rules, err := s.fwRules()
		on := st.Enabled && now.Active
		out := []setupCheck{c("on", on, ""), c("panel", on && err == nil && s.fwKeepsPanel(rules), "")}
		if st.Enabled {
			out = append(out, c("sync", err == nil && s.fwInSync(st, rules, now), ""))
		}
		return out
	case "mail":
		if !s.mailStatus(ctx).Installed {
			return []setupCheck{c("installed", false, "")}
		}
		host := s.mailSettings().Hostname
		ip := s.dnsSettings().IP4
		a, ptr := false, false
		if host != "" && ip != "" {
			if ips, err := net.DefaultResolver.LookupHost(ctx, rooted(host)); err == nil {
				a = slices.Contains(ips, ip)
			}
			if names, err := net.DefaultResolver.LookupAddr(ctx, ip); err == nil {
				for _, n := range names {
					if strings.EqualFold(strings.TrimSuffix(n, "."), host) {
						ptr = true
					}
				}
			}
		}
		return []setupCheck{c("installed", true, ""), c("hostname", host != "", host), c("a", a, ip), c("ptr", ptr, ip)}
	case "notify":
		ready := s.tg != nil && s.tg.ready()
		var linked int
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM telegram_links WHERE user_id = ?`, u.ID).Scan(&linked)
		return []setupCheck{c("bot", ready, ""), c("linked", linked > 0, "")}
	case "backups":
		var plans, away int
		_ = s.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(CASE WHEN st.type <> 'local' THEN 1 ELSE 0 END), 0)
			FROM backup_plans p JOIN backup_storages st ON st.id = p.storage_id WHERE p.enabled = 1 AND p.user_id IS NULL`).Scan(&plans, &away)
		return []setupCheck{c("plan", plans > 0, ""), c("away", away > 0, "")}
	case "updates":
		os, ok := s.osUpdates()
		return []setupCheck{c("panel", s.updateSettings().Auto, ""), c("os", ok && os.Auto, "")}

	// ---- a client's
	case "account":
		var email string
		_ = s.db.QueryRow(`SELECT email FROM users WHERE id = ?`, u.ID).Scan(&email)
		return []setupCheck{c("email", email != "", email)}
	case "copies":
		// Their own plan, or the administrators' copies of what they have.
		var n int
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM backup_plans WHERE user_id = ? AND enabled = 1`, u.ID).Scan(&n)
		if n == 0 && s.clientBackups().See {
			_ = s.db.QueryRow(`SELECT COUNT(*) FROM backups WHERE user_id IS NULL AND status IN ('done', 'partial') AND created_at > unixepoch() - 8*86400 AND instr(items, ?) > 0`, s.userGenOf(u.ID)).Scan(&n)
		}
		return []setupCheck{c("copies", n > 0, "")}
	case "security":
		var totp bool
		_ = s.db.QueryRow(`SELECT totp_enabled FROM users WHERE id = ?`, u.ID).Scan(&totp)
		return []setupCheck{c("totp", totp, "")}
	case "notify_me":
		var linked int
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM telegram_links WHERE user_id = ?`, u.ID).Scan(&linked)
		return []setupCheck{c("linked", linked > 0, "")}
	case "sites":
		var sites, secure int
		_ = s.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(CASE WHEN c.not_after > unixepoch() THEN 1 ELSE 0 END), 0)
			FROM sites x JOIN sysusers o ON o.id = x.sysuser_id LEFT JOIN certificates c ON c.site_id = x.id
			WHERE o.panel_user_id = ? AND x.trashed = 0 AND x.staging_of IS NULL AND x.mode NOT IN ('redirect')`, u.ID).Scan(&sites, &secure)
		have := ""
		if sites > 0 {
			have = strconv.Itoa(sites)
		}
		return []setupCheck{c("have", sites > 0, have), c("https", sites > 0 && secure == sites, "")}
	case "mailboxes":
		var boxes int
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM mail_boxes b JOIN mail_domains d ON d.id = b.domain_id WHERE d.user_id = ?`, u.ID).Scan(&boxes)
		return []setupCheck{c("box", boxes > 0, "")}
	case "tools":
		return []setupCheck{c("seen", slices.Contains(st.Seen, "tools"), "")}
	}
	return nil
}

func intsText(v []int) []string {
	out := make([]string, len(v))
	for i, n := range v {
		out[i] = strconv.Itoa(n)
	}
	return out
}

func (s *Server) handleSetup(w http.ResponseWriter, r *http.Request) {
	st := s.setupState(userFrom(r))
	steps := s.setupSteps(r.Context(), userFrom(r))
	writeJSON(w, 200, map[string]any{"hidden": st.Hidden, "step": st.Step, "steps": steps})
}

// handleSetupSave remembers where the administrator is, a step skipped or
// taken back, and whether the tour is hidden.
func (s *Server) handleSetupSave(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Hidden *bool   `json:"hidden"`
		Step   *string `json:"step"`
		Skip   string  `json:"skip"`
		Unskip string  `json:"unskip"`
		Seen   string  `json:"seen"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	u := userFrom(r)
	ids := s.setupIDs(u)
	for _, id := range []string{in.Skip, in.Unskip, in.Seen} {
		if id != "" && !slices.Contains(ids, id) {
			apiError(w, 400, "bad_request")
			return
		}
	}
	if in.Step != nil && *in.Step != "" && *in.Step != "done" && !slices.Contains(ids, *in.Step) {
		apiError(w, 400, "bad_request")
		return
	}
	s.setupMu.Lock()
	st := s.setupState(u)
	if in.Hidden != nil {
		st.Hidden = *in.Hidden
	}
	if in.Step != nil {
		st.Step = *in.Step
	}
	if in.Skip != "" && !slices.Contains(st.Skipped, in.Skip) {
		st.Skipped = append(st.Skipped, in.Skip)
	}
	if in.Unskip != "" {
		st.Skipped = slices.DeleteFunc(st.Skipped, func(x string) bool { return x == in.Unskip })
	}
	if in.Seen != "" && !slices.Contains(st.Seen, in.Seen) {
		st.Seen = append(st.Seen, in.Seen)
	}
	err := s.setSetting(setupKey(u), st)
	s.setupMu.Unlock()
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.handleSetup(w, r)
}
