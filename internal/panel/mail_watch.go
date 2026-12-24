package panel

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"sova/internal/agent"
)

// The mail watch turns the agent's counts (agent/mail_watch.go) into issues,
// and stops the one thing that can loop by itself: forwarding through the
// relay, which sends copies from the mailbox's own address, so that every
// failure returns to it.
const (
	mailPauseFailed  = 20  // copies refused in ten minutes: forwarding does not work
	mailPauseBounces = 100 // failure notices in ten minutes while as many copies go out
	mailWarnBounces  = 20
	mailWarnPair     = 100
	mailWarnRefused  = 10
)

type mailHealth struct {
	mu    sync.Mutex
	list  []Issue
	state MailWatchState
}

// MailWatchState is the line about delivery on the Mail page.
type MailWatchState struct {
	At    int64              `json:"at"` // the last look, 0 before the first
	Relay string             `json:"relay"`
	Last  *agent.MailRelayed `json:"last"`
}

func (s *Server) mailWatchState() MailWatchState {
	s.mailHealth.mu.Lock()
	defer s.mailHealth.mu.Unlock()
	return s.mailHealth.state
}

type mailWatchBox struct {
	id           int64
	address      string
	forward      []string
	relayForward bool
	paused       int64
	why          string
}

func (s *Server) mailWatchBoxes(where string, args ...any) ([]mailWatchBox, error) {
	rows, err := s.db.Query(`SELECT b.id, b.local || '@' || d.name, b.forward, b.relay_forward, b.forward_paused, b.forward_paused_why
		FROM mail_boxes b JOIN mail_domains d ON d.id = b.domain_id WHERE b.enabled = 1 `+where+` ORDER BY d.name, b.local`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []mailWatchBox
	for rows.Next() {
		var b mailWatchBox
		var fwd string
		if err := rows.Scan(&b.id, &b.address, &fwd, &b.relayForward, &b.paused, &b.why); err != nil {
			return nil, err
		}
		b.forward = splitList(fwd)
		list = append(list, b)
	}
	return list, rows.Err()
}

func (s *Server) mailWatchParams() agent.MailWatchParams {
	var p agent.MailWatchParams
	if r := s.mailSettings().Relay; r != nil {
		p.Relay = r.Host
	}
	return p
}

// mailWatchOnce asks for the last ten minutes of mail, pauses forwarding that
// loops or fails, and keeps the other findings for mailIssues.
func (s *Server) mailWatchOnce(ctx context.Context) {
	p := s.mailWatchParams()
	var res agent.MailWatchResult
	if err := s.agent.CallTimeout(ctx, 40*time.Second, "mail.watch", p, &res); err != nil {
		return // not known: as it was
	}
	boxes, err := s.mailWatchBoxes("")
	if err != nil {
		return
	}
	list := []Issue{}
	paused := map[string]bool{}
	for _, b := range boxes {
		if b.paused == 0 && b.relayForward {
			if why, stop := forwardFails(b, res); stop {
				if err := s.pauseForward(b, why); err != nil {
					s.log.Error("pause mail forwarding", "box", b.address, "err", err)
				} else {
					b.paused = 1
				}
			}
		}
		if b.paused != 0 {
			paused[b.address] = true
			continue
		}
		if n := res.Bounces[b.address]; n >= mailWarnBounces {
			list = append(list, Issue{"warning", "mail_bounces", b.address, fmt.Sprint(n)})
		}
	}
	for _, x := range res.Pairs {
		if x.Count >= mailWarnPair && !paused[x.From] && !paused[x.To] {
			list = append(list, Issue{"warning", "mail_flood", x.From + " → " + x.To, fmt.Sprint(x.Count)})
		}
	}
	if r := res.Relay; r != nil && r.Count >= mailWarnRefused {
		list = append(list, Issue{"critical", "mail_relay", p.Relay, r.Reason})
	}
	s.mailHealth.mu.Lock()
	s.mailHealth.list = list
	s.mailHealth.state = MailWatchState{At: time.Now().Unix(), Relay: p.Relay, Last: res.Last}
	s.mailHealth.mu.Unlock()
}

// forwardFails says whether the box's forwarding is to be stopped, and the
// answer it gets. Failure notices alone are not enough: they also come to
// whoever writes to many wrong addresses.
func forwardFails(b mailWatchBox, res agent.MailWatchResult) (string, bool) {
	sent, failed, why := 0, 0, ""
	for _, x := range res.Pairs {
		if x.From == b.address && slices.Contains(b.forward, x.To) {
			sent += x.Count
			failed += x.Failed
			if x.Reason != "" {
				why = x.Reason
			}
		}
	}
	return why, failed >= mailPauseFailed || sent >= mailPauseBounces && res.Bounces[b.address] >= mailPauseBounces
}

func (s *Server) pauseForward(b mailWatchBox, why string) error {
	_, err := s.mailExec(nil, nil, `UPDATE mail_boxes SET forward_paused = unixepoch(), forward_paused_why = ? WHERE id = ? AND forward_paused = 0`, why, b.id)
	if err == nil {
		_, _ = s.db.Exec(`INSERT INTO audit (login, action, target, details) VALUES ('system', 'mail.forward_pause', ?, ?)`, b.address, why)
	}
	return err
}

// mailIssues are the paused forwards, read afresh, and what the last look
// found. A client (user > 0) gets those of their own mailboxes.
func (s *Server) mailIssues(user int64) []Issue {
	where, args := "", []any{}
	if user > 0 {
		where, args = " AND d.user_id = ?", []any{user}
	}
	boxes, err := s.mailWatchBoxes(where, args...)
	if err != nil {
		return nil
	}
	list := []Issue{}
	mine := map[string]bool{}
	for _, b := range boxes {
		mine[b.address] = true
		if b.paused != 0 {
			list = append(list, Issue{"critical", "mail_paused", b.address, b.why})
		}
	}
	s.mailHealth.mu.Lock()
	defer s.mailHealth.mu.Unlock()
	for _, i := range s.mailHealth.list {
		if user == 0 || i.Code == "mail_bounces" && mine[i.Target] {
			list = append(list, i)
		}
	}
	return list
}

// mailRelayChanged starts the count of refusals anew: they were the old
// relay's, or the old password's.
func (s *Server) mailRelayChanged(ctx context.Context) {
	p := s.mailWatchParams()
	p.ForgetRelay = true
	_ = s.agent.CallTimeout(ctx, 40*time.Second, "mail.watch", p, nil)
	s.mailHealth.mu.Lock()
	defer s.mailHealth.mu.Unlock()
	s.mailHealth.state.Relay, s.mailHealth.state.Last = p.Relay, nil
	s.mailHealth.list = slices.DeleteFunc(s.mailHealth.list, func(i Issue) bool { return i.Code == "mail_relay" })
}

func (s *Server) handleMailForwardResume(w http.ResponseWriter, r *http.Request) {
	d, bid, local, ok := s.boxFor(w, r)
	if !ok {
		return
	}
	// The failures that stopped it must not stop it again.
	p := s.mailWatchParams()
	p.ForgetBox = local + "@" + d.Name
	if err := s.agent.CallTimeout(r.Context(), 40*time.Second, "mail.watch", p, nil); err != nil {
		apiError(w, http.StatusBadGateway, agentCode(err), err.Error())
		return
	}
	u := userFrom(r)
	err := s.mailChange(u, nil, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE mail_boxes SET forward_paused = 0, forward_paused_why = '' WHERE id = ?`, bid)
		return err
	})
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, u, "mail.forward_resume", strings.ToLower(p.ForgetBox), true, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}
