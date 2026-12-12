// Package buildinfo carries values stamped in at build time.
package buildinfo

// Product name, kept in one place so the panel can be renamed easily.
const (
	Name    = "SOVA"
	Command = "sova"
)

// Version is set with -ldflags "-X sova/internal/buildinfo.Version=…".
var Version = "dev"

// Repo is the GitHub repository releases and updates come from
// (-ldflags "-X sova/internal/buildinfo.Repo=…"; SOVA_REPO overrides it at run time).
var Repo = "https://github.com/ozimstudioua/sova"
