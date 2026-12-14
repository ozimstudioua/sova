package panel

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"regexp"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"sova/internal/agent"
	"sova/internal/buildinfo"
	"sova/internal/sysinfo"
	"sova/internal/update"
)

// The Telegram bot: an administrator gives the panel a bot token (from
// @BotFather); each user links their chat from their profile. The panel
// polls Telegram for messages, so the server needs no public address for
// it. The bot only shows things: it changes nothing on the server.

type TelegramSettings struct {
	Token string `json:"token"`
	Bot   string `json:"bot"` // the bot's username, from getMe
	// Name stands at the top of every notification; "" is the host name.
	Name string `json:"name,omitempty"`
	// SendOnly: another panel reads this bot. Telegram hands a bot's messages
	// to one reader only, while any number may send through it.
	SendOnly bool `json:"send_only,omitempty"`
}

var tgTokenRe = regexp.MustCompile(`^[0-9]{5,15}:[A-Za-z0-9_-]{30,60}$`)

type telegram struct {
	s     *Server
	mu    sync.Mutex
	token string
	bot   string
	name  string
	// sendOnly: see TelegramSettings.
	sendOnly bool
	cancel   context.CancelFunc
	httpc    *http.Client

	conflicts  int // refusals because another program reads the bot
	conflictAt time.Time
	pending    map[int64]*tgPending // by user: chats waiting for their code
}

// tgPending is a chat number a user gave, until they repeat the code the bot
// sent there: nobody can point notifications at a chat that is not theirs.
type tgPending struct {
	chat    int64
	code    string
	tries   int
	sent    time.Time
	expires time.Time
}

const conflictKeep = 15 * time.Minute

func (t *telegram) noteConflict(now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if now.Sub(t.conflictAt) > conflictKeep {
		t.conflicts = 0
	}
	t.conflicts++
	t.conflictAt = now
}

// conflict: another program reads this bot too. One refusal alone may be
// this panel's own request from before a restart.
func (t *telegram) conflict(now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return !t.sendOnly && t.conflicts >= 2 && now.Sub(t.conflictAt) < conflictKeep
}

// label is the panel's name as the chats see it.
func (t *telegram) label() string {
	t.mu.Lock()
	name := t.name
	t.mu.Unlock()
	if name == "" {
		name = sysinfo.Collect().Hostname
	}
	return name
}

// notice sends a notification: the panel's name first, as one bot may serve
// several. Answers to buttons go to the panel that reads the bot, so one that
// only sends leaves out every button but links.
func (t *telegram) notice(chat int64, text string, kb *tgKeyboard, silent bool) {
	t.mu.Lock()
	only := t.sendOnly
	t.mu.Unlock()
	if only {
		kb = linkButtons(kb)
	}
	t.send(chat, "🖥 <b>"+esc(t.label())+"</b>\n"+text, kb, silent)
}

func linkButtons(kb *tgKeyboard) *tgKeyboard {
	if kb == nil {
		return nil
	}
	var rows [][]tgButton
	for _, r := range kb.Rows {
		var keep []tgButton
		for _, b := range r {
			if b.URL != "" {
				keep = append(keep, b)
			}
		}
		if len(keep) > 0 {
			rows = append(rows, keep)
		}
	}
	if len(rows) == 0 {
		return nil
	}
	return &tgKeyboard{Rows: rows}
}

func (t *telegram) ready() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.token != ""
}

