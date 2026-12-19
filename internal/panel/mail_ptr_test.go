package panel

import (
	"context"
	"net"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

func TestReverseName(t *testing.T) {
	if got := reverseName("62.83.160.41"); got != "41.160.83.62.in-addr.arpa." {
		t.Fatal(got)
	}
	if got := reverseName("2001:db8::1"); got != "1.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.8.b.d.0.1.0.0.2.ip6.arpa." {
		t.Fatal(got)
	}
}

// The PTR comes from the DNS server asked, as mail servers elsewhere see
// it: not from /etc/hosts.
func TestLookupPTR(t *testing.T) {
	c, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	go func() {
		buf := make([]byte, 512)
		n, from, err := c.ReadFrom(buf)
		if err != nil {
			return
		}
		var m dnsmessage.Message
		if m.Unpack(buf[:n]) != nil {
			return
		}
		m.Header.Response = true
		m.Answers = []dnsmessage.Resource{{
			Header: dnsmessage.ResourceHeader{Name: m.Questions[0].Name, Type: dnsmessage.TypePTR, Class: dnsmessage.ClassINET, TTL: 60},
			Body:   &dnsmessage.PTRResource{PTR: dnsmessage.MustNewName("mail.example.")},
		}}
		out, _ := m.Pack()
		_, _ = c.WriteTo(out, from)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	names, err := lookupPTR(ctx, c.LocalAddr().String(), "127.0.0.1")
	if err != nil || len(names) != 1 || names[0] != "mail.example." {
		t.Fatal(names, err)
	}
}
