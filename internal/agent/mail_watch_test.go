package agent

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func newMailWatcher(relay string) *mailWatcher {
	m := &mailWatcher{relay: relay}
	m.reset()
	return m
}

// letter is one delivery as Postfix writes it.
func (m *mailWatcher) letter(id, from, to, extra, status string, at time.Time) {
	m.line("postfix/qmgr", id+": from=<"+from+">, size=10, nrcpt=1 (queue active)", at)
	m.line("postfix/smtp", id+": to=<"+to+">"+extra+", delay=1, delays=0/0/0/1, dsn=5.0.0, status="+status, at)
	m.line("postfix/qmgr", id+": removed", at)
}

// The journal of a real loop: forwarding through a relay that takes nothing.
func TestMailWatchRealLoop(t *testing.T) {
	f, err := os.Open("testdata/mail-loop.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	m := newMailWatcher("smtp-relay.brevo.com")
	cursor, err := m.entries(f)
	if err != nil || cursor == "" || len(m.list) == 0 {
		t.Fatal(cursor, len(m.list), err)
	}
	res := m.summary(m.list[len(m.list)-1].at)
	if n := res.Bounces["info@example.org"]; n < 20 {
		t.Fatalf("failure notices: %d", n)
	}
	if len(res.Pairs) != 1 || res.Pairs[0].From != "info@example.org" || res.Pairs[0].To != "owner@example.com" ||
		res.Pairs[0].Failed < 20 || res.Pairs[0].Failed != res.Pairs[0].Count || !strings.HasPrefix(res.Pairs[0].Reason, "502 5.7.0 Your SMTP account is not yet activated") {
		t.Fatalf("pairs: %+v", res.Pairs)
	}
	if res.Relay == nil || res.Relay.Count < 20 || strings.Contains(res.Relay.Reason, "in reply to") {
		t.Fatalf("relay: %+v", res.Relay)
	}

	if l := res.Last; l == nil || l.OK || l.At == 0 || !strings.HasPrefix(l.Reason, "502 5.7.0") {
		t.Fatalf("last: %+v", l)
	}

	m.forgetBox("info@example.org")
	m.forgetRelay()
	if res := m.summary(time.Unix(0, 0)); len(res.Bounces) != 0 || len(res.Pairs) != 0 || res.Relay != nil {
		t.Fatalf("not forgotten: %+v", res)
	}
}

func TestMailWatchCounts(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	m := newMailWatcher("")
	for i := range 30 {
		at := now
		if i < 5 {
			at = now.Add(-11 * time.Minute) // too old
		}
		id := fmt.Sprintf("AAAAAA%04d", i)
		m.line("postfix/qmgr", id+": from=<A@x.test>, size=1, nrcpt=2 (queue active)", at)
		// The kept copy and the forwarded one: one letter.
		m.line("postfix/lmtp", id+": to=<b@y.test>, relay=h[private/dovecot-lmtp], delay=1, dsn=2.0.0, status=sent (250 2.0.0 Saved)", at)
		m.line("postfix/smtp", id+": to=<c@z.test>, orig_to=<b@y.test>, relay=z.test[1.2.3.4]:25, delay=1, dsn=2.0.0, status=sent (250 ok)", at)
	}
	// Tried again and again is not many letters.
	m.line("postfix/qmgr", "BBBBBBBBBB: from=<d@x.test>, size=1, nrcpt=1 (queue active)", now)
	for range 50 {
		m.line("postfix/smtp", "BBBBBBBBBB: to=<e@y.test>, relay=none, delay=1, dsn=4.4.1, status=deferred (connect to y.test[1.2.3.4]:25: Connection timed out)", now)
	}
	res := m.summary(now)
	if len(res.Pairs) != 1 || res.Pairs[0] != (MailPair{From: "a@x.test", To: "b@y.test", Count: 25}) || res.Relay != nil {
		t.Fatalf("%+v", res)
	}
}

func TestMailWatchRelay(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	const via = ", relay=relay.test[1.2.3.4]:587"
	refuse := func(m *mailWatcher, id, answer string) {
		m.letter(id, "a@x.test", id+"@y.test", via, "bounced (host relay.test[1.2.3.4] said: "+answer+" (in reply to end of DATA command))", now)
	}
	m := newMailWatcher("relay.test")
	for i := range 12 {
		refuse(m, fmt.Sprintf("CCCCCC%04d", i), fmt.Sprintf("550 5.7.1 Limit reached, id %d", i))
	}
	if r := m.summary(now).Relay; r == nil || r.Count != 12 || r.Reason != "550 5.7.1 Limit reached, id 11" || r.Since != now.Unix() {
		t.Fatalf("%+v", r)
	}
	// Another answer is another trouble.
	refuse(m, "DDDDDD0001", "550 No such user")
	if r := m.summary(now).Relay; r == nil || r.Count != 1 {
		t.Fatalf("%+v", r)
	}
	// One letter that gets through ends it.
	m.letter("EEEEEE0001", "a@x.test", "b@y.test", via, "sent (250 ok)", now)
	if r := m.summary(now); r.Relay != nil || r.Last == nil || !r.Last.OK {
		t.Fatalf("%+v", r)
	}
	// A relay that does not answer; the same letter counts once.
	for i := range 6 {
		m.letter(fmt.Sprintf("FFFFFF%04d", i/2), "a@x.test", "b@y.test", ", relay=none", "deferred (connect to relay.test[1.2.3.4]:587: Connection timed out)", now)
	}
	if r := m.summary(now).Relay; r == nil || r.Count != 3 {
		t.Fatalf("%+v", r)
	}
	if r := m.summary(now.Add(25 * time.Hour)).Relay; r != nil {
		t.Fatalf("too old: %+v", r)
	}
}

// After a restart the relay's last answer is known, but old refusals are not
// counted.
func TestMailWatchOldRefusals(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	m := newMailWatcher("relay.test")
	m.started = now
	for i := range 12 {
		m.letter(fmt.Sprintf("CCCCCC%04d", i), "a@x.test", "b@y.test", ", relay=relay.test[1.2.3.4]:587", "bounced (host relay.test[1.2.3.4] said: 550 no)", now.Add(-time.Hour))
	}
	if r := m.summary(now); r.Relay != nil || r.Last == nil || r.Last.OK || r.Last.Reason != "550 no" || len(r.Pairs) != 0 {
		t.Fatalf("%+v", r)
	}
}