func (t *telegram) call(ctx context.Context, token, method string, params, out any) error {
	b, _ := json.Marshal(params)
	req, err := http.NewRequestWithContext(ctx, "POST", "https://api.telegram.org/bot"+token+"/"+method, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := t.httpc.Do(req)
	if err != nil {
		// The URL holds the token: never pass it on in an error.
		return errors.New("telegram unreachable")
	}
	defer resp.Body.Close()
	var r struct {
		OK          bool            `json:"ok"`
		Description string          `json:"description"`
		Result      json.RawMessage `json:"result"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&r); err != nil {
		return fmt.Errorf("telegram: HTTP %d", resp.StatusCode)
	}
	if !r.OK {
		return errors.New("telegram: " + r.Description)
	}
	if out != nil {
		return json.Unmarshal(r.Result, out)
	}
	return nil
}

type tgButton struct {
	Text string `json:"text"`
	Data string `json:"callback_data,omitempty"`
	URL  string `json:"url,omitempty"`
}

type tgKeyboard struct {
	Rows [][]tgButton `json:"inline_keyboard"`
}

// fitTG shortens a message to what Telegram takes (4096 characters), at a
// line's end, closing a <pre> left open.
func fitTG(text string) string {
	const limit = 3900
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	r := []rune(text)[:limit]
	cut := string(r)
	if i := strings.LastIndexByte(cut, '\n'); i > 0 {
		cut = cut[:i]
	}
	if strings.Count(cut, "<pre>") > strings.Count(cut, "</pre>") {
		cut += "</pre>"
	}
	return cut + "\n…"
}

// send posts a message; errors are logged, never returned to a caller that
// cannot do anything about them.
func (t *telegram) send(chat int64, text string, kb *tgKeyboard, silent bool) {
	t.mu.Lock()
	token := t.token
	t.mu.Unlock()
	if token == "" {
		return
	}
	p := map[string]any{"chat_id": chat, "text": fitTG(text), "parse_mode": "HTML", "disable_notification": silent,
		"link_preview_options": map[string]bool{"is_disabled": true}}
	if kb != nil {
		p["reply_markup"] = kb
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := t.call(ctx, token, "sendMessage", p, nil); err != nil {
		t.s.log.Warn("telegram send", "err", err)
		if strings.Contains(err.Error(), "bot was blocked") || strings.Contains(err.Error(), "chat not found") {
			_, _ = t.s.db.Exec(`DELETE FROM telegram_links WHERE chat_id = ?`, chat)
		}
	}
}

// start (re)starts polling with the saved token.
func (t *telegram) start(ctx context.Context) {
	var st TelegramSettings
	t.s.getSetting("telegram", &st)
	t.mu.Lock()
	if t.cancel != nil {
		t.cancel()
		t.cancel = nil
	}
	t.token, t.bot, t.name, t.sendOnly = st.Token, st.Bot, st.Name, st.SendOnly
	t.conflicts = 0
	if st.Token == "" || st.SendOnly {
		t.mu.Unlock()
		return
	}
	pctx, cancel := context.WithCancel(ctx)
	t.cancel = cancel
	t.mu.Unlock()
	go t.poll(pctx, st.Token)
}

func (t *telegram) poll(ctx context.Context, token string) {
	cmds := map[string]any{"commands": []map[string]string{
		{"command": "menu", "description": "Меню / Menu"},
		{"command": "status", "description": "Стан сервера / Server status"},
		{"command": "sites", "description": "Сайти / Sites"},
		{"command": "files", "description": "Нові файли / New files"},
		{"command": "id", "description": "Номер чату / Chat number"},
	}}
	_ = t.call(ctx, token, "setMyCommands", cmds, nil)
	var offset int64
	fails := 0
	for ctx.Err() == nil {
		var ups []tgUpdate
		err := t.call(ctx, token, "getUpdates", map[string]any{"offset": offset, "timeout": 50,
			"allowed_updates": []string{"message", "callback_query"}}, &ups)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if strings.Contains(err.Error(), "Conflict") {
				t.noteConflict(time.Now())
			}
			fails++
			if fails == 3 {
				t.s.log.Warn("telegram poll", "err", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Duration(min(fails, 12)) * 5 * time.Second):
			}
			continue
		}
		fails = 0
		for _, u := range ups {
			offset = u.ID + 1
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.s.log.Error("telegram update panic", "panic", r, "stack", string(debug.Stack()))
					}
				}()
				t.handle(ctx, token, u)
			}()
		}
	}
}

type tgChat struct {
	ID   int64  `json:"id"`
	Type string `json:"type"`
}

type tgFrom struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
	First    string `json:"first_name"`
	Lang     string `json:"language_code"`
}

type tgMessage struct {
	ID   int64  `json:"message_id"`
	Chat tgChat `json:"chat"`
	From tgFrom `json:"from"`
	Text string `json:"text"`
}

type tgUpdate struct {
	ID       int64      `json:"update_id"`
	Message  *tgMessage `json:"message"`
	Callback *struct {
		ID      string     `json:"id"`
		From    tgFrom     `json:"from"`
		Message *tgMessage `json:"message"`
		Data    string     `json:"data"`
	} `json:"callback_query"`
}

// chatUser is the active panel user linked to a chat.
func (t *telegram) chatUser(chat int64) *User {
	u, err := scanUser(t.s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE status = 'active' AND id = (SELECT user_id FROM telegram_links WHERE chat_id = ?)`, chat))
	if err != nil {
		return nil
	}
	return u
}

