package panel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"sova/internal/agent"
)

type auditOptions struct {
	Path          string
	Limit         int
	Click, Expect string
	Weekly        bool
}

type auditReport struct {
	Pages      []json.RawMessage
	Issues     []json.RawMessage
	Templates  []json.RawMessage `json:",omitempty"`
	Assets     int
	Files      int
	Partial    bool
	Browser    agent.BrowserResult
	Previous   []agent.BrowserView `json:",omitempty"`
	PreviousAt int64
}

type auditState struct {
	Options       auditOptions
	Checked, Next int64
	Report        *auditReport
	Revision      string
	Analysis      *auditAnalysis
	// Admin: may install the browser; Fix: the latest fix of these files.
	Admin bool         `json:",omitempty"`
	Fix   *fixSnapshot `json:",omitempty"`
	// Copy: the test copy a fix can be made on; Git: the site is deployed
	// from a repository, so changes made here are overwritten by the next
	// deploy.
	Copy string `json:",omitempty"`
	Git  bool   `json:",omitempty"`
}

const auditWeek = 7 * 24 * 3600

func (s *Server) lastAudit(id, uid int64) (auditState, error) {
	state := auditState{Options: auditOptions{Path: "/", Limit: 30}}
	var opts, data, analysis []byte
	err := s.db.QueryRow("SELECT options,report,checked,next_check,revision,analysis FROM site_audits WHERE site_id=? AND user_id=?", id, uid).Scan(&opts, &data, &state.Checked, &state.Next, &state.Revision, &analysis)
	if errors.Is(err, sql.ErrNoRows) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	if err = json.Unmarshal(opts, &state.Options); err != nil {
		return state, err
	}
	state.Options.Weekly = state.Next > 0
	if len(analysis) != 0 {
		if err = json.Unmarshal(analysis, &state.Analysis); err != nil {
			return state, err
		}
	}
	err = json.Unmarshal(data, &state.Report)
	return state, err
}

func (o auditOptions) valid() bool {
	return strings.HasPrefix(o.Path, "/") && !strings.HasPrefix(o.Path, "//") && !strings.ContainsAny(o.Path, "?#%\\\r\n") && len(o.Path) <= 350 &&
		(o.Limit == 10 || o.Limit == 30 || o.Limit == 60) && len(o.Click) <= 250 && len(o.Expect) <= 250 && (o.Click == "" || o.Expect != "")
}

func (s *Server) handleSiteAudit(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	if !s.moduleAllowed(u, "siteaudit") {
		apiError(w, 403, "forbidden")
		return
	}
	x, ok := s.siteFor(w, r)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == "GET" {
		state, err := s.lastAudit(x.ID, u.ID)
		if err != nil {
			apiError(w, 500, "internal")
			return
		}
		state.Admin = u.IsAdmin()
		// The browser's error names server paths: for administrators only.
		if state.Report != nil && !state.Admin {
			state.Report.Browser.Detail = ""
		}
		state.Fix = s.fixState(x.ID, u.ID)
		s.fixPlaces(u, x, &state)
		writeJSON(w, 200, state)
		return
	}
	// Keep a schedule change from racing with an in-flight weekly report.
	select {
	case scanSlot <- struct{}{}:
		defer func() { <-scanSlot }()
	default:
		apiError(w, 409, "scan_busy")
		return
	}
	if r.Method == "PUT" {
		var in struct{ Weekly *bool }
		if !readJSON(w, r, &in) {
			return
		}
		if in.Weekly == nil {
			apiError(w, 400, "bad_request")
			return
		}
		var next int64
		if *in.Weekly {
			next = time.Now().Unix() + auditWeek
		}
		res, err := s.db.Exec("UPDATE site_audits SET next_check=? WHERE site_id=? AND user_id=?", next, x.ID, u.ID)
		if err != nil {
			apiError(w, 500, "internal")
			return
		}
		if n, _ := res.RowsAffected(); n == 0 {
			apiError(w, 404, "not_found")
			return
		}
		writeJSON(w, 200, map[string]int64{"Next": next})
		return
	}
	var o auditOptions
	if !readJSON(w, r, &o) {
		return
	}
	if !o.valid() {
		apiError(w, 400, "bad_request")
		return
	}
	state, code := s.runAudit(r.Context(), u, x, o)
	if code != "" {
		apiError(w, 502, code)
		return
	}
	state.Admin = u.IsAdmin()
	// The browser's error names server paths: for administrators only.
	if state.Report != nil && !state.Admin {
		state.Report.Browser.Detail = ""
	}
	state.Fix = s.fixState(x.ID, u.ID)
	s.fixPlaces(u, x, &state)
	writeJSON(w, 200, state)
}

