package panel

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"sova/internal/agent"
)

func (s *Server) handleAddons(w http.ResponseWriter, r *http.Request) {
	var list []agent.AddonInfo
	if err := s.agent.CallTimeout(r.Context(), time.Minute, "addons.list", nil, &list); err != nil {
		apiError(w, 502, "agent_error", err.Error())
		return
	}
	writeJSON(w, 200, list)
}

// handleAddon installs (POST) or removes (DELETE) one add-on in a task.
func (s *Server) handleAddon(w http.ResponseWriter, r *http.Request) {
	p := agent.AddonParams{Key: r.PathValue("key"), Remove: r.Method == http.MethodDelete}
	var list []agent.AddonInfo
	if err := s.agent.CallTimeout(r.Context(), time.Minute, "addons.list", nil, &list); err != nil {
		apiError(w, 502, "agent_error", err.Error())
		return
	}
	var found *agent.AddonInfo
	for i := range list {
		if list[i].Key == p.Key {
			found = &list[i]
		}
	}
	if found == nil {
		apiError(w, 404, "not_found")
		return
	}
	if p.Remove && found.Locked != "" {
		apiError(w, 409, "addon_locked", found.Locked)
		return
	}
	u := userFrom(r)
	kind := "addon.install"
	if p.Remove {
		kind = "addon.remove"
	}
	id, _ := s.enqueue(kind, nil, u, p.Key, p)
	s.audit(r, u, kind, p.Key, true, "")
	writeJSON(w, 202, map[string]int64{"task_id": id})
}

func (s *Server) taskAddon(ctx context.Context, kind, params string, logf func(string, ...any)) error {
	var p agent.AddonParams
	if err := json.Unmarshal([]byte(params), &p); err != nil {
		return err
	}
	if kind == "addon.remove" {
		logf("removing %s", p.Key)
	} else {
		logf("installing %s", p.Key)
	}
	if err := s.agent.CallTimeout(ctx, 30*time.Minute, "addon", p, nil); err != nil {
		return err
	}
	if p.Key == "webp" && !p.Remove {
		s.wakeWebP() // sites that wait for it
	}
	logf("done")
	return nil
}
