package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"time"

	"sova/internal/update"
)

// Updating SOVA from the panel. The update runs as its own transient unit,
// sova-update, because install.sh restarts both the agent and the panel.

const (
	updateUnit = "sova-update"
	updateLog  = "/var/log/sova-update.log"
)

type UpdateStartParams struct {
	Version string `json:"version"`
}

type UpdateStatus struct {
	Running bool   `json:"running"`
	Result  string `json:"result"` // "", ok, failed
	Log     string `json:"log"`
	At      int64  `json:"at"` // log modification time, unix seconds
}

func updateRunning(ctx context.Context) bool {
	out, _ := run(ctx, 10*time.Second, "systemctl", "is-active", updateUnit+".service")
	s := strings.TrimSpace(string(out))
	return s == "active" || s == "activating"
}

func handleUpdateStart(ctx context.Context, raw json.RawMessage) (any, error) {
	var p UpdateStartParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if !update.ValidVersion(p.Version) {
		return nil, errors.New("bad version")
	}
	if updateRunning(ctx) {
		return nil, errors.New("an update is already running")
	}
	// systemd truncates existing files without changing their permissions.
	logFile, err := os.OpenFile(updateLog, os.O_WRONLY|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	err = logFile.Chmod(0o600)
	logFile.Close()
	if err != nil {
		return nil, err
	}
	_, _ = run(ctx, 10*time.Second, "systemctl", "reset-failed", updateUnit+".service")
	args := []string{"--unit=" + updateUnit, "--collect", "--quiet",
		"-p", "StandardOutput=truncate:" + updateLog, "-p", "StandardError=inherit"}
	if repo := os.Getenv("SOVA_REPO"); repo != "" {
		args = append(args, "--setenv=SOVA_REPO="+repo)
	}
	args = append(args, "/usr/local/bin/sova", "update", p.Version)
	if out, err := run(ctx, 30*time.Second, "systemd-run", args...); err != nil {
		return nil, fmt.Errorf("systemd-run: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil, nil
}

func handleUpdateStatus(ctx context.Context, _ json.RawMessage) (any, error) {
	st := UpdateStatus{Running: updateRunning(ctx)}
	b, err := os.ReadFile(updateLog)
	if err != nil {
		return st, nil
	}
	if fi, err := os.Stat(updateLog); err == nil {
		st.At = fi.ModTime().Unix()
	}
	if len(b) > 64<<10 {
		b = b[len(b)-64<<10:]
	}
	st.Log = string(b)
	if !st.Running {
		switch {
		case strings.Contains(st.Log, "UPDATE OK"):
			st.Result = "ok"
		case st.Log != "":
			st.Result = "failed"
		}
	}
	return st, nil
}