// An audit can outlive an account, a permission change, or a site transfer.
func (s *Server) stillOwnsAudit(u *User, x *Site) bool {
	current, err := scanUser(s.db.QueryRow("SELECT "+userCols+" FROM users WHERE id=? AND created_at=? AND trashed=0", u.ID, u.CreatedAt))
	if err != nil || current.Status != "active" || !s.moduleAllowed(current, "siteaudit") || !s.canSeeSite(current, x.ID) {
		return false
	}
	var ok int
	return s.db.QueryRow("SELECT 1 FROM sites WHERE id=? AND domain=? AND created_at=? AND sysuser_id=? AND trashed=0", x.ID, x.Domain, x.CreatedAt, x.OwnerID).Scan(&ok) == nil
}

func (s *Server) runAudit(ctx context.Context, u *User, x *Site, o auditOptions) (auditState, string) {
	var empty auditState
	if !x.Enabled || x.Status != "active" || x.Mode == "panel" || !agent.ValidDomain(x.Domain) || !o.valid() {
		return empty, "audit_inactive"
	}
	last, err := s.lastAudit(x.ID, u.ID)
	if err != nil {
		return empty, "internal"
	}
	raw, err := s.moduleReport(ctx, u, "siteaudit", "/report", map[string]any{
		"Domain": x.Domain, "Path": o.Path, "Limit": o.Limit, "IP": s.dnsSettings().IP4,
		"HTTPS": x.SSLNotAfter > 0 && x.SSLStatus != "removing", "WWW": x.WWW == "alias",
	})
	var scan struct {
		auditReport
		Snapshot json.RawMessage
	}
	if err != nil || json.Unmarshal(raw, &scan) != nil || len(scan.Pages) == 0 {
		return empty, "audit_failed"
	}
	report := &scan.auditReport
	report.Browser.Status = "skipped"
	var snap struct{ URL string }
	if json.Unmarshal(scan.Snapshot, &snap) == nil && snap.URL != "" {
		p := agent.InspectParams{Snapshot: scan.Snapshot, Click: o.Click, Expect: o.Expect}
		if err := s.agent.CallTimeout(ctx, 32*time.Second, "site.inspect", p, &report.Browser); err != nil || report.Browser.Status == "" {
			report.Browser = agent.BrowserResult{Status: "failed"}
		}
	}
	if last.Report != nil && last.Options.Path == o.Path && last.Options.Click == o.Click && last.Options.Expect == o.Expect && report.Browser.Status == "ok" {
		report.Previous = last.Report.Browser.Views
		report.PreviousAt = last.Checked
	}
	if ctx.Err() != nil || !s.stillOwnsAudit(u, x) {
		return empty, "forbidden"
	}
	state := auditState{Options: o, Revision: randomToken(), Checked: time.Now().Unix(), Report: report}
	if o.Weekly {
		state.Next = state.Checked + auditWeek
	}
	opts, _ := json.Marshal(o)
	data, err := json.Marshal(report)
	if err != nil || len(data) > 4<<20 {
		return empty, "audit_failed"
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO site_audits(site_id,user_id,options,report,checked,next_check,revision) VALUES(?,?,?,?,?,?,?)
 ON CONFLICT(site_id,user_id) DO UPDATE SET options=excluded.options,report=excluded.report,checked=excluded.checked,next_check=excluded.next_check,revision=excluded.revision,analysis=NULL`,
		x.ID, u.ID, string(opts), data, state.Checked, state.Next, state.Revision)
	if err != nil {
		return empty, "internal"
	}
	return state, ""
}

// Opt-in only. One site at a time, with the same account restrictions and
// resource budget as a manual scan. Defer failures to avoid a busy loop.
func (s *Server) siteAuditLoop(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			s.dueAudit(ctx)
		}
	}
}

func (s *Server) dueAudit(ctx context.Context) {
	var site, uid int64
	if s.db.QueryRowContext(ctx, "SELECT site_id,user_id FROM site_audits WHERE next_check>0 AND next_check<=unixepoch() ORDER BY next_check LIMIT 1").Scan(&site, &uid) != nil {
		return
	}
	select {
	case scanSlot <- struct{}{}:
		defer func() { <-scanSlot }()
	default:
		return
	}
	// Whatever cannot be checked now waits a day: the first in the row must
	// not hold up the others.
	later := func() {
		_, _ = s.db.Exec("UPDATE site_audits SET next_check=unixepoch()+86400 WHERE site_id=? AND user_id=? AND next_check>0", site, uid)
	}
	u, err := scanUser(s.db.QueryRow("SELECT "+userCols+" FROM users WHERE id=? AND trashed=0", uid))
	if err != nil || u.Status != "active" || !s.canSeeSite(u, site) || !s.moduleAllowed(u, "siteaudit") {
		later()
		return
	}
	x, err := scanSite(s.db.QueryRow("SELECT "+siteCols+siteFrom+"WHERE s.id=? AND s.trashed=0", site))
	if err != nil {
		later()
		return
	}
	old, err := s.lastAudit(site, uid)
	if err != nil || !old.Options.Weekly {
		later()
		return
	}
	state, code := s.runAudit(ctx, u, x, old.Options)
	if code != "" {
		later()
	}
	// A site that is switched off is no news every day.
	if ctx.Err() != nil || code == "audit_inactive" {
		return
	}
	s.notify(notice{Cat: "sites", Users: []int64{uid}, Keyboard: func(lang string) *tgKeyboard {
		label, link := s.openPanel(lang, fmt.Sprintf("/siteaudit?site=%d", site))
		if link == "" {
			return nil
		}
		return &tgKeyboard{Rows: [][]tgButton{{{Text: label, URL: link}}}}
	}, Text: func(lang string) string {
		prefix := "SOVA Site Audit · " + x.Domain + "\n"
		if code != "" {
			if lang == "uk" {
				return prefix + "Перевірку не завершено. Повторимо завтра."
			}
			return prefix + "Audit incomplete. Retrying tomorrow."
		}
		n := len(state.Report.Issues)
		for _, v := range state.Report.Browser.Views {
			n += len(v.Errors)
			if v.Overflow > 1 {
				n++
			}
			if v.Check != "" && v.Check != "pass" {
				n++
			}
		}
		if state.Report.Partial || state.Report.Browser.Status != "ok" {
			if lang == "uk" {
				prefix += "Перевірка часткова. "
			} else {
				prefix += "Partial audit. "
			}
		}
		if lang == "uk" {
			return prefix + fmt.Sprintf("Перевірено сторінок %d. Зауважень %d. Звіт у розділі «Аудит сайтів».", len(state.Report.Pages), n)
		}
		return prefix + fmt.Sprintf("Pages checked %d. Findings %d. See Site Audit for details.", len(state.Report.Pages), n)
	}})
}

func (s *Server) fixPlaces(u *User, x *Site, state *auditState) {
	if cp := s.fixCopy(u, x); cp != nil {
		state.Copy = cp.Domain
	}
	_, err := s.siteGit(x.ID)
	state.Git = err == nil
}
