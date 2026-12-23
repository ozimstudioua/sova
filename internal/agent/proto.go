// Package agent implements the privileged side of SOVA.
//
// The panel runs as an unprivileged user and never executes privileged
// commands itself. Instead it asks the root agent over a unix socket to
// perform one of a fixed set of typed actions. Every action validates its
// own parameters and builds paths and command lines itself; the agent never
// accepts a path, a shell fragment or a unit name it did not derive or
// whitelist.
package agent

import (
	"encoding/json"
	"errors"
)

// DefaultSocket is where the agent listens.
const DefaultSocket = "/run/sova/agent.sock"

// PanelWebSocket is where the panel answers nginx for a site in "panel"
// mode: plain HTTP from nginx only (the folder lets in the panel user and
// nginx's group, nobody else).
const PanelWebSocket = "/run/sova-web/panel.sock"

// AntispamSocket is where the mail filter asks the panel about a doubtful
// letter. The agent makes its folder: the panel may write there and only the
// filter may look in.
const AntispamSocket = "/run/sova-antispam/ask.sock"

// Request is one call from the panel to the agent: one JSON line per connection.
type Request struct {
	Action string          `json:"action"`
	Params json.RawMessage `json:"params,omitempty"`
}

// Response answers a Request.
type Response struct {
	OK    bool            `json:"ok"`
	Error string          `json:"error,omitempty"`
	Data  json.RawMessage `json:"data,omitempty"`
}

// ErrUnavailable is returned by the client when the agent cannot be reached.
var ErrUnavailable = errors.New("agent unavailable")

// Service describes one systemd unit the panel may show and control.
type Service struct {
	Unit        string `json:"unit"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Active      string `json:"active"` // active, inactive, failed, activating, ...
	Sub         string `json:"sub"`    // running, dead, exited, ...
	Enabled     string `json:"enabled"`
	MainPID     int    `json:"main_pid"`
	MemoryBytes uint64 `json:"memory_bytes"`
	Since       string `json:"since"`
	Protected   bool   `json:"protected"` // SOVA's own units: restart only
}

// ServiceActionParams is the payload of the service.action call.
type ServiceActionParams struct {
	Unit   string `json:"unit"`
	Action string `json:"action"`
}
