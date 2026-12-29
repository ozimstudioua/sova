package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"
)

// SOVA Shield finds the addresses that attack a site, Fail2Ban closes the web
// ports to them: a jail of its own, so that a ban ends by itself, can be taken
// back on the firewall page and works behind a proxy as the others do.

const shieldJail = "sova-shield"

const f2bFilterShieldText = `# Written by SOVA: SOVA Shield names the addresses, nothing is read here.
[Definition]
failregex = ^sova-shield: ban <HOST>$
ignoreregex =
`

// handleShieldGuard makes the jail or takes it away with all its bans.
func handleShieldGuard(ctx context.Context, params json.RawMessage) (any, error) {
	var in struct {
		On bool `json:"on"`
	}
	if err := decode(params, &in); err != nil {
		return nil, err
	}
	own := installed("fail2ban") && ownF2B(f2bConfigFile, f2bJail)
	if !in.On && !own {
		return nil, nil
	}
	if in.On {
		if !own {
			return nil, errors.New("f2b_off")
		}
		if _, err := run(ctx, 15*time.Second, "fail2ban-client", "ping"); err != nil {
			return nil, errors.New("f2b_off")
		}
	}
	c := loadF2BConfig()
	if c.Shield != in.On {
		if !in.On {
			// Or Fail2Ban remembers the bans and brings them back with the jail.
			_, _ = run(ctx, time.Minute, "fail2ban-client", "reload", "--unban", shieldJail)
		}
		c.Shield = in.On
		if err := saveF2BConfig(c); err != nil {
			return nil, err
		}
	}
	if _, err := syncF2B(ctx); err != nil {
		return nil, err
	}
	if in.On {
		if out, err := run(ctx, 15*time.Second, "fail2ban-client", "status", shieldJail); err != nil {
			return nil, fmt.Errorf("the jail did not start: %s", strings.TrimSpace(string(out)))
		}
	}
	return nil, nil
}

// spared says why an address is never banned, "" when it may be. Fail2Ban does
// not look at its own list for an address it is given by hand.
func spared(a netip.Addr, ignore []string, own []netip.Addr) string {
	if !a.IsValid() || a.IsUnspecified() || a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || a.IsMulticast() {
		return "local"
	}
	if slices.Contains(own, a) {
		return "own"
	}
	for _, x := range ignore {
		if p, err := ParseSource(x); err == nil && p.Contains(a) {
			return "ignored"
		}
	}
	return ""
}

func handleShieldBan(ctx context.Context, params json.RawMessage) (any, error) {
	var in struct {
		IP string `json:"ip"`
	}
	if err := decode(params, &in); err != nil {
		return nil, err
	}
	a, err := netip.ParseAddr(in.IP)
	if err != nil || a.Zone() != "" {
		return nil, errors.New("bad address")
	}
	a = a.Unmap()
	c := loadF2BConfig()
	if !c.Shield {
		return nil, errors.New("f2b_off")
	}
	list, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err // better no ban than one of the server itself
	}
	var own []netip.Addr
	for _, x := range list {
		if n, ok := x.(*net.IPNet); ok {
			if o, ok := netip.AddrFromSlice(n.IP); ok {
				own = append(own, o.Unmap())
			}
		}
	}
	if why := spared(a, c.Ignore, own); why != "" {
		return nil, errors.New("spared: " + why)
	}
	if out, err := run(ctx, 30*time.Second, "fail2ban-client", "set", shieldJail, "banip", a.String()); err != nil {
		return nil, fmt.Errorf("ban: %v %s", err, strings.TrimSpace(string(out)))
	}
	return nil, nil
}