func (t *telegram) handle(ctx context.Context, token string, up tgUpdate) {
	if m := up.Message; m != nil {
		if m.Chat.Type != "private" {
			return
		}
		cmd, arg, _ := strings.Cut(strings.TrimSpace(m.Text), " ")
		cmd, _, _ = strings.Cut(cmd, "@")
		if cmd == "/start" && arg != "" {
			t.link(m, strings.TrimSpace(arg))
			return
		}
		if cmd == "/id" { // for panels that only send through this bot
			t.send(m.Chat.ID, fmt.Sprintf("Номер чату / Chat number:\n<code>%d</code>", m.Chat.ID), nil, true)
			return
		}
		u := t.chatUser(m.Chat.ID)
		if u == nil {
			lang := "en"
			if strings.HasPrefix(m.From.Lang, "uk") || strings.HasPrefix(m.From.Lang, "ru") {
				lang = "uk"
			}
			t.send(m.Chat.ID, "🦉 "+esc(tr(lang, "tg.unlinked")), nil, false)
			return
		}
		view := strings.TrimPrefix(cmd, "/")
		if cmd == "/start" || cmd == "/help" || !strings.HasPrefix(cmd, "/") {
			view = "menu"
		}
		text, kb := t.view(ctx, u, view)
		t.send(m.Chat.ID, text, kb, true)
		return
	}
	if c := up.Callback; c != nil && c.Message != nil {
		_ = t.call(ctx, token, "answerCallbackQuery", map[string]any{"callback_query_id": c.ID}, nil)
		u := t.chatUser(c.Message.Chat.ID)
		if u == nil {
			return
		}
		view, _ := strings.CutPrefix(c.Data, "v:")
		upTo, isAll := strings.CutPrefix(view, "ackall:")
		if isAll || strings.HasPrefix(c.Data, "a:") {
			var n int64
			if isAll {
				top, _ := strconv.ParseInt(upTo, 10, 64)
				for _, e := range t.s.fileEvents(u, false, 100000) {
					if e.ID <= top {
						n += t.s.ackFiles(u, e.OwnerID, e.ID)
					}
				}
			} else {
				var owner, upTo int64
				if _, err := fmt.Sscanf(c.Data, "a:%d:%d", &owner, &upTo); err == nil {
					n = t.s.ackFiles(u, owner, upTo)
				}
			}
			if n > 0 {
				t.s.auditSystem(u.ID, "watch.ack", fmt.Sprintf("%d files, Telegram", n))
			}
			_ = t.call(ctx, token, "sendMessage", map[string]any{"chat_id": c.Message.Chat.ID, "text": "✅ " + tr(u.Lang, "watch.acked", n),
				"reply_parameters": map[string]any{"message_id": c.Message.ID}}, nil)
			if !isAll {
				return
			}
			view = "files"
		}
		text, kb := t.view(ctx, u, view)
		err := t.call(ctx, token, "editMessageText", map[string]any{"chat_id": c.Message.Chat.ID, "message_id": c.Message.ID,
			"text": fitTG(text), "parse_mode": "HTML", "reply_markup": kb, "link_preview_options": map[string]bool{"is_disabled": true}}, nil)
		if err != nil && !strings.Contains(err.Error(), "not modified") {
			t.send(c.Message.Chat.ID, text, kb, true)
		}
	}
}

// link ties a chat to the panel user who made the code.
func (t *telegram) link(m *tgMessage, code string) {
	var uid int64
	var lang string
	err := t.s.db.QueryRow(`SELECT c.user_id, u.lang FROM telegram_codes c JOIN users u ON u.id = c.user_id
		WHERE c.code = ? AND c.expires_at > unixepoch() AND u.status = 'active'`, code).Scan(&uid, &lang)
	if err != nil {
		t.send(m.Chat.ID, "🦉 "+esc(tr("uk", "tg.bad_code"))+"\n"+esc(tr("en", "tg.bad_code")), nil, false)
		return
	}
	name := m.From.Username
	if name != "" {
		name = "@" + name
	} else {
		name = m.From.First
	}
	// The code is spent and the chat moved in one go, or nothing changes.
	err = t.s.inTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`DELETE FROM telegram_codes WHERE code = ? AND user_id = ? AND expires_at > unixepoch()`, code, uid)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return errChanged
		}
		if _, err := tx.Exec(`DELETE FROM telegram_codes WHERE user_id = ?`, uid); err != nil {
			return err
		}
		return saveLink(tx, uid, m.Chat.ID, name)
	})
	if err != nil {
		t.s.log.Warn("telegram link", "err", err)
		t.send(m.Chat.ID, "🦉 "+esc(tr("uk", "tg.bad_code"))+"\n"+esc(tr("en", "tg.bad_code")), nil, false)
		return
	}
	t.s.auditSystem(uid, "telegram.link", name)
	u := t.chatUser(m.Chat.ID)
	if u == nil {
		return
	}
	text, kb := t.view(context.Background(), u, "menu")
	t.send(m.Chat.ID, "✅ "+esc(tr(lang, "tg.linked", u.Login))+"\n\n"+text, kb, false)
}

func saveLink(tx *sql.Tx, uid, chat int64, name string) error {
	if _, err := tx.Exec(`DELETE FROM telegram_links WHERE chat_id = ?`, chat); err != nil {
		return err
	}
	_, err := tx.Exec(`INSERT INTO telegram_links (user_id, chat_id, tg_name) VALUES (?, ?, ?)
		ON CONFLICT(user_id) DO UPDATE SET chat_id = excluded.chat_id, tg_name = excluded.tg_name, linked_at = unixepoch()`, uid, chat, clip(name, 64))
	return err
}

// ---- views ----

func btn(text, view string) tgButton { return tgButton{Text: text, Data: "v:" + view} }

func (t *telegram) navKeyboard(l, view string) *tgKeyboard {
	return &tgKeyboard{Rows: [][]tgButton{{btn("🔄 "+tr(l, "tg.refresh"), view), btn("☰ "+tr(l, "tg.menu"), "menu")}}}
}

