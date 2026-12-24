package panel

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"sova/internal/agent"
)

func TestForwardFails(t *testing.T) {
	b := mailWatchBox{address: "info@a.test", forward: []string{"me@b.test"}, relayForward: true}
	pair := func(to string, n, failed int) agent.MailPair {
		return agent.MailPair{From: "info@a.test", To: to, Count: n, Failed: failed, Reason: "550 no"}
	}
	for _, c := range []struct {
		name    string
		pair    agent.MailPair
		bounces int
		stop    bool
	}{
		{"every copy refused", pair("me@b.test", 20, 20), 0, true},
		{"a few refused", pair("me@b.test", 200, 19), 19, false},
		{"notices come back later", pair("me@b.test", 100, 0), 100, true},
		{"busy but working", pair("me@b.test", 500, 0), 3, false},
		{"the owner writes to a wrong address", pair("other@c.test", 200, 200), 200, false},
	} {
		if _, stop := forwardFails(b, agent.MailWatchResult{Bounces: map[string]int{b.address: c.bounces}, Pairs: []agent.MailPair{c.pair}}); stop != c.stop {
			t.Errorf("%s: %v", c.name, stop)
		}
	}
}

func TestMailWatchPausesForwarding(t *testing.T) {
	s, f := twoClients(t)
	s.must(t, `UPDATE mail_domains SET name = 'a.test' WHERE id = 1`)
	s.must(t, `UPDATE mail_domains SET name = 'b.test' WHERE id = 2`)
	s.must(t, `INSERT INTO mail_boxes (id, domain_id, local, password_hash, forward, keep_copy, relay_forward) VALUES
		(1, 1, 'info', 'x', 'me@c.test', 0, 1), (2, 1, 'plain', 'x', 'me@c.test', 0, 0), (3, 2, 'busy', 'x', '', 1, 0)`)
	s.must(t, `INSERT INTO settings (key, value) VALUES ('mail', '{"hostname":"mail.a.test","relay":{"host":"relay.test","port":587}}')`)
	f.data = map[string]any{"mail.watch": agent.MailWatchResult{
		Bounces: map[string]int{"info@a.test": 40, "busy@b.test": 50, "stranger@z.test": 90},
		Pairs: []agent.MailPair{{From: "info@a.test", To: "me@c.test", Count: 40, Failed: 40, Reason: "502 not activated"},
			{From: "x@z.test", To: "busy@b.test", Count: 150}, {From: "y@z.test", To: "busy@b.test", Count: 60}},
		Relay: &agent.MailRefusal{Count: 40, Reason: "502 not activated"},
		Last:  &agent.MailRelayed{At: 100, Reason: "502 not activated"},
	}}
	s.mailWatchOnce(context.Background())
	s.mailWatchOnce(context.Background()) // pauses once

	codes := func(list []Issue) string {
		var out []string
		for _, i := range list {
			out = append(out, i.Code+":"+i.Target+":"+i.Value)
		}
		return strings.Join(out, "\n")
	}
	const paused = "mail_paused:info@a.test:502 not activated"
	if got, want := codes(s.mailIssues(0)), paused+"\nmail_bounces:busy@b.test:50\nmail_flood:x@z.test → busy@b.test:150\nmail_relay:relay.test:502 not activated"; got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	if got := codes(s.mailIssues(7)); got != paused {
		t.Fatalf("the owner sees %q", got)
	}
	if got := codes(s.mailIssues(8)); got != "mail_bounces:busy@b.test:50" {
		t.Fatalf("another client sees %q", got)
	}
	if n := s.num(t, `SELECT COUNT(*) FROM audit WHERE action = 'mail.forward_pause'`); n != 1 {
		t.Fatalf("paused %d times", n)
	}
	if n := s.num(t, `SELECT COUNT(*) FROM tasks WHERE kind = 'mail.apply' AND status = 'queued'`); n != 1 {
		t.Fatalf("%d tasks", n)
	}
	resume := func(u *User) int {
		code, _ := callAs(s, u, s.handleMailForwardResume, "POST", "/mail/boxes/{bid}/resume", "/mail/boxes/1/resume", "")
		return code
	}
	patch := func(body string) {
		t.Helper()
		if code, out := callAs(s, tAnna, s.handleMailBoxUpdate, "PATCH", "/mail/boxes/{bid}", "/mail/boxes/1", body); code != 200 {
			t.Fatal(code, out)
		}
	}
	forwards := func() (info, plain int) {
		spec, err := s.mailSpec()
		if err != nil {
			t.Fatal(err)
		}
		return len(spec.Domains[0].Boxes[0].Forward), len(spec.Domains[0].Boxes[1].Forward)
	}
	if a, b := forwards(); a != 0 || b != 1 {
		t.Fatalf("forwards %d, %d", a, b)
	}

	// Another client cannot resume it; a change of something else keeps it.
	if resume(&User{ID: 8, Login: "bohdan", Role: "user"}) == 200 {
		t.Fatal("resumed by another client")
	}
	patch(`{"note":"n"}`)
	if a, _ := forwards(); a != 0 {
		t.Fatal("a note resumed it")
	}
	if n := s.num(t, `SELECT COUNT(*) FROM mail_boxes WHERE id = 1 AND note = 'n' AND forward = 'me@c.test' AND relay_forward = 1 AND keep_copy = 0 AND enabled = 1 AND password_hash = 'x'`); n != 1 {
		t.Fatal("the mailbox changed")
	}
	if code := resume(tAnna); code != 200 {
		t.Fatal(code)
	}
	asked := f.all("mail.watch")
	if !strings.Contains(asked[len(asked)-1], `"forget_box":"info@a.test"`) {
		t.Fatal("the old failures are kept", asked[len(asked)-1])
	}
	if a, _ := forwards(); a != 1 || strings.Contains(codes(s.mailIssues(0)), "mail_paused") {
		t.Fatal("not resumed")
	}
	if st := s.mailWatchState(); st.At == 0 || st.Relay != "relay.test" || st.Last == nil || st.Last.At != 100 {
		t.Fatalf("state: %+v", st)
	}
	s.mailRelayChanged(context.Background())
	if st := s.mailWatchState(); st.Last != nil || strings.Contains(codes(s.mailIssues(0)), "mail_relay") {
		t.Fatal("the old relay's answer is kept")
	}
	// Another address to forward to ends the pause too.
	s.must(t, `UPDATE mail_boxes SET forward_paused = 5 WHERE id = 1`)
	patch(`{"forward":["new@c.test"]}`)
	if a, _ := forwards(); a != 1 {
		t.Fatal("still paused")
	}
}

// Forwarding as the mailbox needs no relay: mail may leave directly.
func TestForwardAsBoxWithoutRelay(t *testing.T) {
	s := testServer(t, `INSERT INTO mail_domains (id, name) VALUES (1, 'a.test')`,
		`INSERT INTO mail_boxes (id, domain_id, local, password_hash) VALUES (3, 1, 'info', 'old')`)
	r := httptest.NewRequest("PATCH", "/", strings.NewReader(`{"forward":["me@b.test"],"relay_forward":true}`))
	r.SetPathValue("bid", "3")
	w := httptest.NewRecorder()
	s.handleMailBoxUpdate(w, r.WithContext(context.WithValue(r.Context(), ctxUser, &User{ID: 1, Role: "admin"})))
	if w.Code != 200 || s.num(t, `SELECT relay_forward FROM mail_boxes WHERE id = 3`) != 1 {
		t.Fatal(w.Code, w.Body)
	}
}
