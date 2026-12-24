package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/mail"
	"net/textproto"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

const (
	mailForwardDomain = "sova-forward.invalid"
	mailForwardPath   = postfixSova + "/forward.json"
	mailForwardMap    = "hash:" + postfixSova + "/forward-transport"
	mailForwardTrace  = "X-Sova-Forwarded-By"
	mailReportScan    = 1 << 20 // how far into a bounce to look for the returned headers
)

type mailForwardRoute struct {
	From string   `json:"from"`
	To   []string `json:"to"`
}

type mailForwardConfig struct {
	// Enabled is false in a file written without a relay before 0.3.127, when
	// this forwarding still needed one. It is no longer looked at.
	Enabled bool                        `json:"enabled"`
	Routes  map[string]mailForwardRoute `json:"routes"`
}

var mailForwardID = regexp.MustCompile(`^[a-zA-Z0-9]{1,64}$`)

func mailForwardKey(address string) string {
	digest := sha256.Sum256([]byte(address))
	return hex.EncodeToString(digest[:16])
}

func configureMailForwarding(ctx context.Context, cfg mailForwardConfig, gid int) error {
	if len(cfg.Routes) == 0 && !fileExists(mailForwardPath) {
		return nil
	}
	body, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	if err := writeOwned(mailForwardPath, body, 0o640, 0, gid); err != nil {
		return err
	}
	p := postfixSova + "/forward-transport"
	changed, err := writeIfChanged(p, []byte(mailForwardDomain+" sova-forward:\n"), 0o644)
	if err != nil {
		return err
	}
	if changed || !fileExists(p+".db") {
		if out, err := run(ctx, time.Minute, "postmap", p); err != nil {
			return fmt.Errorf("postmap forward transport: %w: %s", err, strings.TrimSpace(string(out)))
		}
	}
	queryCtx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	out, err := exec.CommandContext(queryCtx, "/usr/sbin/postconf", "-h", "transport_maps").Output()
	if err != nil {
		return fmt.Errorf("read Postfix transport maps: %w: %s", err, strings.TrimSpace(string(out)))
	}
	maps := strings.TrimSpace(string(out))
	if maps != mailForwardMap && !strings.HasPrefix(maps, mailForwardMap+",") {
		if maps == "" {
			maps = mailForwardMap
		} else {
			maps = mailForwardMap + ", " + maps
		}
	}
	if out, err := run(ctx, time.Minute, "postconf", "-e", "transport_maps="+maps,
		"sova-forward_destination_recipient_limit=1"); err != nil {
		return fmt.Errorf("configure Postfix forward transport: %w: %s", err, strings.TrimSpace(string(out)))
	}
	line := "sova-forward/unix=sova-forward unix - n n - 4 pipe flags=X user=" + mailUser +
		" argv=/usr/local/bin/sova mail-forward ${recipient} ${queue_id}"
	if out, err := run(ctx, time.Minute, "postconf", "-M", line); err != nil {
		return fmt.Errorf("install Postfix forward transport: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// ForwardMail is called by Postfix as vmail, with one internal recipient per
// invocation. It submits a new copy to the local Postfix queue. Postfix then
// handles the relay, if there is one, delivery retries and failure notices.
func ForwardMail(ctx context.Context, recipient, queueID string, input io.Reader) error {
	key, domain, _ := strings.Cut(recipient, "@")
	key, _, _ = strings.Cut(key, "+") // Postfix may propagate the mailbox's plus tag.
	if domain != mailForwardDomain || len(key) != 32 || !mailForwardID.MatchString(key) || !mailForwardID.MatchString(queueID) {
		return errors.New("invalid mail forward delivery")
	}
	body, err := os.ReadFile(mailForwardPath)
	if err != nil {
		return fmt.Errorf("read mail forwarding settings: %w", err)
	}
	var cfg mailForwardConfig
	if err := json.Unmarshal(body, &cfg); err != nil {
		return fmt.Errorf("read mail forwarding settings: %w", err)
	}
	route, exists := cfg.Routes[key]
	if !exists {
		return errors.New("mail forwarding rule unavailable")
	}
	if !ValidMailAddress(route.From) || len(route.To) == 0 {
		return errors.New("invalid mail forwarding rule")
	}
	for _, addr := range route.To {
		if !ValidMailAddress(addr) {
			return errors.New("invalid mail forwarding destination")
		}
	}
	msg, err := relayForwardMessage(input, route, queueID, time.Now())
	if err != nil || msg == nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	args := append([]string{"-G", "-i", "-f", route.From, "--"}, route.To...)
	cmd := exec.CommandContext(ctx, "/usr/sbin/sendmail", args...)
	cmd.Stdin = msg
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("queue forwarded message: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func relayForwardMessage(input io.Reader, route mailForwardRoute, queueID string, now time.Time) (io.Reader, error) {
	original, err := mail.ReadMessage(input)
	if err != nil {
		return nil, fmt.Errorf("read message to forward: %w", err)
	}
	key := textproto.CanonicalMIMEHeaderKey(mailForwardTrace)
	for _, value := range original.Header[key] {
		if strings.EqualFold(strings.TrimSpace(value), route.From) {
			return nil, nil // this rule has already processed the message
		}
	}
	body := original.Body
	if isDeliveryReport(original.Header) {
		// A forwarded copy that cannot be delivered bounces back to this mailbox
		// as a new message, with our trace only inside the returned original.
		// Forwarding that bounce would bounce again, for ever.
		start, err := io.ReadAll(io.LimitReader(original.Body, mailReportScan))
		if err != nil {
			return nil, fmt.Errorf("read message to forward: %w", err)
		}
		if reportEndsForwarding(start, route.From) {
			return nil, nil
		}
		body = io.MultiReader(bytes.NewReader(start), original.Body)
	}

	var header bytes.Buffer
	write := func(name, value string) {
		if value != "" {
			value = strings.NewReplacer("\r", " ", "\n", " ", "\x00", "").Replace(value)
			fmt.Fprintf(&header, "%s: %s\r\n", name, value)
		}
	}
	// Preserve the MIME headers and stream the body unchanged. Authentication
	// headers on the original do not authenticate the new From address.
	for _, name := range []string{"Received", "Subject", "MIME-Version", "Content-Type", "Content-Transfer-Encoding", "Content-Language", "Content-Disposition", "Content-ID", key} {
		for _, value := range original.Header[textproto.CanonicalMIMEHeaderKey(name)] {
			write(name, value)
		}
	}
	write(mailForwardTrace, route.From)
	write("From", (&mail.Address{Name: "SOVA", Address: route.From}).String())
	if len(route.To) == 1 {
		write("To", route.To[0])
	} else {
		write("To", "undisclosed-recipients:;")
	}
	for _, name := range []string{"Reply-To", "From"} {
		if addresses, err := original.Header.AddressList(name); err == nil && len(addresses) > 0 {
			write("Reply-To", addresses[0].String())
			break
		}
	}
	write("Date", now.Format(time.RFC1123Z))
	_, domain, _ := strings.Cut(route.From, "@")
	write("Message-ID", "<sova-forward-"+mailForwardKey(queueID+"/"+route.From)+"@"+domain+">")
	header.WriteString("\r\n")
	return io.MultiReader(&header, body), nil
}

// isDeliveryReport tells a mail server's delivery failure or delay notice from
// ordinary mail. Read receipts and DMARC reports are ordinary mail here.
func isDeliveryReport(h mail.Header) bool {
	if kind, params, err := mime.ParseMediaType(h.Get("Content-Type")); err == nil && kind == "multipart/report" {
		if t := params["report-type"]; t == "" || strings.EqualFold(t, "delivery-status") {
			return true
		}
	}
	from := strings.ToLower(h.Get("From"))
	if addresses, err := h.AddressList("From"); err == nil && len(addresses) > 0 {
		from = strings.ToLower(addresses[0].Address)
	}
	return strings.HasPrefix(from, "mailer-daemon")
}

var returnedHeaders = regexp.MustCompile(`(?im)^(?:message-id|received|subject):`)

// reportEndsForwarding reports whether a delivery report must not be forwarded:
// it is about a copy this rule sent, or it returns no original headers, so
// that cannot be ruled out.
func reportEndsForwarding(body []byte, from string) bool {
	trace := regexp.MustCompile(`(?im)^` + regexp.QuoteMeta(mailForwardTrace) + `:[ \t]*(?:\r?\n[ \t]+)?` + regexp.QuoteMeta(from) + `[ \t]*\r?$`)
	return trace.Match(body) || !returnedHeaders.Match(body)
}