func (t *telegram) view(ctx context.Context, u *User, view string) (string, *tgKeyboard) {
	l := u.Lang
	admin := u.IsAdmin()
	var body string
	switch view {
	case "status":
		body = t.viewStatus(ctx, u)
	case "sites":
		body = t.viewSites(u)
	case "ssl":
		body = t.viewSSL(u)
	case "files":
		body = t.viewFiles(u)
	case "backups":
		if admin {
			body = t.viewBackups(l)
		}
	case "services":
		if admin {
			body = t.viewServices(ctx, l)
		}
	case "top":
		if admin {
			body = t.viewTop(ctx, l)
		}
	}
	if body == "" {
		rows := [][]tgButton{
			{btn("📊 "+tr(l, "tg.v.status"), "status"), btn("🌐 "+tr(l, "tg.v.sites"), "sites")},
			{btn("🔒 SSL", "ssl"), btn("🛡 "+tr(l, "tg.v.files"), "files")},
		}
		if admin {
			rows = append(rows,
				[]tgButton{btn("💾 "+tr(l, "tg.v.backups"), "backups"), btn("⚙️ "+tr(l, "tg.v.services"), "services")},
				[]tgButton{btn("🔥 "+tr(l, "tg.v.top"), "top")})
		}
		return "🦉 <b>SOVA</b> · " + esc(t.label()) + "\n" + esc(tr(l, "tg.menu_hint")), &tgKeyboard{Rows: rows}
	}
	kb := t.navKeyboard(l, view)
	if view == "files" {
		// Only what this message shows: files found after it stay unread.
		var top int64
		for _, e := range t.s.fileEvents(u, false, 100000) {
			top = max(top, e.ID)
		}
		if top > 0 {
			kb.Rows = append([][]tgButton{{btn("✅ "+tr(l, "watch.ack"), fmt.Sprintf("ackall:%d", top))}}, kb.Rows...)
		}
	}
	return body, kb
}

func bar(pct float64) string {
	n := int(pct/10 + 0.5)
	n = max(0, min(10, n))
	return strings.Repeat("▰", n) + strings.Repeat("▱", 10-n)
}

func durText(l string, sec int64) string {
	d, h, m := sec/86400, sec%86400/3600, sec%3600/60
	if l == "uk" {
		if d > 0 {
			return fmt.Sprintf("%d дн %d год", d, h)
		}
		return fmt.Sprintf("%d год %d хв", h, m)
	}
	if d > 0 {
		return fmt.Sprintf("%dd %dh", d, h)
	}
	return fmt.Sprintf("%dh %dm", h, m)
}

func (t *telegram) viewStatus(ctx context.Context, u *User) string {
	l := u.Lang
	s := t.s
	info := sysinfo.Collect()
	var b strings.Builder
	fmt.Fprintf(&b, "📊 <b>%s</b>\n<i>%s · SOVA %s</i>\n\n", esc(info.Hostname), esc(info.OS), esc(buildinfo.Version))
	fmt.Fprintf(&b, "⏱ %s: %s\n", esc(tr(l, "tg.uptime")), durText(l, info.Uptime))
	if m, ok := s.metrics.Latest(); ok {
		fmt.Fprintf(&b, "🧠 %s: <b>%.0f%%</b> · %s %.2f %.2f %.2f\n<code>%s</code>\n", esc(tr(l, "tg.cpu")), m.CPU, esc(tr(l, "tg.load")), m.Load1, m.Load5, m.Load15, bar(m.CPU))
		if m.MemTotal > 0 {
			pct := float64(m.MemUsed) / float64(m.MemTotal) * 100
			fmt.Fprintf(&b, "🧮 %s: <b>%s</b> / %s (%.0f%%)\n<code>%s</code>\n", esc(tr(l, "tg.mem")), sizeText(l, int64(m.MemUsed)), sizeText(l, int64(m.MemTotal)), pct, bar(pct))
		}
	}
	for _, d := range info.Disks {
		if d.Used+d.Free == 0 {
			continue
		}
		pct := float64(d.Used) / float64(d.Used+d.Free) * 100
		fmt.Fprintf(&b, "💽 %s %s: <b>%s</b> / %s (%.0f%%)\n<code>%s</code>\n", esc(tr(l, "tg.disk")), esc(d.Mount), sizeText(l, int64(d.Used)), sizeText(l, int64(d.Total)), pct, bar(pct))
	}
	issues, summary := s.systemIssues(ctx, info, u.IsAdmin())
	if summary != nil {
		fmt.Fprintf(&b, "⚙️ %s: %d / %d\n", esc(tr(l, "tg.services_up")), summary["active"], summary["total"])
	}
	if !u.IsAdmin() {
		us := s.usage(u.ID)
		fmt.Fprintf(&b, "\n🌐 %s: %d · 💾 %s: %s\n", esc(tr(l, "tg.v.sites")), us.count("sites"), esc(tr(l, "tg.disk")), sizeText(l, us.DiskBytes))
	}
	if u.IsAdmin() {
		if latest, _, _ := latestRelease(ctx, 6*time.Hour); update.Newer(latest, buildinfo.Version) {
			fmt.Fprintf(&b, "🆕 %s\n", esc(tr(l, "update.available", latest, buildinfo.Version)))
		}
	}
	if len(issues) > 0 {
		b.WriteString("\n")
		for _, i := range issues {
			icon := "⚠️"
			if i.Level == "critical" {
				icon = "🔴"
			}
			fmt.Fprintf(&b, "%s %s\n", icon, esc(issueText(l, i)))
		}
	} else {
		fmt.Fprintf(&b, "\n✅ %s\n", esc(tr(l, "tg.all_ok")))
	}
	return b.String()
}

