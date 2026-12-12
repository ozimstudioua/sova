package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The SSH port is changed in two steps so nobody is locked out: first sshd
// listens on the old and the new port, then, once a login on the new one
// worked, the old one is closed. The ports live in a drop-in of our own; a
// Port line in the main sshd_config is commented out (ports add up there).

const (
	sshPortDropIn = "/etc/ssh/sshd_config.d/05-sova-port.conf"
	sshdConfig    = "/etc/ssh/sshd_config"
)

type SSHPortParams struct {
	Ports []int `json:"ports"` // what sshd listens on afterwards, 1 or 2
}

var portLineRe = regexp.MustCompile(`(?m)^[ \t]*Port[ \t]+\d+[ \t]*$`)

func handleSSHPort(ctx context.Context, params json.RawMessage) (any, error) {
	var p SSHPortParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if len(p.Ports) == 0 || len(p.Ports) > 2 {
		return nil, errors.New("one or two ports")
	}
	cur := sshdPorts(ctx)
	for _, n := range p.Ports {
		if n < 1 || n > 65535 {
			return nil, errors.New("invalid port")
		}
		if !slices.Contains(cur, n) && portBusy(ctx, n) {
			return nil, fmt.Errorf("port %d is used by another program", n)
		}
	}
	var b strings.Builder
	b.WriteString("# Managed by SOVA: the SSH port. Change it in the panel (Firewall).\n")
	for _, n := range p.Ports {
		fmt.Fprintf(&b, "Port %d\n", n)
	}
	oldDrop, dropErr := os.ReadFile(sshPortDropIn)
	oldMain, err := os.ReadFile(sshdConfig)
	if err != nil {
		return nil, err
	}
	restore := func() {
		_ = os.WriteFile(sshdConfig, oldMain, 0o644)
		if dropErr == nil {
			_ = os.WriteFile(sshPortDropIn, oldDrop, 0o644)
		} else {
			_ = os.Remove(sshPortDropIn)
		}
	}
	main := portLineRe.ReplaceAllStringFunc(string(oldMain), func(l string) string {
		return "#" + strings.TrimSpace(l) + "  # SOVA: the port is set in " + sshPortDropIn
	})
	if main != string(oldMain) {
		if err := os.WriteFile(sshdConfig, []byte(main), 0o644); err != nil {
			return nil, err
		}
	}
	if err := os.WriteFile(sshPortDropIn, []byte(b.String()), 0o644); err != nil {
		restore()
		return nil, err
	}
	markOwn(sshPortDropIn, sshdConfig)
	if out, err := run(ctx, time.Minute, "sshd", "-t"); err != nil {
		restore()
		return nil, fmt.Errorf("sshd rejected the configuration: %s", strings.TrimSpace(string(out)))
	}
	if err := restartSSHListener(ctx); err != nil {
		restore()
		_ = restartSSHListener(ctx)
		return nil, err
	}
	// The config says so; check something really listens there now.
	for _, n := range p.Ports {
		ok := false
		for i := 0; i < 10 && !ok; i++ {
			if ok = portBusy(ctx, n); !ok {
				time.Sleep(500 * time.Millisecond)
			}
		}
		if !ok {
			restore()
			_ = restartSSHListener(ctx)
			return nil, fmt.Errorf("sshd does not listen on port %d", n)
		}
	}
	refreshF2B(ctx)
	return map[string][]int{"ports": sshdPorts(ctx)}, nil
}

// restartSSHListener makes sshd listen on the configured ports. Ubuntu
// starts sshd from ssh.socket, whose ports a generator takes from the
// config; elsewhere a reload makes sshd bind anew. Open sessions stay.
func restartSSHListener(ctx context.Context) error {
	if out, _ := run(ctx, 10*time.Second, "systemctl", "is-active", "ssh.socket"); strings.TrimSpace(string(out)) == "active" {
		if out, err := run(ctx, time.Minute, "systemctl", "daemon-reload"); err != nil {
			return fmt.Errorf("daemon-reload: %s", strings.TrimSpace(string(out)))
		}
		if out, err := run(ctx, time.Minute, "systemctl", "restart", "ssh.socket"); err != nil {
			return fmt.Errorf("restart ssh.socket: %s", strings.TrimSpace(string(out)))
		}
		return nil
	}
	for _, unit := range []string{"ssh", "sshd"} {
		if _, err := run(ctx, time.Minute, "systemctl", "reload", unit); err == nil {
			return nil
		}
	}
	return errors.New("could not reload sshd")
}

// portBusy: something listens on the TCP port.
func portBusy(ctx context.Context, port int) bool {
	out, err := run(ctx, 10*time.Second, "ss", "-Hltn", "sport = :"+strconv.Itoa(port))
	return err == nil && strings.TrimSpace(string(out)) != ""
}
