package panel

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"sova/internal/agent"
	"sova/internal/sysinfo"
)

// Mail of the panel itself through a service such as SendPulse or SMTP2GO, on a
// server without the panel's mail server: the panel hands its letters to the
// service directly and leaves whatever mail program the server has alone. The
// relay is the one of the mail settings, so that installing the mail server
// later takes it over.

// canMail: the panel's letters have a way out.
func (s *Server) canMail() bool { return sendmailPath() != "" || s.mailSettings().Relay != nil }

// directRelay is the relay to hand letters to, nil when the server's own mail
// program takes them.
func (s *Server) directRelay(ctx context.Context) *agent.MailRelay {
	r := s.mailSettings().Relay
	if r == nil || s.mailStatus(ctx).Installed {
		return nil
	}
	return r
}

// otherMTA names a mail server that is not the panel's: installing Postfix
// would remove it.
func otherMTA() string {
	for name, p := range map[string]string{"Exim": "/usr/sbin/exim4", "Sendmail": "/usr/libexec/sendmail-mta/sendmail", "OpenSMTPD": "/usr/sbin/smtpd"} {
		if _, err := os.Stat(p); err == nil {
			return name
		}
	}
	return ""
}

// loginAuth is AUTH LOGIN, for servers that do not offer PLAIN.
type loginAuth struct{ user, pass string }

func (a loginAuth) Start(si *smtp.ServerInfo) (string, []byte, error) {
	if !si.TLS {
		return "", nil, errors.New("no encryption")
	}
	return "LOGIN", nil, nil
}

func (a loginAuth) Next(from []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	if strings.HasPrefix(strings.ToLower(string(from)), "user") {
		return []byte(a.user), nil
	}
	return []byte(a.pass), nil
}

var smtpRoots = (*tls.Config)(nil) // tests put their own certificate here

// smtpOpen connects and signs in, encrypted always.
func smtpOpen(ctx context.Context, r *agent.MailRelay) (*smtp.Client, error) {
	tc := &tls.Config{ServerName: r.Host, MinVersion: tls.VersionTLS12}
	if smtpRoots != nil {
		tc.RootCAs = smtpRoots.RootCAs
	}
	addr := net.JoinHostPort(r.Host, strconv.Itoa(r.Port))
	conn, err := (&net.Dialer{Timeout: 12 * time.Second}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("no connection to %s", addr)
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	if r.Port == 465 {
		conn = tls.Client(conn, tc)
	}
	c, err := smtp.NewClient(conn, r.Host)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("%s does not answer as a mail server: %w", addr, err)
	}
	fail := func(err error) (*smtp.Client, error) {
		c.Close()
		return nil, err
	}
	if h := sysinfo.Hostname(); agent.ValidDomain(h) {
		if err := c.Hello(h); err != nil {
			return fail(err)
		}
	}
	if r.Port != 465 {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return fail(fmt.Errorf("%s offers no encryption (STARTTLS)", addr))
		}
		if err := c.StartTLS(tc); err != nil {
			return fail(fmt.Errorf("encryption with %s: %w", addr, err))
		}
	}
	if r.User != "" {
		_, offered := c.Extension("AUTH")
		ways := strings.Fields(strings.ToUpper(offered))
		var a smtp.Auth = smtp.PlainAuth("", r.User, r.Password, r.Host)
		if slices.Contains(ways, "LOGIN") && !slices.Contains(ways, "PLAIN") {
			a = loginAuth{r.User, r.Password}
		}
		if err := c.Auth(a); err != nil {
			return fail(fmt.Errorf("sign-in refused: %w", err))
		}
	}
	return c, nil
}

func smtpSend(ctx context.Context, r *agent.MailRelay, from, to string, msg []byte) error {
	c, err := smtpOpen(ctx, r)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := c.Mail(from); err != nil {
		return fmt.Errorf("the sender %s is refused: %w", from, err)
	}
	if err := c.Rcpt(to); err != nil {
		return fmt.Errorf("the recipient is refused: %w", err)
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(stampMessage(msg, from)); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("the letter is refused: %w", err)
	}
	_ = c.Quit() // taken already
	return nil
}