// userScope limits a query over sysusers u to what a user may see.
func userScope(user *User) (string, []any) {
	if user.IsAdmin() {
		return "1=1", nil
	}
	return "u.panel_user_id = ?", []any{user.ID}
}

func (t *telegram) viewSites(user *User) string {
	l := user.Lang
	where, args := userScope(user)
	rows, err := t.s.db.Query(`SELECT s.domain, s.mode, s.php_version, s.enabled, s.status, COALESCE(c.not_after, 0), u.name`+siteFrom+`WHERE s.trashed = 0 AND `+where+` ORDER BY s.domain`, args...)
	if err != nil {
		return "🌐 " + esc(tr(l, "error"))
	}
	defer rows.Close()
	var b strings.Builder
	fmt.Fprintf(&b, "🌐 <b>%s</b>\n\n", esc(tr(l, "tg.v.sites")))
	n := 0
	for rows.Next() {
		var domain, mode, php, status, owner string
		var enabled bool
		var notAfter int64
		if rows.Scan(&domain, &mode, &php, &enabled, &status, &notAfter, &owner) != nil {
			continue
		}
		n++
		icon := "🟢"
		switch {
		case status == "error":
			icon = "🔴"
		case !enabled:
			icon = "⚪"
		case status != "active":
			icon = "🟡"
		}
		kind := tr(l, "tg.mode."+mode)
		if strings.Contains(mode, "php") || mode == "apache" {
			kind += " " + php
		}
		lock := ""
		if notAfter > 0 {
			lock = " · 🔒 " + daysLeft(l, notAfter)
		}
		fmt.Fprintf(&b, "%s <b>%s</b>\n    %s%s", icon, esc(domain), esc(kind), lock)
		if user.IsAdmin() {
			fmt.Fprintf(&b, " · 👤 %s", esc(owner))
		}
		b.WriteString("\n")
	}
	if n == 0 {
		b.WriteString(esc(tr(l, "tg.none")))
	}
	return b.String()
}

func daysLeft(l string, notAfter int64) string {
	d := int((time.Until(time.Unix(notAfter, 0)).Hours() + 23) / 24)
	if d < 0 {
		return tr(l, "tg.expired")
	}
	return tr(l, "tg.days_left", d)
}

func (t *telegram) viewSSL(user *User) string {
	l := user.Lang
	where, args := userScope(user)
	rows, err := t.s.db.Query(`SELECT s.domain, c.status, c.not_after, c.issuer, c.auto_renew, c.error`+siteFrom+`WHERE c.site_id IS NOT NULL AND s.trashed = 0 AND `+where+` ORDER BY c.not_after`, args...)
	if err != nil {
		return "🔒 " + esc(tr(l, "error"))
	}
	defer rows.Close()
	var b strings.Builder
	b.WriteString("🔒 <b>SSL</b>\n\n")
	n := 0
	for rows.Next() {
		var domain, status, issuer, errText string
		var notAfter int64
		var auto bool
		if rows.Scan(&domain, &status, &notAfter, &issuer, &auto, &errText) != nil {
			continue
		}
		n++
		left := time.Until(time.Unix(notAfter, 0))
		icon := "🟢"
		switch {
		case status == "error" || notAfter > 0 && left < 7*24*time.Hour:
			icon = "🔴"
		case notAfter > 0 && left < 21*24*time.Hour:
			icon = "🟡"
		case notAfter == 0:
			icon = "⏳"
		}
		fmt.Fprintf(&b, "%s <b>%s</b>\n    ", icon, esc(domain))
		if notAfter > 0 {
			fmt.Fprintf(&b, "%s · %s", unixLocal(notAfter).Format("02.01.2006"), esc(daysLeft(l, notAfter)))
		} else {
			b.WriteString(esc(tr(l, "tg.ssl_pending")))
		}
		if issuer != "" {
			fmt.Fprintf(&b, " · %s", esc(issuer))
		}
		if status == "error" && errText != "" {
			fmt.Fprintf(&b, "\n    <i>%s</i>", esc(clip(errText, 160)))
		}
		b.WriteString("\n")
	}
	if n == 0 {
		b.WriteString(esc(tr(l, "tg.none")))
	}
	return b.String()
}

