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

func TestRelayForwardBounces(t *testing.T) {
	route := mailForwardRoute{From: "connect@example.org", To: []string{"owner@example.com"}}
	const (
		daemon  = "From: MAILER-DAEMON@mx.example.org (Mail Delivery System)\r\n"
		report  = "Content-Type: multipart/report; report-type=delivery-status; boundary=b\r\n"
		explain = "--b\r\nContent-Type: text/plain\r\n\r\nYour message could not be delivered.\r\n--b\r\nContent-Type: message/rfc822\r\n\r\n"
		own     = "Received: by mx.example.org\r\nX-Sova-Forwarded-By: connect@example.org\r\nSubject: Hi\r\n\r\nHello\r\n--b--\r\n"
		other   = "Received: by mx.example.org\r\nMessage-ID: <1@example.org>\r\nSubject: Hi\r\n\r\nHello\r\n--b--\r\n"
	)
	for _, tc := range []struct {
		name, message string
		forwarded     bool
	}{
		{"bounce of our copy", daemon + report + "\r\n" + explain + own, false},
		{"bounce of our copy, plain", daemon + "\r\nFailed:\r\n\r\n" + own, false},
		{"bounce of our copy, LF, folded", strings.ReplaceAll(daemon+report+"\r\n"+explain+strings.Replace(own, "By: ", "By:\r\n ", 1), "\r\n", "\n"), false},
		{"report from another sender name", "From: postmaster@example.com\r\n" + report + "\r\n" + explain + own, false},
		{"bounce without the original", daemon + report + "\r\n--b\r\n\r\nFailed.\r\n--b--\r\n", false},
		{"bounce of the owner's own mail", daemon + report + "\r\n" + explain + other, true},
		{"bounce of another rule's copy", daemon + report + "\r\n" + explain + strings.Replace(own, "connect@", "sales@", 1), true},
		{"DMARC report", "From: noreply@example.net\r\nContent-Type: multipart/report; report-type=feedback-report; boundary=b\r\n\r\n--b--\r\n", true},
		{"ordinary mail quoting the header", "From: a@example.net\r\n\r\n" + own, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := relayForwardMessage(strings.NewReader(tc.message), route, "Q1", time.Now())
			if err != nil || (got != nil) != tc.forwarded {
				t.Fatalf("forwarded = %v, %v; want %v", got != nil, err, tc.forwarded)
			}
			if got == nil {
				return
			}
			raw, err := io.ReadAll(got)
			if err != nil {
				t.Fatal(err)
			}
			_, body, _ := strings.Cut(tc.message, "\r\n\r\n")
			if !strings.HasSuffix(string(raw), "\r\n\r\n"+body) {
				t.Fatalf("body changed: %q", raw)
			}
		})
	}
}
