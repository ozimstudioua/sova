package agent

import (
	"io"
	"net/mail"
	"strings"
	"testing"
	"time"
)

func TestRelayForwardMessage(t *testing.T) {
	const body = "--part\r\nContent-Type: text/plain\r\n\r\nHello\r\n" +
		"--part\r\nContent-Type: application/octet-stream\r\nContent-Transfer-Encoding: base64\r\n\r\nAAEC\r\n--part--\r\n"
	original := "From: Alice <alice@example.net>\r\n" +
		"Reply-To: Support <reply@example.net>\r\n" +
		"To: connect@example.org\r\nSubject: Original subject\r\n" +
		"Received: from example.net by example.org\r\n" +
		"DKIM-Signature: old signature\r\nMessage-ID: <old@example.net>\r\n" +
		"MIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=part\r\n\r\n" + body
	route := mailForwardRoute{From: "connect@example.org", To: []string{"owner@example.com"}}
	forwarded, err := relayForwardMessage(strings.NewReader(original), route, "Q123", time.Unix(0, 0).UTC())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(forwarded)
	if err != nil {
		t.Fatal(err)
	}
	msg, err := mail.ReadMessage(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	from, err := msg.Header.AddressList("From")
	if err != nil || len(from) != 1 || from[0].Address != route.From {
		t.Fatalf("From = %v, %v", from, err)
	}
	reply, err := msg.Header.AddressList("Reply-To")
	if err != nil || len(reply) != 1 || reply[0].Address != "reply@example.net" {
		t.Fatalf("Reply-To = %v, %v", reply, err)
	}
	if msg.Header.Get("Subject") != "Original subject" || msg.Header.Get("To") != route.To[0] ||
		msg.Header.Get("Content-Type") != "multipart/mixed; boundary=part" ||
		msg.Header.Get("DKIM-Signature") != "" || msg.Header.Get("Message-ID") == "<old@example.net>" {
		t.Fatalf("unexpected forwarded headers: %v", msg.Header)
	}
	got, err := io.ReadAll(msg.Body)
	if err != nil || string(got) != body {
		t.Fatalf("MIME body changed: %q, %v", got, err)
	}
	if again, err := relayForwardMessage(strings.NewReader(string(raw)), route, "Q124", time.Now()); err != nil || again != nil {
		t.Fatalf("forwarding loop: %v, %v", again, err)
	}
}