func (t *telegram) viewBackups(l string) string {
	rows, err := t.s.db.Query(`SELECT p.name, p.frequency, p.enabled,
		(SELECT b.status FROM backups b WHERE b.plan_id = p.id ORDER BY b.created_at DESC LIMIT 1),
		(SELECT b.created_at FROM backups b WHERE b.plan_id = p.id ORDER BY b.created_at DESC LIMIT 1),
		(SELECT b.size FROM backups b WHERE b.plan_id = p.id ORDER BY b.created_at DESC LIMIT 1),
		(SELECT COUNT(*) FROM backups b WHERE b.plan_id = p.id AND b.status IN ('done', 'partial'))
		FROM backup_plans p WHERE p.user_id IS NULL ORDER BY p.name`)
	if err != nil {
		return "💾 " + esc(tr(l, "error"))
	}
	defer rows.Close()
	var b strings.Builder
	fmt.Fprintf(&b, "💾 <b>%s</b>\n\n", esc(tr(l, "tg.v.backups")))
	n := 0
	for rows.Next() {
		var name, freq string
		var enabled bool
		var status *string
		var at, size *int64
		var copies int
		if rows.Scan(&name, &freq, &enabled, &status, &at, &size, &copies) != nil {
			continue
		}
		n++
		icon := map[string]string{"done": "🟢", "partial": "🟠", "failed": "🔴", "running": "⏳"}[deref(status)]
		if icon == "" {
			icon = "⚪"
		}
		fmt.Fprintf(&b, "%s <b>%s</b> · %s\n", icon, esc(name), esc(tr(l, "tg.freq."+freq)))
		if at != nil {
			fmt.Fprintf(&b, "    %s %s", esc(tr(l, "tg.last")), unixLocal(*at).Format("02.01 15:04"))
			if size != nil && *size > 0 {
				fmt.Fprintf(&b, " · %s", sizeText(l, *size))
			}
			fmt.Fprintf(&b, " · %s: %d\n", esc(tr(l, "tg.copies")), copies)
		} else {
			fmt.Fprintf(&b, "    %s\n", esc(tr(l, "tg.never")))
		}
	}
	if n == 0 {
		b.WriteString(esc(tr(l, "tg.none")))
	}
	return b.String()
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func (t *telegram) viewServices(ctx context.Context, l string) string {
	list, err := t.s.services(ctx, true)
	if err != nil {
		return "⚙️ " + esc(tr(l, "issue.agent_down"))
	}
	sort.SliceStable(list, func(i, j int) bool { return (list[i].Active == "failed") && list[j].Active != "failed" })
	var b strings.Builder
	fmt.Fprintf(&b, "⚙️ <b>%s</b>\n\n", esc(tr(l, "tg.v.services")))
	for _, sv := range list {
		icon := "🟢"
		switch sv.Active {
		case "failed":
			icon = "🔴"
		case "active":
		default:
			icon = "⚪"
		}
		fmt.Fprintf(&b, "%s %s", icon, esc(sv.Name))
		if sv.MemoryBytes > 0 {
			fmt.Fprintf(&b, " · %s", sizeText(l, int64(sv.MemoryBytes)))
		}
		b.WriteString("\n")
	}
	return b.String()
}

// viewTop: what each owner's PHP uses, measured over a second.
func (t *telegram) viewTop(ctx context.Context, l string) string {
	rows, err := t.s.db.Query(`SELECT o.name, COALESCE(p.cpu_percent, 0), COALESCE(p.memory_mb, 0) FROM sysusers o
		LEFT JOIN users u ON u.id = o.panel_user_id LEFT JOIN hosting_plans p ON p.id = u.plan_id ORDER BY o.name`)
	if err != nil {
		return "🔥 " + esc(tr(l, "error"))
	}
	type own struct {
		name     string
		cpu, mem int
	}
	var owners []own
	var names []string
	for rows.Next() {
		var o own
		if rows.Scan(&o.name, &o.cpu, &o.mem) == nil {
			owners = append(owners, o)
			names = append(names, o.name)
		}
	}
	rows.Close()
	var a, b map[string]agent.OwnerUsage
	if t.s.agent.Call(ctx, "limits.usage", map[string]any{"owners": names}, &a) != nil {
		return "🔥 " + esc(tr(l, "issue.agent_down"))
	}
	start := time.Now()
	time.Sleep(time.Second)
	_ = t.s.agent.Call(ctx, "limits.usage", map[string]any{"owners": names}, &b)
	wall := float64(time.Since(start).Microseconds())
	type row struct {
		own
		pct float64
		mem int64
	}
	var list []row
	for _, o := range owners {
		r := row{own: o, mem: b[o.name].MemBytes}
		if d := b[o.name].CPUUsec - a[o.name].CPUUsec; d > 0 && wall > 0 {
			r.pct = float64(d) / wall * 100
		}
		list = append(list, r)
	}
	sort.SliceStable(list, func(i, j int) bool {
		return list[i].pct > list[j].pct || list[i].pct == list[j].pct && list[i].mem > list[j].mem
	})
	var sb strings.Builder
	fmt.Fprintf(&sb, "🔥 <b>%s</b>\n<i>%s</i>\n\n", esc(tr(l, "tg.v.top")), esc(tr(l, "tg.top_hint")))
	for _, r := range list {
		cpuLim, memLim := "∞", "∞"
		if r.cpu > 0 {
			cpuLim = fmt.Sprintf("%d%%", r.cpu)
		}
		if r.own.mem > 0 {
			memLim = sizeText(l, int64(r.own.mem)<<20)
		}
		fmt.Fprintf(&sb, "👤 <b>%s</b>\n    🧠 %.0f%% / %s · 🧮 %s / %s\n", esc(r.name), r.pct, cpuLim, sizeText(l, r.mem), memLim)
	}
	if len(list) == 0 {
		sb.WriteString(esc(tr(l, "tg.none")))
	}
	return sb.String()
}

// ---- API ----

func randomCode(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func maskToken(tok string) string {
	if i := strings.IndexByte(tok, ':'); i > 0 {
		return tok[:i] + ":••••••••"
	}
	return ""
}

func (s *Server) handleTelegramGet(w http.ResponseWriter, r *http.Request) {
	var st TelegramSettings
	s.getSetting("telegram", &st)
	writeJSON(w, 200, map[string]any{"configured": st.Token != "", "bot": st.Bot, "token": maskToken(st.Token),
		"linked": s.countLinks(), "name": st.Name, "host": sysinfo.Collect().Hostname,
		"send_only": st.SendOnly, "conflict": s.tg.conflict(time.Now())})
}

func (s *Server) countLinks() int {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM telegram_links`).Scan(&n)
	return n
}

func (s *Server) handleTelegramSave(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token    string `json:"token"` // "" keeps the bot that is set
		Name     string `json:"name"`
		SendOnly bool   `json:"send_only"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	var old TelegramSettings
	s.getSetting("telegram", &old)
	in.Token = strings.TrimSpace(in.Token)
	if in.Token == "" {
		in.Token = old.Token
	}
	in.Name = clip(strings.Join(strings.Fields(in.Name), " "), 60)
	if !tgTokenRe.MatchString(in.Token) {
		apiError(w, 400, "invalid_token")
		return
	}
	var me struct {
		Username string `json:"username"`
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if err := s.tg.call(ctx, in.Token, "getMe", map[string]any{}, &me); err != nil {
		apiError(w, 400, "telegram_error", err.Error())
		return
	}
	if old.Bot != "" && old.Bot != me.Username {
		// Chats belong to a bot: a new bot starts with none.
		_, _ = s.db.Exec(`DELETE FROM telegram_links`)
	}
	if err := s.setSetting("telegram", TelegramSettings{Token: in.Token, Bot: me.Username, Name: in.Name, SendOnly: in.SendOnly}); err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, userFrom(r), "telegram.bot", "@"+me.Username, true, "")
	s.tg.start(s.ctx)
	writeJSON(w, 200, map[string]string{"bot": me.Username})
}

func (s *Server) handleTelegramDelete(w http.ResponseWriter, r *http.Request) {
	_ = s.setSetting("telegram", TelegramSettings{})
	_, _ = s.db.Exec(`DELETE FROM telegram_links`)
	s.audit(r, userFrom(r), "telegram.bot_remove", "", true, "")
	s.tg.start(s.ctx)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleMyTelegram(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	var st TelegramSettings
	s.getSetting("telegram", &st)
	out := map[string]any{"bot": st.Bot, "cats": noticeCats, "linked": nil, "muted": []string{}, "send_only": st.SendOnly}
	var name, mutedList string
	var at int64
	if s.db.QueryRow(`SELECT tg_name, muted, linked_at FROM telegram_links WHERE user_id = ?`, u.ID).Scan(&name, &mutedList, &at) == nil {
		out["linked"] = map[string]any{"name": name, "at": at}
		if mutedList != "" {
			out["muted"] = strings.Split(mutedList, ",")
		}
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleMyTelegramLink(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	var st TelegramSettings
	s.getSetting("telegram", &st)
	if st.Bot == "" || st.SendOnly {
		apiError(w, 409, "telegram_off")
		return
	}
	code := randomCode(12)
	_, _ = s.db.Exec(`DELETE FROM telegram_codes WHERE user_id = ? OR expires_at < unixepoch()`, u.ID)
	_, _ = s.db.Exec(`INSERT INTO telegram_codes (code, user_id, expires_at) VALUES (?, ?, unixepoch() + 900)`, code, u.ID)
	writeJSON(w, 200, map[string]string{"url": "https://t.me/" + st.Bot + "?start=" + code})
}

// handleMyTelegramCode has the bot send a code to the chat whose number the
// user gave: the way to link when another panel reads the bot.
func (s *Server) handleMyTelegramCode(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Chat string `json:"chat"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	chat, err := strconv.ParseInt(strings.TrimSpace(in.Chat), 10, 64)
	if err != nil || chat <= 0 {
		apiError(w, 400, "tg_chat")
		return
	}
	u := userFrom(r)
	t := s.tg
	n, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	now := time.Now()
	t.mu.Lock()
	token := t.token
	if p := t.pending[u.ID]; token != "" && p != nil && now.Sub(p.sent) < 30*time.Second {
		t.mu.Unlock()
		apiError(w, 429, "tg_wait")
		return
	}
	p := &tgPending{chat: chat, code: fmt.Sprintf("%06d", n), sent: now, expires: now.Add(10 * time.Minute)}
	if token != "" {
		if t.pending == nil {
			t.pending = map[int64]*tgPending{}
		}
		t.pending[u.ID] = p
	}
	t.mu.Unlock()
	if token == "" {
		apiError(w, 409, "telegram_off")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	text := "🖥 <b>" + esc(t.label()) + "</b>\n" + esc(tr(u.Lang, "tg.code")) + "\n<code>" + p.code + "</code>"
	if err := t.call(ctx, token, "sendMessage", map[string]any{"chat_id": chat, "text": text, "parse_mode": "HTML"}, nil); err != nil {
		t.mu.Lock()
		delete(t.pending, u.ID)
		t.mu.Unlock()
		apiError(w, 400, "tg_chat_closed", strings.TrimPrefix(err.Error(), "telegram: "))
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// takePending spends a code: the chat it was sent to, or 0.
func (t *telegram) takePending(uid int64, code string, now time.Time) int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	p := t.pending[uid]
	if p == nil {
		return 0
	}
	p.tries++
	ok := subtle.ConstantTimeCompare([]byte(p.code), []byte(code)) == 1 && now.Before(p.expires)
	if ok || p.tries >= 5 || !now.Before(p.expires) {
		delete(t.pending, uid)
	}
	if !ok {
		return 0
	}
	return p.chat
}

func (s *Server) handleMyTelegramConfirm(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Code string `json:"code"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	u := userFrom(r)
	chat := s.tg.takePending(u.ID, strings.TrimSpace(in.Code), time.Now())
	if chat == 0 {
		apiError(w, 400, "tg_code")
		return
	}
	s.tg.mu.Lock()
	token := s.tg.token
	s.tg.mu.Unlock()
	var who struct {
		Username string `json:"username"`
		First    string `json:"first_name"`
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	_ = s.tg.call(ctx, token, "getChat", map[string]any{"chat_id": chat}, &who)
	name := who.First
	if who.Username != "" {
		name = "@" + who.Username
	}
	if name == "" {
		name = strconv.FormatInt(chat, 10)
	}
	if err := s.inTx(func(tx *sql.Tx) error { return saveLink(tx, u.ID, chat, name) }); err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, u, "telegram.link", name, true, "")
	s.tg.notice(chat, "✅ "+esc(tr(u.Lang, "tg.linked", u.Login)), nil, false)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleMyTelegramUnlink(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	_, _ = s.db.Exec(`DELETE FROM telegram_links WHERE user_id = ?`, u.ID)
	s.audit(r, u, "telegram.unlink", "", true, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleMyTelegramPrefs(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Muted []string `json:"muted"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	var keep []string
	for _, c := range in.Muted {
		for _, k := range noticeCats {
			if c == k {
				keep = append(keep, c)
			}
		}
	}
	_, _ = s.db.Exec(`UPDATE telegram_links SET muted = ? WHERE user_id = ?`, strings.Join(keep, ","), userFrom(r).ID)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleMyTelegramTest(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	var chat int64
	if s.db.QueryRow(`SELECT chat_id FROM telegram_links WHERE user_id = ?`, u.ID).Scan(&chat) != nil {
		apiError(w, 409, "telegram_off")
		return
	}
	s.tg.notice(chat, "🦉 "+esc(tr(u.Lang, "test")), nil, false)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// viewFiles lists new files the watcher found and nobody looked at yet.
func (t *telegram) viewFiles(user *User) string {
	l := user.Lang
	list := t.s.fileEvents(user, false, 2000)
	var b strings.Builder
	fmt.Fprintf(&b, "🛡 <b>%s</b>\n", esc(tr(l, "tg.v.files")))
	if len(list) == 0 {
		b.WriteString("\n" + esc(tr(l, "watch.none")))
		return b.String()
	}
	fmt.Fprintf(&b, "<i>%s</i>\n", esc(tr(l, "watch.list_hint")))
	group := ""
	for i, e := range list {
		if i == 30 {
			fmt.Fprintf(&b, "\n… %s", esc(tr(l, "watch.more", len(list)-30)))
			break
		}
		g := e.Owner
		if e.OwnerID == 0 {
			g = tr(l, "sys.group")
		}
		if e.Site != "" {
			g = e.Site
		}
		if g != group {
			group = g
			fmt.Fprintf(&b, "\n<b>%s</b>\n", esc(g))
		}
		mark := ""
		if e.Change == "modified" {
			mark = " ✏️"
		}
		icon := kindIcon[e.Kind]
		if e.OwnerID == 0 {
			icon = sysKindIcon[e.Kind]
		}
		fmt.Fprintf(&b, "%s <code>%s</code>%s · %s\n", icon, esc(clip(e.Path, 100)), mark, unixLocal(e.FoundAt).Format("02.01 15:04"))
	}
	return b.String()
}
