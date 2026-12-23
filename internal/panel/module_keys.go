package panel

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"time"

	"sova/internal/update"
)

// moduleCall asks the module something of the panel's own accord or for a user.
func (s *Server) moduleCall(ctx context.Context, u *User, name, method, path string, in any, header http.Header) (int, []byte, error) {
	var body io.Reader
	switch v := in.(type) {
	case nil:
	case []byte:
		body = bytes.NewReader(v)
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return 0, nil, err
		}
		body = bytes.NewReader(b)
	}
	timeout := 30 * time.Second
	if (name == "siteaudit" || name == "dbdoctor") && path == "/analyze" {
		timeout = 90 * time.Second
	}
	if name == "siteaudit" && (path == "/fix/start" || path == "/fix/step") {
		timeout = 180 * time.Second
	}
	if name == "antispam" && (path == "/explain" || path == "/models") {
		timeout = 60 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, "http://module"+path, body)
	if err != nil {
		return 0, nil, err
	}
	for k, v := range header {
		req.Header[k] = v
	}
	if u == nil {
		u = &User{Role: "admin"}
	}
	_, license := s.license()
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Sova-License", license)
	req.Header.Set("X-Sova-Panel", s.panelID())
	req.Header.Set("X-Sova-Role", u.Role)
	req.Header.Set("X-Sova-User", strconv.FormatInt(u.ID, 10))
	req.Header.Set("X-Sova-Since", strconv.FormatInt(u.CreatedAt, 10))
	resp, err := moduleTransport(name).RoundTrip(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	most := int64(2 << 20)
	if name == "antispam" { // the policy of a server with thousands of mailboxes
		most = 32 << 20
	}
	out, err := io.ReadAll(io.LimitReader(resp.Body, most))
	return resp.StatusCode, out, err
}

// Only server-registered destinations may receive a key. The browser sees
// availability or a redacted config, even if a module echoes its input.
func (s *Server) borrowKey(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		u := userFrom(r)
		if !s.moduleAllowed(u, name) {
			apiError(w, 403, "forbidden")
			return
		}
		// Before 0.2.19 SOVA AI does not give its key away.
		ai, installed := installedModules()["ai"]
		available := installed && u.Impersonator == "" && s.moduleAllowed(u, "ai") && !update.Newer("0.2.19", ai.Version)
		var key struct {
			Provider string `json:"provider"`
			Model    string `json:"model"`
			Key      string `json:"key"`
		}
		if available {
			code, out, err := s.moduleCall(r.Context(), u, "ai", "GET", "/export-key", nil, http.Header{"X-Sova-Internal": {"1"}})
			available = err == nil && code == 200 && json.Unmarshal(out, &key) == nil && key.Key != "" && key.Model != "" && (key.Provider == "openai" || key.Provider == "anthropic")
		}
		if r.Method == http.MethodGet {
			writeJSON(w, 200, map[string]bool{"available": available})
			return
		}
		if !available {
			apiError(w, 409, "not_found")
			return
		}
		code, out, err := s.moduleCall(r.Context(), u, name, "PUT", "/config", key, nil)
		var cfg struct {
			Provider string          `json:"provider"`
			Model    string          `json:"model"`
			Keys     map[string]bool `json:"keys"`
			Ready    bool            `json:"ready"`
		}
		ok := err == nil && code == 200 && json.Unmarshal(out, &cfg) == nil && cfg.Ready && cfg.Model == key.Model && cfg.Provider == key.Provider
		s.audit(r, u, name+".key", "ai", ok, key.Provider)
		if !ok {
			apiError(w, 502, "module_down")
			return
		}
		cfg.Keys = map[string]bool{"openai": cfg.Keys["openai"], "anthropic": cfg.Keys["anthropic"]}
		writeJSON(w, 200, cfg)
	}
}
