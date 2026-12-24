package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The mail watch follows Postfix's journal and counts what a mail loop looks
// like: the same letter's failures returning to one mailbox, the same two
// addresses writing to each other without end, a relay that refuses
// everything. The panel asks once a minute and decides what to do.

const (
	mailWatchWindow = 10 * time.Minute
	mailWatchKeep   = 50000 // deliveries remembered at most
	mailWatchPairs  = 20    // a pair of addresses is reported from this many letters
	relayStreakAge  = 24 * time.Hour
)

type MailWatchParams struct {
	Relay string `json:"relay"` // the relay's host name, "" without one
	// What was put right and is to be counted anew.
	ForgetBox   string `json:"forget_box"`
	ForgetRelay bool   `json:"forget_relay"`
}

// MailPair is the letters from one address to another in the last ten minutes.
type MailPair struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Count  int    `json:"count"`
	Failed int    `json:"failed"` // returned to the sender
	Reason string `json:"reason"` // the last answer of the refusing server
}

// MailRefusal is a relay's unbroken run of the same refusal.
type MailRefusal struct {
	Count  int    `json:"count"`
	Since  int64  `json:"since"`
	Reason string `json:"reason"`
}

// MailRelayed is what the relay did with the last letter given to it.
type MailRelayed struct {
	At     int64  `json:"at"`
	OK     bool   `json:"ok"`
	Reason string `json:"reason"` // its answer, when not taken
}

type MailWatchResult struct {
	Bounces map[string]int `json:"bounces"` // failure notices received, by address
	Pairs   []MailPair     `json:"pairs"`
	Relay   *MailRefusal   `json:"relay"`
	Last    *MailRelayed   `json:"last"`
}

type mailDelivery struct {
	at       time.Time
	id       string
	from, to string
	failed   bool
	reason   string
}

type mailWatcher struct {
	mu      sync.Mutex
	cursor  string
	readAt  time.Time
	senders map[string]string // queue id → envelope sender, while queued
	list    []mailDelivery
	relay   string
	refusal MailRefusal
	refused map[string]bool // the letters counted in refusal
	key     string          // refusal.Reason without what differs per letter
	last    time.Time       // the last of them
	relayed *MailRelayed
	started time.Time // refusals are counted from here on
}

var mailWatch mailWatcher

var (
	mailQueuedRe    = regexp.MustCompile(`^([0-9A-Za-z]{6,20}): from=<([^>]*)>`)
	mailRemovedRe   = regexp.MustCompile(`^([0-9A-Za-z]{6,20}): removed$`)
	mailDeliveredRe = regexp.MustCompile(`^([0-9A-Za-z]{6,20}): to=<([^>]*)>(?:, orig_to=<([^>]*)>)?, relay=([^,]+), .*?status=(sent|bounced|deferred) \((.*)\)$`)
	mailVaryingRe   = regexp.MustCompile(`\S*[0-9@]\S*`)
)

func (m *mailWatcher) reset() {
	m.senders, m.list, m.refused = map[string]string{}, nil, map[string]bool{}
	m.forgetRelay()
}

func (m *mailWatcher) forgetRelay() {
	m.refusal, m.refused, m.key = MailRefusal{}, map[string]bool{}, ""
}

func (m *mailWatcher) forgetBox(addr string) {
	keep := m.list[:0]
	for _, d := range m.list {
		if d.from != addr && d.to != addr {
			keep = append(keep, d)
		}
	}
	m.list = keep
}

// serverAnswer is what the other server said, without who and when.
func serverAnswer(text string) string {
	if _, said, ok := strings.Cut(text, " said: "); ok {
		text = said
	}
	if i := strings.LastIndex(text, " (in reply to "); i > 0 {
		text = text[:i]
	}
	if r := []rune(text); len(r) > 300 {
		text = string(r[:300]) + "…"
	}
	return text
}

// line takes in one message of the Postfix service named by its syslog tag.
func (m *mailWatcher) line(service, msg string, at time.Time) {
	if strings.HasSuffix(service, "/qmgr") {
		if x := mailQueuedRe.FindStringSubmatch(msg); x != nil {
			if len(m.senders) < 2*mailWatchKeep {
				m.senders[x[1]] = strings.ToLower(x[2])
			}
		} else if x := mailRemovedRe.FindStringSubmatch(msg); x != nil {
			delete(m.senders, x[1])
		}
		return
	}
	x := mailDeliveredRe.FindStringSubmatch(msg)
	if x == nil {
		return
	}
	id, to, orig, via, status, text := x[1], strings.ToLower(x[2]), strings.ToLower(x[3]), x[4], x[5], x[6]
	if m.relay != "" && (strings.HasPrefix(via, m.relay+"[") || status != "sent" && strings.Contains(text, m.relay)) {
		m.toRelay(id, status, text, at)
	}
	from, known := m.senders[id]
	if !known || status == "deferred" {
		return
	}
	// What was sent to an address counts for it, wherever its mail goes on to.
	if orig != "" {
		to = orig
	}
	if len(m.list) >= mailWatchKeep {
		m.list = append(m.list[:0], m.list[len(m.list)/2:]...)
	}
	d := mailDelivery{at: at, id: id, from: from, to: to, failed: status == "bounced"}
	if d.failed {
		d.reason = serverAnswer(text)
	}
	m.list = append(m.list, d)
}

