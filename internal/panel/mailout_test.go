package panel

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"sova/internal/agent"
)

// fakeSMTP speaks enough SMTP: STARTTLS, one way to sign in, one letter.
func fakeSMTP(t *testing.T, auth string, startTLS bool) (port int, got *strings.Builder) {
	t.Helper()
	hs := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(hs.Close)
	cert := hs.TLS.Certificates[0]
	roots := x509.NewCertPool()
	roots.AddCert(hs.Certificate())
	smtpRoots = &tls.Config{RootCAs: roots}
	t.Cleanup(func() { smtpRoots = nil })
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	got = &strings.Builder{}
	serve := func(c net.Conn) {
		defer c.Close()
		r := bufio.NewReader(c)
		say := func(s string) { fmt.Fprintf(c, "%s\r\n", s) }
		read := func() string { l, _ := r.ReadString('\n'); return strings.TrimSpace(l) }
		dec := func(s string) string { b, _ := base64.StdEncoding.DecodeString(s); return string(b) }
		secure := false
		say("220 test")
		for {
			l := read()
			switch {
			case l == "":
				return
			case strings.HasPrefix(l, "EHLO"):
				if secure {
					say("250-test\r\n250 AUTH " + auth)
				} else if startTLS {
					say("250-test\r\n250 STARTTLS")
				} else {
					say("250 test")
				}
			case l == "STARTTLS":
				say("220 go")
				tc := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{cert}})
				c, r, secure = tc, bufio.NewReader(tc), true
			case strings.HasPrefix(l, "AUTH PLAIN "):
				if dec(l[11:]) != "\x00me\x00secret" {
					say("535 bad login")
					continue
				}
				say("235 ok")
			case l == "AUTH LOGIN":
				say("334 " + base64.StdEncoding.EncodeToString([]byte("Username:")))
				u := dec(read())
				say("334 " + base64.StdEncoding.EncodeToString([]byte("Password:")))
				if u+":"+dec(read()) != "me:secret" {
					say("535 bad login")
					continue
				}
				say("235 ok")
			case l == "DATA":
				say("354 go")
				for l := read(); l != "."; l = read() {
					got.WriteString(l + "\n")
				}
				say("250 taken")
			case l == "QUIT":
				say("221 bye")
				return
			default:
				got.WriteString(l + "\n")
				say("250 ok")
			}
		}
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go serve(c)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, got
}

func TestSMTPSend(t *testing.T) {
	for _, auth := range []string{"PLAIN LOGIN", "LOGIN"} {
		port, got := fakeSMTP(t, auth, true)
		r := &agent.MailRelay{Host: "127.0.0.1", Port: port, User: "me", Password: "secret"}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := smtpSend(ctx, r, "panel@example.com", "you@example.net", []byte("Subject: x\r\n\r\nhello\r\n")); err != nil {
			t.Fatal(auth, err)
		}
		for _, w := range []string{"MAIL FROM:<panel@example.com>", "RCPT TO:<you@example.net>", "Date: ", "@example.com>", "Subject: x", "hello"} {
			if !strings.Contains(got.String(), w) {
				t.Errorf("%s: no %q in\n%s", auth, w, got)
			}
		}
		r.Password = "wrong"
		if _, err := smtpOpen(ctx, r); err == nil || !strings.Contains(err.Error(), "refused") {
			t.Errorf("%s: a wrong password: %v", auth, err)
		}
	}
	// The password never goes over an open connection.
	port, got := fakeSMTP(t, "PLAIN", false)
	if _, err := smtpOpen(context.Background(), &agent.MailRelay{Host: "127.0.0.1", Port: port, User: "me", Password: "secret"}); err == nil || got.Len() > 0 {
		t.Errorf("no STARTTLS: %v %q", err, got)
	}
}

// Without the panel's mail server its letters go to the service, and saving
// keeps the password when the form shows it masked.
func TestMailSending(t *testing.T) {
	s := testServer(t, `INSERT INTO users (id, login, password_hash, role, lang) VALUES (7, 'boss', 'x', 'admin', 'uk')`)
	port, got := fakeSMTP(t, "PLAIN", true)
	put := func(h http.HandlerFunc, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("PUT", "/", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		h(w, r.WithContext(context.WithValue(r.Context(), ctxUser, &User{ID: 7, Login: "boss", Role: "admin", Lang: "uk"})))
		return w
	}
	form := func(pass, from string) string {
		return fmt.Sprintf(`{"relay":{"host":"127.0.0.1","port":%d,"user":"me","password":%q},"from":%q}`, port, pass, from)
	}
	if w := put(s.handleMailSending, form("wrong", "panel@example.com")); w.Code != 400 || s.mailSettings().Relay != nil {
		t.Fatalf("a wrong password is saved: %d %s", w.Code, w.Body)
	}
	if w := put(s.handleMailSending, form("secret", "nobody")); w.Code != 400 {
		t.Fatalf("a bad sender: %d", w.Code)
	}
	w := put(s.handleMailSending, form("secret", "panel@example.com"))
	if w.Code != 200 || strings.Contains(w.Body.String(), "secret") {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	if w := put(s.handleMailSending, form(secretMask, "panel@example.com")); w.Code != 200 || s.mailSettings().Relay.Password != "secret" {
		t.Fatalf("the masked password: %d %s", w.Code, w.Body)
	}
	if !s.canMail() || !strings.Contains(s.mailFrom(), "<panel@example.com>") {
		t.Errorf("from: %s", s.mailFrom())
	}
	if w := put(s.handleMailSendingTest, `{"to":"you@example.net"}`); w.Code != 200 || !strings.Contains(got.String(), "RCPT TO:<you@example.net>") {
		t.Errorf("test letter: %d %s\n%s", w.Code, w.Body, got)
	}
	if w := put(s.handleMailSending, `{"relay":null}`); w.Code != 200 || s.mailSettings().Relay != nil {
		t.Errorf("off: %d", w.Code)
	}
}
