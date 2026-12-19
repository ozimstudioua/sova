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

func TestSameMailTXT(t *testing.T) {
	for _, c := range []struct {
		want, got string
		same      bool
	}{
		{"v=spf1 a mx ip4:62.83.160.41 ip6:2a03::1 ~all", "v=spf1 ip4:62.83.160.41 ip6:2a03::1 a mx ~all", true},
		{"v=spf1 a mx ip4:62.83.160.41 ~all", "v=spf1 a mx ip4:62.83.160.41 -all", false},
		{"v=spf1 a mx ip4:62.83.160.41 ~all", "v=spf1 a mx ~all", false},
		{"v=DMARC1; p=none; adkim=r; aspf=r", "v=DMARC1; p=none", true},
		{"v=DMARC1; p=none; adkim=r; aspf=r", "v=DMARC1; p=none; rua=mailto:d@example.com", true},
		{"v=DMARC1; p=none; adkim=r; aspf=r", "v=DMARC1; p=reject", false},
		{"v=DMARC1; p=none; adkim=r; aspf=r", "v=DMARC1; p=none; adkim=s", false},
		{"v=DKIM1; k=rsa; p=AAA", "v=DKIM1; p=AAA; k=rsa", false},
	} {
		if got := sameMailTXT(c.want, c.got); got != c.same {
			t.Errorf("%q vs %q: %v", c.want, c.got, got)
		}
	}
}

// A resolver that does not answer holds the mail page once, not on every visit.
func TestReverseOfCached(t *testing.T) {
	c, err := net.ListenPacket("udp", "127.0.0.1:0") // reads nothing, answers nothing
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	s := testServer(t)
	s.cfg.DNSResolvers = []string{c.LocalAddr().String()}
	ip := "192.0.2.77"
	if got := s.reverseOf(context.Background(), ip); got != "" {
		t.Fatal(got)
	}
	began := time.Now()
	if got := s.reverseOf(context.Background(), ip); got != "" || time.Since(began) > time.Second {
		t.Fatal("asked again", got, time.Since(began))
	}
}