func (m *mailWatcher) toRelay(id, status, text string, at time.Time) {
	if status == "sent" {
		m.relayed = &MailRelayed{At: at.Unix(), OK: true}
		m.forgetRelay()
		return
	}
	reason := serverAnswer(text)
	m.relayed = &MailRelayed{At: at.Unix(), Reason: reason}
	if at.Before(m.started) {
		return
	}
	if key := mailVaryingRe.ReplaceAllString(reason, "#"); key != m.key {
		m.forgetRelay()
		m.key, m.refusal.Since = key, at.Unix()
	}
	m.refusal.Reason, m.last = reason, at
	if !m.refused[id] && len(m.refused) < mailWatchKeep {
		m.refused[id] = true
		m.refusal.Count = len(m.refused)
	}
}

func (m *mailWatcher) summary(now time.Time) MailWatchResult {
	i := 0
	for i < len(m.list) && now.Sub(m.list[i].at) > mailWatchWindow {
		i++
	}
	m.list = append(m.list[:0], m.list[i:]...)
	res := MailWatchResult{Bounces: map[string]int{}, Pairs: []MailPair{}}
	type key struct{ from, to string }
	seen := map[[3]string]bool{}
	pairs := map[key]*MailPair{}
	for _, d := range m.list {
		// A kept copy and the forwarded one are the same letter.
		k := [3]string{d.id, d.from, d.to}
		if !seen[k] {
			seen[k] = true
			if d.from == "" {
				if !d.failed {
					res.Bounces[d.to]++
				}
				continue
			}
			p := pairs[key{d.from, d.to}]
			if p == nil {
				p = &MailPair{From: d.from, To: d.to}
				pairs[key{d.from, d.to}] = p
			}
			p.Count++
			if d.failed {
				p.Failed++
				p.Reason = d.reason
			}
		}
	}
	for _, p := range pairs {
		if p.Count >= mailWatchPairs {
			res.Pairs = append(res.Pairs, *p)
		}
	}
	sort.Slice(res.Pairs, func(i, j int) bool {
		a, b := res.Pairs[i], res.Pairs[j]
		if a.Count != b.Count {
			return a.Count > b.Count
		}
		return a.From+a.To < b.From+b.To
	})
	if m.refusal.Count > 0 && now.Sub(m.last) > relayStreakAge {
		m.forgetRelay()
	}
	if m.refusal.Count > 0 {
		r := m.refusal
		res.Relay = &r
	}
	res.Last = m.relayed
	return res
}

// entries reads the journal as `journalctl -o json` prints it and returns
// the last cursor.
func (m *mailWatcher) entries(r io.Reader) (string, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	cursor := ""
	for sc.Scan() {
		var e struct {
			Cursor string `json:"__CURSOR"`
			At     string `json:"__REALTIME_TIMESTAMP"`
			Tag    string `json:"SYSLOG_IDENTIFIER"`
			Msg    any    `json:"MESSAGE"` // a list of bytes when it is not text
		}
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			continue
		}
		cursor = e.Cursor
		msg, ok := e.Msg.(string)
		us, err := strconv.ParseInt(e.At, 10, 64)
		if ok && err == nil {
			m.line(e.Tag, msg, time.UnixMicro(us))
		}
	}
	return cursor, sc.Err()
}

// read takes in what the journal has gained since the last time.
func (m *mailWatcher) read(ctx context.Context, now time.Time) error {
	if m.senders == nil {
		m.reset()
	}
	args := []string{"--no-pager", "-q", "-o", "json", "--output-fields=SYSLOG_IDENTIFIER,MESSAGE"}
	for _, t := range []string{"qmgr", "smtp", "relay/smtp", "lmtp", "pipe", "virtual", "error"} {
		args = append(args, "-t", "postfix/"+t)
	}
	if m.cursor != "" && now.Sub(m.readAt) < mailWatchWindow {
		args = append(args, "--after-cursor="+m.cursor)
	} else {
		// The start, or nobody asked for long: what is older does not count,
		// only the relay's last answer is looked for further back.
		m.started = now.Add(-mailWatchWindow)
		m.senders, m.list, m.cursor = map[string]string{}, nil, ""
		args = append(args, "--since=@"+strconv.FormatInt(now.Add(-relayStreakAge).Unix(), 10))
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "journalctl", args...)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	cursor, readErr := m.entries(out)
	if readErr != nil {
		cancel()
	}
	err = errors.Join(readErr, cmd.Wait())
	if err != nil {
		m.cursor = "" // rotated away, perhaps: from the start next time
		return err
	}
	if cursor != "" {
		m.cursor = cursor
	}
	m.readAt = now
	return nil
}

func handleMailWatch(ctx context.Context, raw json.RawMessage) (any, error) {
	var p MailWatchParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
	}
	if !fileExists("/usr/sbin/postqueue") {
		return MailWatchResult{Bounces: map[string]int{}, Pairs: []MailPair{}}, nil
	}
	m := &mailWatch
	m.mu.Lock()
	defer m.mu.Unlock()
	if relay := strings.ToLower(p.Relay); relay != m.relay {
		m.relay, m.relayed = relay, nil
		m.forgetRelay()
	}
	if err := m.read(ctx, time.Now()); err != nil {
		return nil, err
	}
	// After reading, so that nothing already in the journal comes back.
	if p.ForgetBox != "" {
		m.forgetBox(strings.ToLower(p.ForgetBox))
	}
	if p.ForgetRelay {
		m.relayed = nil
		m.forgetRelay()
	}
	return m.summary(time.Now()), nil
}
