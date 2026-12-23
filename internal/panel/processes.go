package panel

import (
	"net/http"
	"strconv"
	"strings"

	"sova/internal/agent"
)

// The processes of the server, for the module's page of an administrator.
// The agent knows processes; whose they are in the panel is added here.

type processRow struct {
	agent.Process
	Domain string `json:"domain,omitempty"`
	Login  string `json:"login,omitempty"` // the panel's user
}

func (s *Server) processesAllowed(w http.ResponseWriter, r *http.Request) bool {
	if u := userFrom(r); !u.IsAdmin() || !s.moduleAllowed(u, "diskanalyzer") {
		apiError(w, 403, "forbidden")
		return false
	}
	return true
}

func processError(w http.ResponseWriter, err error) {
	if err.Error() == "process ended" {
		apiError(w, 409, "process_gone")
		return
	}
	apiError(w, http.StatusBadGateway, agentCode(err), err.Error())
}

func (s *Server) handleProcesses(w http.ResponseWriter, r *http.Request) {
	if !s.processesAllowed(w, r) {
		return
	}
	var in agent.Processes
	if err := s.agent.Call(r.Context(), "process.list", agent.ProcessesParams{Kernel: r.URL.Query().Get("kernel") == "1"}, &in); err != nil {
		processError(w, err)
		return
	}
	list, err := s.processRows(in.List)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	writeJSON(w, 200, struct {
		agent.Processes
		List []processRow `json:"list"`
	}{in, list})
}

// processRows adds whose the processes are.
func (s *Server) processRows(in []agent.Process) ([]processRow, error) {
	domains, logins := map[int64]string{}, map[string]string{}
	rows, err := s.db.Query(`SELECT id, domain, '' FROM sites
		UNION ALL SELECT 0, o.name, COALESCE(u.login, '') FROM sysusers o LEFT JOIN users u ON u.id = o.panel_user_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var name, login string
		if err := rows.Scan(&id, &name, &login); err != nil {
			return nil, err
		}
		if id != 0 {
			domains[id] = name
		} else {
			logins[name] = login
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	list := make([]processRow, 0, len(in))
	for _, p := range in {
		x := processRow{Process: p, Domain: domains[p.Site]}
		// A site owner's cron job or console runs outside the owner's slice.
		if _, ok := logins[x.User]; ok && x.Owner == "" && x.Docker == "" {
			x.Owner = x.User
			if x.Kind == "system" || x.Kind == "user" {
				x.Kind = "site"
			}
		}
		x.Login = logins[x.Owner]
		list = append(list, x)
	}
	return list, nil
}

func (s *Server) handleProcessInfo(w http.ResponseWriter, r *http.Request) {
	if !s.processesAllowed(w, r) {
		return
	}
	pid, err := strconv.Atoi(r.PathValue("pid"))
	start, err2 := strconv.ParseUint(r.URL.Query().Get("start"), 10, 64)
	if err != nil || err2 != nil || pid < 1 {
		apiError(w, 400, "bad_request")
		return
	}
	var out agent.ProcessInfo
	if err := s.agent.Call(r.Context(), "process.info", agent.ProcessRef{PID: pid, Start: start}, &out); err != nil {
		processError(w, err)
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleProcessAction(w http.ResponseWriter, r *http.Request) {
	if !s.processesAllowed(w, r) {
		return
	}
	var in agent.ProcessActionParams
	if !readJSON(w, r, &in) {
		return
	}
	switch in.Action {
	case "term", "kill", "stop", "cont", "slow", "normal":
	default:
		apiError(w, 400, "bad_request")
		return
	}
	if len(in.List) == 0 || len(in.List) > 200 {
		apiError(w, 400, "bad_request")
		return
	}
	for _, p := range in.List {
		if p.PID < 1 {
			apiError(w, 400, "bad_request")
			return
		}
	}
	var out agent.ProcessActionResult
	err := s.agent.Call(r.Context(), "process.action", in, &out)
	if err != nil || len(out.Done) > 0 {
		s.audit(r, userFrom(r), "process."+in.Action, clip(strings.Join(out.Done, ", "), 500), err == nil, errString(err))
	}
	if err != nil {
		processError(w, err)
		return
	}
	writeJSON(w, 200, out)
}
