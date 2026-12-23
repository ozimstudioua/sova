package panel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"sova/internal/agent"
	"sova/internal/sysinfo"
)

// SOVA Antispam. The module keeps the settings, the lists and the journal; the
// panel tells it with every request which mail is whose, brings its policy to
// the agent and carries the engine's journal back.

const antispamKey = "antispam"

// antispamState is what the server was last brought to.
type antispamState struct {
	On    bool `json:"on"`
	Learn bool `json:"learn"`
	Virus bool `json:"virus"`
}

func (s *Server) antispamState() antispamState {
	var st antispamState
	s.getSetting(antispamKey, &st)
	return st
}

func (s *Server) antispamLearns() bool { return s.antispamState().Learn }

type asWorld struct {
	Host    string     `json:"host"`
	Domains []asDomain `json:"domains"`
}

type asDomain struct {
	ID       int64     `json:"id"`
	Created  int64     `json:"created"`
	Name     string    `json:"name"`
	CatchAll string    `json:"catch_all"`
	Boxes    []asBox   `json:"boxes"`
	Aliases  []asAlias `json:"aliases"`
	owner    int64
}

type asBox struct {
	ID      int64  `json:"id"`
	Created int64  `json:"created"`
	Local   string `json:"local"`
}

type asAlias struct {
	Local   string   `json:"local"`
	Targets []string `json:"targets"`
}

func (w *asWorld) hasBox(addr string) bool {
	local, name, _ := strings.Cut(addr, "@")
	return slices.ContainsFunc(w.Domains, func(d asDomain) bool {
		return d.Name == name && slices.ContainsFunc(d.Boxes, func(b asBox) bool { return b.Local == local })
	})
}