// stampMessage adds what a mail program on the server would have added.
func stampMessage(msg []byte, from string) []byte {
	head, _, _ := strings.Cut(strings.ReplaceAll(string(msg), "\r\n", "\n"), "\n\n")
	head = "\n" + strings.ToLower(head)
	var add string
	if !strings.Contains(head, "\ndate:") {
		add += "Date: " + time.Now().Format(time.RFC1123Z) + "\r\n"
	}
	if !strings.Contains(head, "\nmessage-id:") {
		_, dom, _ := strings.Cut(from, "@")
		add += "Message-ID: <" + randomCode(16) + "@" + dom + ">\r\n"
	}
	return append([]byte(add), msg...)
}

// sendDirect tries twice: there is no queue behind it. What the service
// refused for good (5xx) is not repeated.
func (s *Server) sendDirect(r *agent.MailRelay, from, to string, msg []byte) error {
	if from == "" {
		return errors.New("no sender address: set it on the Mail page")
	}
	try := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return smtpSend(ctx, r, from, to, msg)
	}
	err := try()
	var pe *textproto.Error
	if err != nil && !(errors.As(err, &pe) && pe.Code >= 500) {
		time.Sleep(2 * time.Second)
		err = try()
	}
	return err
}

// readRelay completes and checks a relay from a form; a masked password is
// the saved one, and only for the same server and login.
func (s *Server) readRelay(r *agent.MailRelay) (*agent.MailRelay, error) {
	if r == nil {
		return nil, nil
	}
	r.Host = strings.TrimSpace(strings.ToLower(r.Host))
	r.User = strings.TrimSpace(r.User)
	if r.Host == "" {
		return nil, nil
	}
	if r.Password == secretMask {
		r.Password = ""
		if old := s.mailSettings().Relay; old != nil && old.Host == r.Host {
			r.Password = old.Password
		}
	}
	if r.Port == 0 {
		r.Port = 587
	}
	return r, r.Validate()
}

// handleMailSending saves the service for the panel's letters, after signing
// in to it once; without a relay it is turned off.
func (s *Server) handleMailSending(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Relay *agent.MailRelay `json:"relay"`
		From  string           `json:"from"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if s.mailStatus(r.Context()).Installed {
		apiError(w, 409, "bad_request", "the mail server has its own settings")
		return
	}
	relay, err := s.readRelay(in.Relay)
	if err != nil {
		apiError(w, 400, "invalid_relay", err.Error())
		return
	}
	st := s.mailSettings()
	st.Relay, st.From = relay, ""
	if relay != nil {
		a, err := mail.ParseAddress(strings.TrimSpace(in.From))
		if err != nil || !agent.ValidMailAddress(strings.ToLower(a.Address)) {
			apiError(w, 400, "invalid_address", in.From)
			return
		}
		st.From = a.Address
		ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
		defer cancel()
		c, err := smtpOpen(ctx, relay)
		if err != nil {
			apiError(w, 400, "invalid_relay", err.Error())
			return
		}
		_ = c.Quit()
	}
	if err := s.setSetting("mail", st); err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, userFrom(r), "mail.sending", relayHost(relay), true, "")
	writeJSON(w, 200, st.public())
}

// handleMailSendingTest sends a test letter and says what the service said.
func (s *Server) handleMailSendingTest(w http.ResponseWriter, r *http.Request) {
	var in struct {
		To string `json:"to"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.To = strings.TrimSpace(in.To)
	if !agent.ValidMailAddress(strings.ToLower(in.To)) {
		apiError(w, 400, "invalid_address", in.To)
		return
	}
	u := userFrom(r)
	name := s.branding().public().Name
	l := letter{Lang: u.Lang, Subject: "[" + name + "] " + tr(u.Lang, "test"), Title: tr(u.Lang, "test"), Body: tr(u.Lang, "mail.test_body"), Foot: tr(u.Lang, "mail.footer", name)}
	if err := s.sendLetter(s.mailFrom(), in.To, l); err != nil {
		apiError(w, 400, "mail_send_failed", strings.TrimPrefix(err.Error(), "agent: "))
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}
