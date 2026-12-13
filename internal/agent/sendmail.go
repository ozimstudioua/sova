package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"os"
	"os/exec"
	"strings"
	"time"
)

// The panel runs sandboxed (NoNewPrivileges), so the set-group-id helper
// of the local mail server cannot queue its messages: it hands them here.

type MailSendParams struct {
	Sender  string `json:"sender"` // envelope sender; may be empty
	To      string `json:"to"`
	Message []byte `json:"message"` // headers and body, ready to send
}

const maxMailMessage = 1 << 20 // a monthly report travels as a file

func sendmailBin() string {
	for _, p := range []string{"/usr/sbin/sendmail", "/usr/lib/sendmail"} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

func handleMailSend(ctx context.Context, params json.RawMessage) (any, error) {
	var p MailSendParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	to, err := mail.ParseAddress(p.To)
	if err != nil || to.Address != p.To || strings.HasPrefix(p.To, "-") {
		return nil, errors.New("invalid recipient")
	}
	args := []string{"-i"}
	if p.Sender != "" {
		f, err := mail.ParseAddress(p.Sender)
		if err != nil || f.Address != p.Sender || strings.HasPrefix(p.Sender, "-") {
			return nil, errors.New("invalid sender")
		}
		args = append(args, "-f", p.Sender)
	}
	args = append(args, "--", p.To)
	if len(p.Message) == 0 || len(p.Message) > maxMailMessage {
		return nil, errors.New("invalid message size")
	}
	bin := sendmailBin()
	if bin == "" {
		return nil, errors.New("no sendmail on this server")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Stdin = bytes.NewReader(p.Message)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("sendmail: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return map[string]bool{"ok": true}, nil
}
