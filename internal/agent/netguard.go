package agent

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

// Storages set by clients are dialled by the root agent. They may lead out
// to the internet only: never to this server (where a firewall no longer
// stands in the way) nor to the private network it is in. The check is made
// on the address actually connected to, so a name cannot resolve to one
// thing for the check and to another for the connection.

var errNotPublic = errors.New("this address is not on the internet: only public servers can be used")

var notPublic = func() []netip.Prefix {
	var l []netip.Prefix
	for _, p := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
		"::/96", "64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/32", "2001:db8::/32", "2002::/16", "fec0::/10"} {
		l = append(l, netip.MustParsePrefix(p))
	}
	return l
}()

func publicAddr(a netip.Addr) bool {
	a = a.Unmap().WithZone("")
	if !a.IsValid() || !a.IsGlobalUnicast() || a.IsPrivate() {
		return false
	}
	for _, p := range notPublic {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

// ownAddr: one of this server's interfaces has it.
func ownAddr(a netip.Addr) bool {
	a = a.Unmap().WithZone("")
	list, err := net.InterfaceAddrs()
	if err != nil {
		return true
	}
	for _, x := range list {
		if n, ok := x.(*net.IPNet); ok {
			if b, ok := netip.AddrFromSlice(n.IP); ok && b.Unmap() == a {
				return true
			}
		}
	}
	return false
}

func dialerFor(t BackupTarget) *net.Dialer {
	d := &net.Dialer{Timeout: 20 * time.Second}
	if t.PublicOnly {
		d.Control = func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil || !publicAddr(ap.Addr()) || ownAddr(ap.Addr()) {
				return errNotPublic
			}
			return nil
		}
	}
	return d
}

// httpFor is the HTTP client a storage is talked to with.
func httpFor(t BackupTarget) *http.Client {
	if !t.PublicOnly {
		return &http.Client{}
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	tr.DialContext = dialerFor(t).DialContext
	tr.ResponseHeaderTimeout = 5 * time.Minute
	return &http.Client{Transport: tr}
}
