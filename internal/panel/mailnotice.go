package panel

import (
	"golang.org/x/net/publicsuffix"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// Notifications by e-mail: the same notices as in Telegram, for the
// categories each user picked. Clients get billing mail without asking:
// invoices are what they need to pay. Mail leaves through the server's
// sendmail (Postfix from the Mail page, or any MTA), or a service directly
// (mailout.go).

var tagRe = regexp.MustCompile(`<[^>]+>`)

// plainText turns a Telegram HTML notice into plain text.
func plainText(s string) string {
	s = strings.ReplaceAll(s, "<br>", "\n")
	return strings.TrimSpace(html.UnescapeString(tagRe.ReplaceAllString(s, "")))
}

func dropHeaderChars(r rune) rune {
	if strings.ContainsRune("<>\"\r\n,;@", r) {
		return -1
	}
	return r
}

// mailFrom is the sender: the one set for billing, else sendmail's default.
func (s *Server) mailFrom() string {
	if f := s.billing().From; f != "" {
		return f
	}
	if f := s.mailSettings().From; f != "" {
		return mimeWord(strings.Map(dropHeaderChars, s.branding().public().Name)) + " <" + f + ">"
	}
	// Without one the mail server would send as root@host, which relays
	// such as SendPulse refuse to deliver: noreply@ the domain of the panel's
	// or the billing site's address, which a relay has likely verified.
	if d := s.mailDomain(); d != "" {
		name := strings.Map(dropHeaderChars, s.branding().public().Name)
		return mimeWord(name) + " <noreply@" + d + ">"
	}
	return ""
}

// mailDomain is the registrable domain of the panel's or the billing
// site's address.
func (s *Server) mailDomain() string {
	var host string
	if u, err := url.Parse(s.billing().PanelURL); err == nil {
		host = u.Hostname()
	}
	if host == "" {
		_ = s.db.QueryRow(`SELECT domain FROM sites WHERE mode IN ('panel', 'billing') AND trashed = 0 ORDER BY mode = 'billing', id LIMIT 1`).Scan(&host)
	}
	if host == "" {
		return ""
	}
	d, err := publicsuffix.EffectiveTLDPlusOne(strings.ToLower(host))
	if err != nil {
		return ""
	}
	return d
}

func (s *Server) mailNotice(n notice, ids map[int64]bool) {
	if !s.canMail() || n.NoMail {
		return
	}
	name := s.branding().public().Name
	for id := range ids {
		var email, lang, cats, role, first, last string
		if s.db.QueryRow(`SELECT email, lang, mail_cats, role, first_name, last_name FROM users WHERE id = ? AND status = 'active'`, id).Scan(&email, &lang, &cats, &role, &first, &last) != nil || email == "" {
			continue
		}
		if !muted(cats, n.Cat) && !(n.Cat == "billing" && role != "admin") {
			continue // muted() is "is in the list": here the list is what is wanted
		}
		title, rest, _ := strings.Cut(strings.TrimSpace(n.Text(lang)), "\n")
		subject := plainText(title)
		if len([]rune(subject)) > 90 {
			subject = string([]rune(subject)[:90]) + "…"
		}
		who := fullName(first, last)
		l := letter{Lang: lang, Subject: "[" + name + "] " + subject, Title: plainText(title), Hello: greeting(lang, who), Rich: strings.TrimSpace(rest), Foot: tr(lang, "mail.footer", name)}
		l.Button, l.URL = s.openPanel(lang, noticePage(n.Cat, role))
		if l.Rich == "" { // the heading says it all: no greeting to nothing
			l.Hello = ""
			if l.URL != "" {
				l.Rich = esc(tr(lang, "mail.more"))
			}
		}
		if err := s.sendLetter(s.mailFrom(), mailTo(who, email), l); err != nil {
			s.log.Warn("notice mail", "user", id, "err", err)
		}
	}
}

// openPanel is the button of a letter: a page of the panel, when it has an
// address of its own to open.
func (s *Server) openPanel(lang, page string) (label, url string) {
	u := s.panelURL()
	if u == "" {
		return "", ""
	}
	return tr(lang, "mail.open"), strings.TrimRight(u, "/") + page
}

// noticePage is where a notice of this category is dealt with.
func noticePage(cat, role string) string {
	switch cat {
	case "security":
		return "/profile"
	case "sites", "deploy":
		return "/sites"
	case "files":
		return "/watch"
	case "backups", "ssl":
		return "/" + cat
	case "billing":
		if role != "admin" {
			return "/payment"
		}
		return "/billing"
	case "updates":
		if role == "admin" {
			return "/update"
		}
	}
	return "/"
}

// ---- the user's choice ----

func (s *Server) handleMyMail(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	var cats string
	_ = s.db.QueryRow(`SELECT mail_cats FROM users WHERE id = ?`, u.ID).Scan(&cats)
	on := []string{}
	if cats != "" {
		on = strings.Split(cats, ",")
	}
	writeJSON(w, 200, map[string]any{"available": s.canMail(), "email": u.Email, "cats": noticeCats, "on": on})
}

func (s *Server) handleMyMailSave(w http.ResponseWriter, r *http.Request) {
	var in struct {
		On []string `json:"on"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	var keep []string
	for _, c := range in.On {
		for _, k := range noticeCats {
			if c == k {
				keep = append(keep, c)
			}
		}
	}
	_, _ = s.db.Exec(`UPDATE users SET mail_cats = ? WHERE id = ?`, strings.Join(keep, ","), userFrom(r).ID)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleMyMailTest(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	if !s.canMail() || u.Email == "" {
		apiError(w, 409, "mail_off")
		return
	}
	name := s.branding().public().Name
	who := fullName(u.FirstName, u.LastName)
	l := letter{Lang: u.Lang, Subject: "[" + name + "] " + tr(u.Lang, "test"), Title: tr(u.Lang, "test"), Hello: greeting(u.Lang, who), Body: tr(u.Lang, "mail.test_body"), Foot: tr(u.Lang, "mail.footer", name)}
	l.Button, l.URL = s.openPanel(u.Lang, "/notices")
	if err := s.sendLetter(s.mailFrom(), mailTo(who, u.Email), l); err != nil {
		apiError(w, 400, "agent_error", err.Error())
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// noticeChannels says how a user hears about things: for the pages that
// warn when nothing would reach them.
func (s *Server) noticeChannels(userID int64) []string {
	out := []string{}
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM telegram_links WHERE user_id = ?`, userID).Scan(&n)
	if n > 0 && s.tg != nil && s.tg.ready() {
		out = append(out, "telegram")
	}
	var email, cats string
	_ = s.db.QueryRow(`SELECT email, mail_cats FROM users WHERE id = ?`, userID).Scan(&email, &cats)
	if email != "" && cats != "" && s.canMail() {
		out = append(out, "mail")
	}
	return out
}

// handleMyChannels: whether the site monitor runs and how its notices
// would reach this user.
func (s *Server) handleMyChannels(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"monitor": s.monitorOn(), "channels": s.noticeChannels(userFrom(r).ID)})
}
