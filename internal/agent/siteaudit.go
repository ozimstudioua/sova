package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// The inspector receives captured resources, never credentials. Keep the
// browser separate from both the agent and the module's persistent service.
type InspectParams struct {
	Snapshot      json.RawMessage
	Click, Expect string
}

type BrowserView struct {
	Width             int
	Shot              string
	Overflow, Blocked int
	Errors            []string
	Check             string
}

type BrowserResult struct {
	Status string
	Views  []BrowserView
	Detail string `json:",omitempty"` // why it failed, for the administrator
}

func handleSiteInspect(ctx context.Context, raw json.RawMessage) (any, error) {
	var p InspectParams
	if len(raw) > 8<<20 || decode(raw, &p) != nil || len(p.Snapshot) == 0 || len(p.Click) > 250 || len(p.Expect) > 250 {
		return nil, errors.New("invalid inspection")
	}
	dir := filepath.Join(ModulesDir, "siteaudit")
	if m, err := ReadModule(dir); err != nil || m.Name != "siteaudit" {
		return nil, errors.New("module not installed")
	}
	have := false
	for _, file := range []string{"/usr/bin/chromium", "/usr/bin/google-chrome-stable", "/usr/bin/google-chrome"} {
		if _, err := os.Stat(file); err == nil {
			have = true
			break
		}
	}
	if !have {
		return BrowserResult{Status: "missing"}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 28*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "systemd-run", "--quiet", "--wait", "--pipe", "--collect",
		"--property=DynamicUser=yes", "--property=PrivateNetwork=yes", "--property=PrivateTmp=yes", "--property=PrivateDevices=yes",
		"--property=ProtectHome=yes", "--property=ProtectSystem=strict", "--property=ProtectProc=invisible",
		"--property=NoNewPrivileges=yes", "--property=CapabilityBoundingSet=",
		// An empty /run hides every socket in it. InaccessiblePaths=/run fails
		// (226/NAMESPACE) when Docker keeps its network namespaces mounted there.
		"--property=TemporaryFileSystem=/run:ro",
		"--property=RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK", "--property=MemoryMax=768M",
		// Threads count as tasks: Chrome runs well over 180 on a real page
		// and its zygote dies at the limit.
		"--property=RuntimeMaxSec=25s", "--property=TasksMax=600", filepath.Join(dir, "run"), "--inspect")
	cmd.Stdin = bytes.NewReader(raw)
	stderr := &limitedBuffer{max: 16 << 10}
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	b, err := io.ReadAll(io.LimitReader(stdout, 2<<20))
	stdout.Close()
	var views []BrowserView
	werr := cmd.Wait()
	if werr != nil || err != nil || json.Unmarshal(b, &views) != nil || len(views) != 2 {
		detail := strings.TrimSpace(lastLines(stderr.String(), 1))
		detail = detail[:min(len(detail), 300)]
		switch {
		case ctx.Err() != nil:
			detail = "timeout"
		case detail == "" && werr != nil:
			detail = werr.Error()
		}
		return BrowserResult{Status: "failed", Detail: detail}, nil
	}
	return BrowserResult{Status: "ok", Views: views}, nil
}