// antispamWorld is the mail a user may see: all of it for an administrator and
// for the panel itself (nil).
func (s *Server) antispamWorld(u *User) (*asWorld, error) {
	w := &asWorld{Host: s.mailSettings().Hostname, Domains: []asDomain{}}
	where, args := "", []any{}
	if u != nil && !u.IsAdmin() {
		where, args = " WHERE d.user_id = ?", []any{u.ID}
	}
	at := map[int64]int{}
	each := func(q string, scan func(*sql.Rows) error) error {
		rows, err := s.db.Query(q+where+" ORDER BY 1", args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if err := scan(rows); err != nil {
				return err
			}
		}
		return rows.Err()
	}
	err := each(`SELECT d.id, d.created_at, d.name, d.catch_all, COALESCE(d.user_id, 0) FROM mail_domains d`, func(r *sql.Rows) error {
		d := asDomain{Boxes: []asBox{}, Aliases: []asAlias{}}
		err := r.Scan(&d.ID, &d.Created, &d.Name, &d.CatchAll, &d.owner)
		at[d.ID] = len(w.Domains)
		w.Domains = append(w.Domains, d)
		return err
	})
	if err != nil {
		return nil, err
	}
	err = each(`SELECT b.id, b.created_at, b.local, b.domain_id FROM mail_boxes b JOIN mail_domains d ON d.id = b.domain_id`, func(r *sql.Rows) error {
		var b asBox
		var dom int64
		err := r.Scan(&b.ID, &b.Created, &b.Local, &dom)
		if i, ok := at[dom]; ok && err == nil {
			w.Domains[i].Boxes = append(w.Domains[i].Boxes, b)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	err = each(`SELECT a.id, a.local, a.targets, a.domain_id FROM mail_aliases a JOIN mail_domains d ON d.id = a.domain_id`, func(r *sql.Rows) error {
		var a asAlias
		var id, dom int64
		var targets string
		err := r.Scan(&id, &a.Local, &targets, &dom)
		if i, ok := at[dom]; ok && err == nil {
			a.Targets = splitList(targets)
			w.Domains[i].Aliases = append(w.Domains[i].Aliases, a)
		}
		return err
	})
	return w, err
}

var antispamInternal = http.Header{"X-Sova-Internal": {"1"}}

// antispamAsk is a request of the panel itself.
func (s *Server) antispamAsk(ctx context.Context, path string, in, out any) error {
	code, body, err := s.moduleCall(ctx, nil, "antispam", "POST", path, in, antispamInternal)
	if err != nil {
		return err
	}
	if code != 200 {
		return fmt.Errorf("module: HTTP %d", code)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(body, out)
}

var antispamSyncing sync.Mutex

// antispamSync brings the server to what the module's settings say, and back
// to the plain filter when the module is off, unpaid or removed.
func (s *Server) antispamSync(ctx context.Context) error {
	antispamSyncing.Lock()
	defer antispamSyncing.Unlock()
	was := s.antispamState()
	var got struct {
		Policy json.RawMessage `json:"policy"`
		Server struct {
			On        bool `json:"on"`
			Learn     bool `json:"learn"`
			Antivirus bool `json:"antivirus"`
		} `json:"server"`
	}
	allowed := s.moduleAllowed(&User{Role: "admin"}, "antispam")
	if !allowed && !was.On {
		return nil // a server that never had it is not touched
	}
	if allowed {
		// An agent that does not answer is no reason to turn anything off.
		var st agent.MailStatus
		if err := s.agent.Call(ctx, "mail.status", nil, &st); err != nil {
			return err
		}
		if allowed = st.Installed; !allowed && !was.On {
			return nil
		}
	}
	if allowed {
		w, err := s.antispamWorld(nil)
		if err != nil {
			return err
		}
		if err := s.antispamAsk(ctx, "/policy", w, &got); err != nil {
			return err
		}
	}
	// Before the policy that has the filter ask, after the folder is there.
	defer func() { s.antispamListen(ctx, s.antispamState().On) }()
	now := antispamState{On: allowed && got.Server.On}
	now.Learn, now.Virus = now.On && got.Server.Learn, now.On && got.Server.Antivirus
	p := agent.AntispamParams{On: now.On, Policy: got.Policy}
	if err := s.agent.CallTimeout(ctx, 3*time.Minute, "antispam.apply", p, nil); err != nil {
		return err
	}
	if now == was {
		return nil
	}
	if err := s.setSetting(antispamKey, now); err != nil {
		return err
	}
	if now.Learn != was.Learn {
		if err := s.mailChange(nil, nil, nil); err != nil {
			return err
		}
	}
	if now.Virus != was.Virus {
		if _, err := s.enqueue("antispam.virus", nil, nil, "ClamAV", agent.AntispamVirusParams{On: now.Virus}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) taskAntispam(ctx context.Context, kind, params string, logf func(string, ...any)) error {
	if kind == "antispam.virus" {
		var p agent.AntispamVirusParams
		if err := json.Unmarshal([]byte(params), &p); err != nil {
			return err
		}
		if p.On {
			logf("installing ClamAV and downloading its signatures")
		}
		return s.agent.CallTimeout(ctx, 40*time.Minute, "antispam.antivirus", p, nil)
	}
	var res agent.AntispamTrainResult
	if err := s.agent.CallTimeout(ctx, 2*time.Hour, "antispam.train", nil, &res); err != nil {
		return err
	}
	logf("learned: %d spam, %d good", res.Spam, res.Ham)
	return nil
}

// ---- people's requests

func (s *Server) handleAntispam(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	if !s.moduleAllowed(u, "antispam") {
		apiError(w, 403, "forbidden")
		return
	}
	path := r.PathValue("path")
	w.Header().Set("Cache-Control", "no-store")
	switch r.Method + " " + path {
	case "GET status":
		s.antispamStatus(w, r, u)
		return
	case "POST train", "POST check":
		if !u.IsAdmin() {
			apiError(w, 403, "forbidden")
			return
		}
		if path == "check" {
			writeJSON(w, 200, s.blacklists(r.Context(), true))
			return
		}
		var n int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM tasks WHERE kind = 'antispam.train' AND status IN ('queued','running')`).Scan(&n); err != nil {
			apiError(w, 500, "internal")
			return
		}
		if n == 0 {
			if _, err := s.enqueue("antispam.train", nil, u, "mail", nil); err != nil {
				apiError(w, 500, "internal")
				return
			}
			s.audit(r, u, "antispam.train", "", true, "")
		}
		writeJSON(w, 202, map[string]bool{"queued": true})
		return
	}
	if s.antispamKey(w, r, u, path) {
		return
	}
	world, err := s.antispamWorld(u)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	var body json.RawMessage
	if r.Method != http.MethodGet && r.Method != http.MethodDelete {
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil || !json.Valid(b) {
			apiError(w, 400, "bad_request")
			return
		}
		body = b
	}
	call := map[string]any{"admin": u.IsAdmin(), "world": world, "method": r.Method, "path": path, "query": r.URL.RawQuery, "body": body}
	code, out, err := s.moduleCall(r.Context(), u, "antispam", "POST", "/call", call, antispamInternal)
	var got struct {
		Error string                     `json:"error"`
		Body  json.RawMessage            `json:"body"`
		Apply bool                       `json:"apply"`
		Learn *agent.AntispamLearnParams `json:"learn"`
		Fetch *agent.AntispamLearnParams `json:"fetch"`
	}
	if err != nil || json.Unmarshal(out, &got) != nil {
		apiError(w, 502, "module_down")
		return
	}
	if r.Method != http.MethodGet {
		what, _, _ := strings.Cut(path, "/")
		if strings.HasSuffix(path, "/ask") {
			what = "ask"
		}
		target := r.URL.Query().Get("of") + r.URL.Query().Get("who")
		s.audit(r, u, "antispam."+clip(what, 20), clip(target, 200), code == 200, r.Method)
	}
	if code != 200 {
		switch code {
		case 400, 403, 404, 409:
			apiError(w, code, got.Error)
		default:
			apiError(w, 502, "module_down")
		}
		return
	}
	if got.Fetch != nil {
		s.antispamExplain(w, r, u, path, world, call, got.Fetch)
		return
	}
	if got.Learn != nil {
		// The module is not trusted with whose mailbox it is.
		got.Learn.Boxes = slices.DeleteFunc(got.Learn.Boxes, func(b string) bool { return !world.hasBox(b) })
		var res agent.AntispamLearnResult
		if err := s.agent.CallTimeout(r.Context(), time.Minute, "antispam.learn", got.Learn, &res); err != nil {
			apiError(w, 502, "agent_error", err.Error())
			return
		}
		got.Body, _ = json.Marshal(res)
	}
	if got.Apply {
		if err := s.antispamSync(r.Context()); err != nil {
			s.log.Warn("antispam policy", "err", err)
			apiError(w, 502, "agent_error", err.Error()) // saved, and tried again within the hour
			return
		}
	}
	writeJSON(w, 200, got.Body)
}

func (s *Server) antispamStatus(w http.ResponseWriter, r *http.Request, u *User) {
	var st agent.AntispamStatus
	if err := s.agent.Call(r.Context(), "antispam.status", nil, &st); err != nil {
		apiError(w, 502, agentCode(err))
		return
	}
	world, err := s.antispamWorld(u)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	domains := []map[string]any{}
	for _, d := range world.Domains {
		boxes := []string{}
		for _, b := range d.Boxes {
			boxes = append(boxes, b.Local+"@"+d.Name)
		}
		domains = append(domains, map[string]any{"name": d.Name, "boxes": boxes})
	}
	out := map[string]any{"on": st.On, "installed": st.Installed, "domains": domains, "admin": u.IsAdmin()}
	if u.IsAdmin() {
		busy := map[string]bool{}
		for _, k := range []string{"train", "virus"} {
			var n int
			_ = s.db.QueryRow(`SELECT COUNT(*) FROM tasks WHERE kind = ? AND status IN ('queued','running')`, "antispam."+k).Scan(&n)
			busy[k] = n > 0
		}
		out["busy"], out["spam"], out["ham"], out["antivirus"] = busy, st.Spam, st.Ham, st.Antivirus
		out["memory_mb"], out["antivirus_mb"] = st.MemoryMB, agent.AntivirusMemoryMB
		out["relay"] = s.mailSettings().Relay != nil
		out["blacklists"] = s.blacklists(r.Context(), false)
	}
	writeJSON(w, 200, out)
}

// ---- the loop

func (s *Server) antispamLoop(ctx context.Context) {
	var hourly time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(20 * time.Second):
		}
		if time.Since(hourly) > time.Hour {
			hourly = time.Now()
			// Also takes the filter back once the module is no longer paid for.
			if err := s.antispamSync(ctx); err != nil {
				s.log.Warn("antispam", "err", err)
			}
			if s.antispamState().On {
				s.blacklistRound(ctx)
				if w, err := s.antispamWorld(nil); err == nil {
					if err := s.antispamAsk(ctx, "/tidy", w, nil); err != nil {
						s.log.Warn("antispam journal", "err", err)
					}
				}
			}
		}
		if !s.antispamState().On {
			continue
		}
		if err := s.antispamCollect(ctx); err != nil {
			s.log.Warn("antispam journal", "err", err)
		}
		if err := s.antispamDigests(ctx); err != nil {
			s.log.Warn("antispam digests", "err", err)
		}
	}
}

// antispamCollect carries the engine's journal to the module. What was not
// taken in is given by the agent again.
func (s *Server) antispamCollect(ctx context.Context) error {
	w, err := s.antispamWorld(nil)
	if err != nil {
		return err
	}
	for range 50 {
		var b agent.AntispamBatch
		if err := s.agent.CallTimeout(ctx, time.Minute, "antispam.read", nil, &b); err != nil {
			return err
		}
		var got struct {
			Apply   bool `json:"apply"`
			Notices []struct {
				Domain string            `json:"domain"`
				Text   map[string]string `json:"text"`
			} `json:"notices"`
		}
		if len(b.Records)+len(b.Moves) > 0 {
			if err := s.antispamAsk(ctx, "/ingest", map[string]any{"world": w, "records": b.Records, "moves": b.Moves}, &got); err != nil {
				return err
			}
		}
		if b.Token.File != "" || len(b.Token.Moves) > 0 {
			if err := s.agent.Call(ctx, "antispam.ack", b.Token, nil); err != nil {
				return err
			}
		}
		if got.Apply {
			if err := s.antispamSync(ctx); err != nil {
				return err
			}
		}
		for _, n := range got.Notices {
			note := notice{Cat: "security", Admins: true, Text: func(l string) string {
				if t := n.Text[l]; t != "" {
					return "🛡 " + esc(t)
				}
				return "🛡 " + esc(n.Text["en"])
			}}
			if i := slices.IndexFunc(w.Domains, func(d asDomain) bool { return d.Name == n.Domain }); i >= 0 && w.Domains[i].owner > 0 {
				note.Users = []int64{w.Domains[i].owner}
			}
			s.notify(note)
		}
		if !b.More {
			return nil
		}
	}
	return nil
}

func (s *Server) antispamDigests(ctx context.Context) error {
	if nowLocal().Hour() < 8 || !s.canMail() {
		return nil
	}
	w, err := s.antispamWorld(nil)
	if err != nil {
		return err
	}
	var got struct {
		Digests []struct {
			To    string `json:"to"`
			Count int    `json:"count"`
			Items []struct {
				T       int64  `json:"t"`
				From    string `json:"from"`
				Subject string `json:"subject"`
				Kind    string `json:"kind"`
			} `json:"items"`
		} `json:"digests"`
	}
	if err := s.antispamAsk(ctx, "/digests", w, &got); err != nil {
		return err
	}
	name := s.branding().public().Name
	for _, d := range got.Digests {
		if !w.hasBox(d.To) {
			continue
		}
		lang := s.mailboxLang(d.To, w)
		l := letter{Lang: lang, Subject: tr(lang, "antispam.digest", d.Count), Title: tr(lang, "antispam.digest", d.Count), Hello: tr(lang, "antispam.digest_hello"),
			Body: tr(lang, "antispam.digest_body"), Note: tr(lang, "antispam.digest_note"), Foot: tr(lang, "mail.footer", name)}
		for _, it := range d.Items {
			subject := it.Subject
			if subject == "" {
				subject = tr(lang, "antispam.no_subject")
			}
			if it.Kind == "reject" {
				subject += " · " + tr(lang, "antispam.refused")
			}
			l.Rows = append(l.Rows, letterRow{Key: it.From, Value: subject})
		}
		if err := s.sendLetter(s.mailFrom(), d.To, l); err != nil {
			s.log.Warn("antispam digest", "to", d.To, "err", err)
		}
	}
	return nil
}

// mailboxLang is the language of the domain's owner.
func (s *Server) mailboxLang(addr string, w *asWorld) string {
	_, name, _ := strings.Cut(addr, "@")
	lang := ""
	if i := slices.IndexFunc(w.Domains, func(d asDomain) bool { return d.Name == name }); i >= 0 && w.Domains[i].owner > 0 {
		_ = s.db.QueryRow(`SELECT lang FROM users WHERE id = ?`, w.Domains[i].owner).Scan(&lang)
	}
	if lang == "" {
		_ = s.db.QueryRow(`SELECT lang FROM users WHERE role = 'admin' ORDER BY id LIMIT 1`).Scan(&lang)
	}
	return lang
}

// ---- is this server on a blacklist

type blacklistRow struct {
	List   string `json:"list"`
	Name   string `json:"name"`
	URL    string `json:"url"`
	Listed bool   `json:"listed"`
	Known  bool   `json:"known"` // the list has answered
	Text   string `json:"text"`
}

type blacklistState struct {
	At   int64          `json:"at"`
	IP   string         `json:"ip"`
	Rows []blacklistRow `json:"rows"`
}

var blacklistZones = []blacklistRow{
	{List: "zen.spamhaus.org", Name: "Spamhaus", URL: "https://check.spamhaus.org/"},
	{List: "bl.spamcop.net", Name: "SpamCop", URL: "https://www.spamcop.net/bl.shtml"},
	{List: "psbl.surriel.com", Name: "PSBL", URL: "https://psbl.org/"},
	{List: "bl.mailspike.net", Name: "Mailspike", URL: "https://mailspike.org/iplookup.html"},
	{List: "dnsbl-1.uceprotect.net", Name: "UCEPROTECT 1", URL: "https://www.uceprotect.net/en/rblcheck.php"},
	{List: "dnsbl.dronebl.org", Name: "DroneBL", URL: "https://dronebl.org/lookup"},
}

const blacklistKey = "antispam_blacklists"

var blacklistMu sync.Mutex

func (s *Server) blacklists(ctx context.Context, fresh bool) blacklistState {
	st := blacklistState{Rows: []blacklistRow{}}
	s.getSetting(blacklistKey, &st)
	if fresh && time.Now().Unix()-st.At > 60 {
		st = s.checkBlacklists(ctx)
	}
	return st
}

func (s *Server) checkBlacklists(ctx context.Context) blacklistState {
	blacklistMu.Lock()
	defer blacklistMu.Unlock()
	st := blacklistState{At: time.Now().Unix(), IP: s.dnsSettings().IP4, Rows: slices.Clone(blacklistZones)}
	ip := net.ParseIP(st.IP).To4()
	if ip == nil {
		return st
	}
	// The mail filter's own resolver: the lists refuse public ones.
	res := s.resolver("127.0.0.1:5335")
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i := range st.Rows {
		wg.Add(1)
		go func() {
			defer wg.Done()
			x := &st.Rows[i]
			name := fmt.Sprintf("%d.%d.%d.%d.%s.", ip[3], ip[2], ip[1], ip[0], x.List)
			addrs, err := res.LookupHost(ctx, name)
			x.Listed, x.Known = readBlacklist(addrs, err)
			if x.Listed {
				txt, _ := res.LookupTXT(ctx, name)
				x.Text = clip(strings.Join(txt, " "), 300)
			}
		}()
	}
	wg.Wait()
	if err := s.setSetting(blacklistKey, st); err != nil {
		s.log.Warn("blacklists", "err", err)
	}
	return st
}

// readBlacklist: 127.0.0.x is a listing, 127.255.255.x says that the list
// does not answer such a resolver.
func readBlacklist(addrs []string, err error) (listed, known bool) {
	if err != nil {
		var de *net.DNSError
		return false, errors.As(err, &de) && de.IsNotFound
	}
	for _, a := range addrs {
		if strings.HasPrefix(a, "127.0.") && a != "127.0.0.1" {
			listed = true
		}
	}
	return listed, listed
}

// blacklistRound looks every six hours and tells administrators of a change.
func (s *Server) blacklistRound(ctx context.Context) {
	was := s.blacklists(ctx, false)
	if time.Now().Unix()-was.At < 6*3600-60 {
		return
	}
	now := s.checkBlacklists(ctx)
	if s.mailSettings().Relay != nil || now.IP == "" {
		return // others meet the relay's address, not ours
	}
	on, off := blacklistChange(was, now)
	for key, names := range map[string][]string{"antispam.listed": on, "antispam.unlisted": off} {
		if len(names) == 0 {
			continue
		}
		s.notify(notice{Cat: "server", Admins: true, Silent: key == "antispam.unlisted", Text: func(l string) string {
			return tr(l, key, esc(sysinfo.Hostname()), esc(now.IP), esc(strings.Join(names, ", ")))
		}})
	}
}

func blacklistChange(was, now blacklistState) (on, off []string) {
	for _, x := range now.Rows {
		i := slices.IndexFunc(was.Rows, func(o blacklistRow) bool { return o.List == x.List })
		before := i >= 0 && was.Rows[i].Listed && was.IP == now.IP
		if x.Listed && !before {
			on = append(on, x.Name)
		} else if x.Known && !x.Listed && before {
			off = append(off, x.Name)
		}
	}
	return
}
