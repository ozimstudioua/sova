package panel

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"sova/internal/metrics"
)

// fakeSupport is the product site as far as requests go.
type fakeSupport struct {
	sync.Mutex
	down    bool
	refuse  string
	got     []map[string]any
	status  string
	answers []supportAnswer
}

func (f *fakeSupport) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.Lock()
	defer f.Unlock()
	var in map[string]any
	_ = json.NewDecoder(r.Body).Decode(&in)
	switch {
	case f.down:
		w.WriteHeader(503)
		return
	case f.refuse != "":
		writeJSON(w, 400, map[string]string{"error": f.refuse})
		return
	}
	switch in["act"] {
	case "sync":
		var out []any
		for _, t := range in["tickets"].([]any) {
			after := int64(t.(map[string]any)["after"].(float64))
			list := []supportAnswer{}
			for _, a := range f.answers {
				if a.ID > after {
					list = append(list, a)
				}
			}
			out = append(out, map[string]any{"status": f.status, "messages": list})
		}
		writeJSON(w, 200, map[string]any{"tickets": out})
	case "file":
		_, _ = w.Write([]byte("\x89PNG\r\n\x1a\nanswer"))
	default:
		f.got = append(f.got, in)
		writeJSON(w, 200, map[string]any{"number": 12, "status": f.status})
	}
}

func (s *Server) ticketCall(t *testing.T, h http.HandlerFunc, u *User, id string, body any) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(body)
	r := httptest.NewRequest("POST", "/api/support", bytes.NewReader(b))
	r.SetPathValue("id", id)
	r = r.WithContext(context.WithValue(r.Context(), ctxUser, u))
	w := httptest.NewRecorder()
	h(w, r)
	return w
}

func TestTickets(t *testing.T) {
	site := &fakeSupport{status: "new", down: true}
	srv := httptest.NewServer(site)
	defer srv.Close()
	t.Setenv("SOVA_MODULES_URL", srv.URL)
	s := testServer(t, `INSERT INTO users (id, login, role, password_hash, email, first_name, lang) VALUES (1, 'boss', 'admin', 'x', 'boss@example.com', 'Олена', 'uk')`,
		`INSERT INTO tasks (kind, target, status, error) VALUES ('site.create', 'shop.example', 'failed', 'nginx said no')`)
	s.wakeTicket = make(chan struct{}, 1)
	s.metrics = &metrics.Collector{}
	u := &User{ID: 1, Login: "boss", Role: "admin", Email: "boss@example.com"}
	ctx := context.Background()

	for name, in := range map[string]map[string]any{
		"no text":     {"kind": "bug", "subject": "Broken", "body": " "},
		"no subject":  {"kind": "bug", "subject": "x", "body": "text"},
		"wrong kind":  {"kind": "spam", "subject": "Broken", "body": "text"},
		"wrong area":  {"kind": "bug", "area": "<b>", "subject": "Broken", "body": "text"},
		"empty file":  {"kind": "bug", "subject": "Broken", "body": "text", "files": []any{map[string]string{"name": "a", "data": ""}}},
		"large files": {"kind": "bug", "subject": "Broken", "body": "text", "files": []any{map[string]any{"name": "a", "data": make([]byte, ticketBytes+1)}}},
	} {
		if w := s.ticketCall(t, s.handleTicketCreate, u, "", in); w.Code != 400 {
			t.Errorf("%s: HTTP %d", name, w.Code)
		}
	}
	w := s.ticketCall(t, s.handleTicketCreate, u, "", map[string]any{"kind": "bug", "area": "sites", "area_name": "Сайти", "subject": "Broken  site", "body": "It fails",
		"diag": true, "files": []any{map[string]string{"name": "../a.png", "data": base64.StdEncoding.EncodeToString([]byte("pic"))}}})
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}

	// The site is away: the request waits, and says so.
	if s.sendTickets(ctx) || s.ticketPause(time.Now()) != 0 {
		t.Fatal("sent to nowhere")
	}
	var state, problem string
	read := func() {
		t.Helper()
		if err := s.db.QueryRow(`SELECT t.status, t.error FROM support_tickets t WHERE id = 1`).Scan(&state, &problem); err != nil {
			t.Fatal(err)
		}
	}
	if read(); problem != "offline" {
		t.Fatal(problem)
	}
	site.down = false
	if !s.sendTickets(ctx) || s.sendTickets(ctx) {
		t.Fatal("not sent exactly once")
	}
	got := site.got[0]
	diag, _ := json.Marshal(got["diag"])
	if got["act"] != "new" || got["panel"] != s.panelID() || got["email"] != "boss@example.com" || got["subject"] != "Broken site" || !strings.Contains(string(diag), "nginx said no") {
		t.Fatalf("sent %v", got)
	}
	if f := got["files"].([]any)[0].(map[string]any); f["name"] != ".._a.png" || f["data"] != "cGlj" {
		t.Fatalf("file %v", f)
	}
	if read(); problem != "" || s.ticketPause(time.Now()) != time.Minute {
		t.Fatal("still waiting", problem)
	}

	// An answer comes once, unread until somebody looks.
	site.status, site.answers = "active", []supportAnswer{{ID: 5, Body: "Try again", At: 100, Files: []ticketFile{{ID: 9, Name: "how.png", Size: 14}}}}
	for range 2 {
		if err := s.takeAnswers(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if s.ticketsUnread() != 1 {
		t.Fatal("not unread")
	}
	w = s.ticketCall(t, s.handleTicket, u, "1", nil)
	var page struct {
		Ticket   ticket          `json:"ticket"`
		Messages []ticketMessage `json:"messages"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &page)
	if len(page.Messages) != 2 || page.Messages[1].Body != "Try again" || page.Ticket.Status != "active" || !page.Ticket.Mine || s.ticketsUnread() != 0 {
		t.Fatalf("%s", w.Body)
	}
	w = s.ticketCall(t, s.handleTicketFile, u, "2", nil)
	if b, _ := io.ReadAll(w.Body); w.Code != 200 || !strings.HasSuffix(string(b), "answer") || w.Header().Get("Content-Type") != "image/png" {
		t.Fatal(w.Code, w.Header())
	}
	// Ours is no picture, whatever its name says: it is only downloaded.
	if w = s.ticketCall(t, s.handleTicketFile, u, "1", nil); !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment") {
		t.Fatal(w.Header())
	}

	// Closed here while the site still thinks it is open.
	site.down = true
	s.ticketCall(t, s.handleTicketClose, u, "1", nil)
	s.sendTickets(ctx)
	site.down = false
	if err := s.takeAnswers(ctx); err != nil {
		t.Fatal(err)
	}
	if read(); state != "closed" {
		t.Fatal("the site's old state won")
	}
	s.sendTickets(ctx)
	if last := site.got[len(site.got)-1]; last["act"] != "close" {
		t.Fatal(last)
	}
	// Writing opens it again.
	s.ticketCall(t, s.handleTicketMessage, u, "1", map[string]any{"body": "One more"})
	if read(); state != "active" {
		t.Fatal(state)
	}
	// What the site will not take is not sent for ever.
	site.refuse = "unknown_ticket"
	s.sendTickets(ctx)
	if read(); problem != "unknown_ticket" {
		t.Fatal(problem)
	}
	site.refuse = ""
	n := len(site.got)
	s.sendTickets(ctx)
	if len(site.got) != n {
		t.Fatal("a refused message is sent again")
	}
}
