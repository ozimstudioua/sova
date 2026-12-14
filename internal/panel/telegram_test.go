package panel

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type tgFake func(method string, p map[string]any) string

func (f tgFake) RoundTrip(r *http.Request) (*http.Response, error) {
	b, _ := io.ReadAll(r.Body)
	var p map[string]any
	_ = json.Unmarshal(b, &p)
	body := f(r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:], p)
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

// A panel that shares its bot only sends: it never reads, names itself, drops
// the buttons another panel would answer, and links a chat by a code.
func TestTelegramSendOnly(t *testing.T) {
	s := testServer(t, `INSERT INTO users (id, login, password_hash, role, lang) VALUES (7, 'boss', 'x', 'admin', 'uk')`)
	var sent []map[string]any
	var read bool
	s.tg = &telegram{s: s, httpc: &http.Client{Transport: tgFake(func(m string, p map[string]any) string {
		switch m {
		case "getUpdates":
			read = true
		case "sendMessage":
			if p["chat_id"] == float64(404) {
				return `{"ok":false,"description":"Bad Request: chat not found"}`
			}
			sent = append(sent, p)
		case "getChat":
			return `{"ok":true,"result":{"username":"boss_tg"}}`
		}
		return `{"ok":true,"result":{}}`
	})}}
	_ = s.setSetting("telegram", TelegramSettings{Token: "1:x", Bot: "b", Name: "a<b", SendOnly: true})
	s.tg.start(context.Background())
	time.Sleep(50 * time.Millisecond)
	if read {
		t.Fatal("a panel that only sends reads the bot")
	}
	u := &User{ID: 7, Login: "boss", Role: "admin", Lang: "uk"}
	post := func(h http.HandlerFunc, body string) int {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		h(w, r.WithContext(context.WithValue(r.Context(), ctxUser, u)))
		return w.Code
	}
	if c := post(s.handleMyTelegramCode, `{"chat":"-5"}`); c != 400 {
		t.Errorf("a group: %d", c)
	}
	if c := post(s.handleMyTelegramCode, `{"chat":"404"}`); c != 400 {
		t.Errorf("unknown chat: %d", c)
	}
	if c := post(s.handleMyTelegramCode, `{"chat":"55"}`); c != 200 {
		t.Fatalf("code: %d", c)
	}
	if c := post(s.handleMyTelegramCode, `{"chat":"55"}`); c != 429 {
		t.Errorf("a second code at once: %d", c)
	}
	if c := post(s.handleMyTelegramConfirm, `{"code":"nope"}`); c != 400 || s.countLinks() != 0 {
		t.Errorf("a wrong code: %d", c)
	}
	if c := post(s.handleMyTelegramConfirm, `{"code":"`+s.tg.pending[7].code+`"}`); c != 200 || s.countLinks() != 1 {
		t.Fatalf("the code: %d", c)
	}
	sent = nil
	s.tg.notice(55, "disk", &tgKeyboard{Rows: [][]tgButton{{{Text: "ack", Data: "a:1:2"}}}}, false)
	if len(sent) != 1 || sent[0]["text"] != "🖥 <b>a&lt;b</b>\ndisk" || sent[0]["reply_markup"] != nil {
		t.Errorf("notice: %v", sent)
	}
}

func TestTelegramPending(t *testing.T) {
	now := time.Now()
	tg := &telegram{pending: map[int64]*tgPending{1: {chat: 9, code: "123456", expires: now.Add(time.Minute)}}}
	for range 5 {
		if tg.takePending(1, "000000", now) != 0 {
			t.Fatal("a wrong code works")
		}
	}
	if tg.takePending(1, "123456", now) != 0 {
		t.Error("five wrong tries do not spend the code")
	}
	tg.pending[1] = &tgPending{chat: 9, code: "123456", expires: now}
	if tg.takePending(1, "123456", now) != 0 {
		t.Error("an old code works")
	}
}

func TestTelegramConflict(t *testing.T) {
	now := time.Now()
	tg := &telegram{}
	tg.noteConflict(now)
	if tg.conflict(now) {
		t.Error("one refusal is no conflict")
	}
	tg.noteConflict(now)
	if !tg.conflict(now) || tg.conflict(now.Add(time.Hour)) {
		t.Error("conflict is not told right")
	}
}
