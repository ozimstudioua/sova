package panel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"strings"
	"time"

	"golang.org/x/net/idna"
)

// The monthly report of a site: a PDF the Analytics module draws from the
// counted days, with the panel's name and logo. Nothing is kept: the days are.

const monthLayout = "2006-01"

type siteMonth struct {
	Month string `json:"month"` // 2026-11
	Days  int    `json:"days"`  // counted
	Last  string `json:"last"`
	Whole bool   `json:"whole"` // the month is over
}

// siteMonths are the months a site has days of, the latest first.
func (s *Server) siteMonths(id int64, now time.Time) []siteMonth {
	out := []siteMonth{}
	rows, err := s.db.Query("SELECT substr(day,1,7), COUNT(*), MAX(day) FROM analytics_days WHERE site_id=? AND meter=0 GROUP BY 1 ORDER BY 1 DESC", id)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var m siteMonth
		if rows.Scan(&m.Month, &m.Days, &m.Last) == nil {
			m.Whole = m.Month < now.Format(monthLayout)
			out = append(out, m)
		}
	}
	return out
}

// unicodeDomain is a name as people read it.
func unicodeDomain(d string) string {
	if v, err := idna.Display.ToUnicode(d); err == nil {
		return v
	}
	return d
}

var errNoMonth = errors.New("no counted days in this month")

// monthPDF draws one month. The module gets the sums of the days, those of the
// month before to compare with, and how the hosting presents itself.
func (s *Server) monthPDF(ctx context.Context, u *User, x *Site, month, lang string, meter bool, now time.Time) ([]byte, error) {
	first, err := time.ParseInLocation(monthLayout, month, now.Location())
	if err != nil {
		return nil, errNoMonth
	}
	end := first.AddDate(0, 1, 0)
	if today := midnight(now); end.After(today) {
		end = today
	}
	before := first.AddDate(0, -1, 0)
	// A month that still lasts is compared with the same days of the one before.
	beforeEnd := first
	whole := end.Equal(first.AddDate(0, 1, 0))
	if !whole {
		if t := before.AddDate(0, 0, end.Day()-1); t.Before(first) {
			beforeEnd = t
		}
	}
	if !end.After(first) {
		return nil, errNoMonth
	}
	stored := s.storedDays(x.ID, meter, before, end)
	days, have, last := []json.RawMessage{}, false, ""
	lead := 0
	for d := before; d.Before(beforeEnd); d = d.AddDate(0, 0, 1) {
		days = append(days, stored[d.Format("2006-01-02")])
		lead++
	}
	for d := first; d.Before(end); d = d.AddDate(0, 0, 1) {
		day := d.Format("2006-01-02")
		days = append(days, stored[day])
		if stored[day] != nil {
			have, last = true, day
		}
	}
	if !have {
		return nil, errNoMonth
	}
	b := s.branding()
	_, _, accent := letterColors(b.Color)
	logo := logoFor(b)
	brand := map[string]any{"name": b.public().Name, "accent": accent, "logo": logo.data, "mime": logo.mime, "width": logo.size.X, "height": logo.size.Y,
		"show_name": logo.data == nil || logo.size.X < logo.size.Y*5/2, "made": "SOVA"}
	if b.clean {
		brand["made"] = ""
	}
	return s.moduleAnswer(ctx, u, "analytics", "/pdf", map[string]any{
		"domain": unicodeDomain(x.Domain), "lang": lang, "first": first.Format("2006-01-02"), "last": last, "whole": whole, "meter": meter, "brand": brand,
		"start": first.Unix(), "before": lead, "group": 1, "days": days,
	})
}

// meterCovers: the counter was already at work when the month began, so the
// report can be made from it and not from the log.
func (s *Server) meterCovers(x *Site, month string) bool {
	if !x.AnalyticsMeter {
		return false
	}
	first, err := time.Parse(monthLayout, month)
	if err != nil {
		return false
	}
	days := s.storedDays(x.ID, true, first, first.AddDate(0, 1, 0))
	seen := func(from, to int) bool {
		for d := from; d < to; d++ {
			var r struct{ Signals int }
			if json.Unmarshal(days[first.AddDate(0, 0, d).Format("2006-01-02")], &r) == nil && r.Signals > 0 {
				return true
			}
		}
		return false
	}
	return seen(0, 2) && len(days) == first.AddDate(0, 1, -1).Day()
}

func reportFile(domain, month string) string { return domain + "-" + month + ".pdf" }

func (s *Server) analyticsSite(w http.ResponseWriter, r *http.Request) (*User, *Site) {
	u := userFrom(r)
	if !s.moduleAllowed(u, "analytics") {
		apiError(w, 403, "forbidden")
		return nil, nil
	}
	x, ok := s.siteFor(w, r)
	if !ok {
		return nil, nil
	}
	return u, x
}

func (s *Server) handleMonthPDF(w http.ResponseWriter, r *http.Request) {
	u, x := s.analyticsSite(w, r)
	if x == nil {
		return
	}
	lang := "en"
	if r.URL.Query().Get("lang") == "uk" {
		lang = "uk"
	}
	month := r.PathValue("month")
	out, err := s.monthPDF(r.Context(), u, x, month, lang, r.URL.Query().Get("meter") == "1", nowLocal())
	if errors.Is(err, errNoMonth) {
		apiError(w, 404, "not_found")
		return
	}
	if err != nil {
		s.log.Warn("analytics: report", "site", x.Domain, "err", err)
		apiError(w, 502, "module_down")
		return
	}
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", `attachment; filename="`+reportFile(x.Domain, month)+`"`)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(out)
}

// siteClient is the panel user a site belongs to, nil when it has none.
func (s *Server) siteClient(x *Site) *User {
	u, err := scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE id = (SELECT panel_user_id FROM sysusers WHERE id = ?)`, x.OwnerID))
	if err != nil {
		return nil
	}
	return u
}

func (s *Server) handleMonths(w http.ResponseWriter, r *http.Request) {
	u, x := s.analyticsSite(w, r)
	if x == nil {
		return
	}
	out := struct {
		Months []siteMonth `json:"months"`
		To     string      `json:"to"`    // "", "owner" or an address
		Email  string      `json:"email"` // the client's
		Client bool        `json:"client"`
		Admin  bool        `json:"admin"`
		Mail   bool        `json:"mail"` // the server can send letters
	}{Months: s.siteMonths(x.ID, nowLocal()), Admin: u.IsAdmin(), Mail: sendmailPath() != "" && s.mailFrom() != ""}
	_ = s.db.QueryRow("SELECT analytics_report FROM sites WHERE id=?", x.ID).Scan(&out.To)
	if c := s.siteClient(x); c != nil {
		out.Client, out.Email = true, c.Email
	}
	writeJSON(w, 200, out)
}

// handleReportMail says who gets the report. A client can have it sent to the
// address of their account only; other addresses are for administrators.
func (s *Server) handleReportMail(w http.ResponseWriter, r *http.Request) {
	u, x := s.analyticsSite(w, r)
	if x == nil {
		return
	}
	var in struct {
		To string `json:"to"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	switch in.To = strings.TrimSpace(in.To); in.To {
	case "":
	case "owner":
		if c := s.siteClient(x); c == nil || c.Email == "" {
			apiError(w, 400, "invalid_email")
			return
		}
	default:
		a, err := mail.ParseAddress(in.To)
		if !u.IsAdmin() || err != nil || a.Address != in.To || len(in.To) > 254 {
			apiError(w, 400, "invalid_email")
			return
		}
	}
	// The first letter is about the month that lasts now.
	last := midnight(nowLocal()).AddDate(0, 0, 1-nowLocal().Day()).AddDate(0, -1, 0).Format(monthLayout)
	_, err := s.db.Exec("UPDATE sites SET analytics_reported=CASE WHEN analytics_report='' THEN ? ELSE analytics_reported END, analytics_report=? WHERE id=? AND sysuser_id=?", last, in.To, x.ID, x.OwnerID)
	s.audit(r, u, "analytics.report", x.Domain, err == nil, in.To)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// mailMonths sends the reports of the month that ended, on its first days: a
// letter that did not leave is tried again every hour until the 5th.
func (s *Server) mailMonths(ctx context.Context, now time.Time) {
	if now.Day() > 5 || now.Day() == 1 && now.Hour() < 8 || sendmailPath() == "" || s.mailFrom() == "" {
		return
	}
	if _, ok := installedModules()["analytics"]; !ok {
		return
	}
	if l, _ := s.license(); !l.allows("analytics", now) {
		return
	}
	first := time.Date(now.Year(), now.Month()-1, 1, 0, 0, 0, 0, now.Location())
	month := first.Format(monthLayout)
	rows, err := s.db.Query("SELECT s.id, s.analytics_report FROM sites s WHERE s.analytics_report != '' AND s.analytics_reported < ? AND s.status != 'deleting' ORDER BY s.id", month)
	if err != nil {
		return
	}
	to := map[int64]string{}
	var ids []int64
	for rows.Next() {
		var id int64
		var v string
		if rows.Scan(&id, &v) == nil {
			to[id] = v
			ids = append(ids, id)
		}
	}
	rows.Close()
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		x, err := scanSite(s.db.QueryRow("SELECT "+siteCols+siteFrom+"WHERE s.id=?", id))
		if err != nil {
			continue
		}
		done, err := s.mailMonth(ctx, x, to[id], month, now)
		if err != nil {
			s.log.Warn("analytics: monthly report", "site", x.Domain, "err", err)
		}
		if done {
			_, _ = s.db.Exec("UPDATE sites SET analytics_reported=? WHERE id=?", month, id)
		}
	}
}

// mailMonth reports whether the month is dealt with: sent, or not to be.
func (s *Server) mailMonth(ctx context.Context, x *Site, to, month string, now time.Time) (bool, error) {
	months := s.siteMonths(x.ID, now)
	i := 0
	for i < len(months) && months[i].Month != month {
		i++
	}
	first, _ := time.ParseInLocation(monthLayout, month, now.Location())
	if i == len(months) || months[i].Last != first.AddDate(0, 1, -1).Format("2006-01-02") {
		return false, nil // its last day is not counted yet
	}
	u := s.siteClient(x)
	lang, who := "", ""
	if u != nil {
		lang = u.Lang
	} else {
		_ = s.db.QueryRow("SELECT lang FROM users WHERE role='admin' AND status='active' ORDER BY id LIMIT 1").Scan(&lang)
	}
	if to == "owner" {
		if u == nil || u.Email == "" || u.Status != "active" || !s.moduleAllowed(u, "analytics") {
			return true, nil
		}
		to, who = u.Email, fullName(u.FirstName, u.LastName)
	}
	if lang != "uk" {
		lang = "en"
	}
	pdf, err := s.monthPDF(ctx, nil, x, month, lang, s.meterCovers(x, month), now)
	if err != nil {
		return false, err
	}
	name := s.branding().public().Name
	title := tr(lang, "mail.month_title", unicodeDomain(x.Domain), monthName(lang, first))
	l := letter{Lang: lang, Subject: "[" + name + "] " + title, Title: title, Hello: greeting(lang, who), Body: tr(lang, "mail.month_body"),
		Note: tr(lang, "mail.month_note"), Foot: tr(lang, "mail.footer_billing", name), File: reportFile(x.Domain, month), PDF: pdf}
	l.Button, l.URL = s.openPanel(lang, "/analytics?site="+fmt.Sprint(x.ID))
	if err := s.sendLetter(s.mailFrom(), mailTo(who, to), l); err != nil {
		return false, err
	}
	s.log.Info("analytics: monthly report sent", "site", x.Domain, "month", month)
	return true, nil
}

func monthName(lang string, t time.Time) string {
	if lang != "uk" {
		return t.Format("January 2006")
	}
	return strings.Fields("січень лютий березень квітень травень червень липень серпень вересень жовтень листопад грудень")[t.Month()-1] + t.Format(" 2006")
}
