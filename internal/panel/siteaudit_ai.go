package panel

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

type auditAnalysis struct {
	Model     string     `json:"model"`
	Text      string     `json:"text"`
	Cut       bool       `json:"cut"`
	TokensIn  int64      `json:"tokens_in"`
	TokensOut int64      `json:"tokens_out"`
	Plan      *auditPlan `json:"plan,omitempty"`
}

// auditPlan: the model's answer as actions the person can tick and fix.
type auditPlan struct {
	Coverage string        `json:"coverage"`
	Actions  []auditAction `json:"actions"`
	Limits   []string      `json:"limits"`
}

type auditAction struct {
	Title    string   `json:"title"`
	Level    string   `json:"level"`
	Evidence string   `json:"evidence"`
	Impact   string   `json:"impact"`
	Fix      string   `json:"fix"`
	Verify   string   `json:"verify"`
	Codes    []string `json:"codes"`
	Paths    []string `json:"paths"`
	Files    bool     `json:"files"`
}

// parsePlan reads the JSON plan, tolerating a code fence around it. Any
// answer that is not a sound plan stays plain text.
func parsePlan(text string, paths map[string]string) *auditPlan {
	text = strings.TrimSpace(text)
	i := strings.Index(text, "{")
	if i < 0 {
		return nil
	}
	text = strings.TrimSuffix(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(text[i:]), "```")), "```")
	var p auditPlan
	// An answer that ran out of tokens keeps its complete actions.
	if _, ok := salvageJSON(text, &p); !ok || len(p.Actions) > 10 || len(p.Limits) > 10 || p.Coverage == "" && len(p.Actions) == 0 {
		return nil
	}
	back := func(v string, n int) string {
		v = auditReference.ReplaceAllStringFunc(strings.TrimSpace(v), func(key string) string {
			if p, ok := paths[key]; ok {
				return p
			}
			return key
		})
		if r := []rune(v); len(r) > n {
			v = string(r[:n]) + "…"
		}
		return v
	}
	p.Coverage = back(p.Coverage, 600)
	for k := range p.Limits {
		p.Limits[k] = back(p.Limits[k], 400)
	}
	for k := range p.Actions {
		a := &p.Actions[k]
		a.Title, a.Evidence, a.Impact, a.Fix, a.Verify = back(a.Title, 200), back(a.Evidence, 1500), back(a.Impact, 800), back(a.Fix, 1500), back(a.Verify, 800)
		if a.Level != "high" && a.Level != "medium" && a.Level != "low" {
			a.Level = "medium"
		}
		if len(a.Codes) > 20 {
			a.Codes = a.Codes[:20]
		}
		if len(a.Paths) > 30 {
			a.Paths = a.Paths[:30]
		}
		for n := range a.Paths {
			a.Paths[n] = back(a.Paths[n], 350)
		}
		for n := range a.Codes {
			a.Codes[n] = back(a.Codes[n], 40)
		}
		if a.Title == "" {
			return nil
		}
	}
	return &p
}

// Only measurements leave the panel. Paths are replaced with stable references
// within this report. Titles, HTML, selectors, JS messages and images stay local.
func auditMeasurements(r *auditReport) (any, map[string]string) {
	type page struct {
		Path, Kind    string
		Template      string `json:",omitempty"`
		Noindex       bool   `json:",omitempty"`
		Status, Forms int
		MS            int64
	}
	type issue struct {
		Code, Path, Level string
		Source            string   `json:",omitempty"`
		Related           string   `json:",omitempty"`
		Detail            string   `json:",omitempty"`
		Count             int      `json:",omitempty"`
		Status            int      `json:",omitempty"`
		Pages             []string `json:",omitempty"`
	}
	type template struct {
		Pattern          string
		Checked, Skipped int
	}
	type view struct {
		Width, Overflow, Blocked, Errors int
		Check                            string
	}
	out := struct {
		Partial   bool
		Assets    int
		Files     int
		Pages     []page
		Issues    []issue
		Templates []template `json:",omitempty"`
		Browser   string
		Views     []view
	}{Partial: r.Partial, Assets: r.Assets, Files: r.Files, Browser: r.Browser.Status}
	paths, refs := map[string]string{}, map[string]string{}
	ref := func(path string) string {
		if path == "" {
			return ""
		}
		if refs[path] == "" {
			key := fmt.Sprintf("[[P%d]]", len(refs)+1)
			paths[key] = path
			refs[path] = key
		}
		return refs[path]
	}
	for _, raw := range r.Pages {
		var p page
		if json.Unmarshal(raw, &p) == nil {
			p.Path, p.Template = ref(p.Path), ref(p.Template)
			out.Pages = append(out.Pages, p)
		}
	}
	for _, raw := range r.Templates {
		var t template
		if json.Unmarshal(raw, &t) == nil {
			t.Pattern = ref(t.Pattern)
			out.Templates = append(out.Templates, t)
		}
	}
	for _, raw := range r.Issues {
		var i struct {
			Code, Path, Detail, Source, Level string
			Status, Count                     int
			Pages                             []string
		}
		if json.Unmarshal(raw, &i) != nil {
			continue
		}
		item := issue{Code: i.Code, Path: ref(i.Path), Source: ref(i.Source), Status: i.Status, Level: i.Level, Count: i.Count}
		for _, p := range i.Pages {
			item.Pages = append(item.Pages, ref(p))
		}
		switch i.Code {
		case "duplicate_title", "duplicate_description", "redirect":
			item.Related = ref(i.Detail)
		case "alt", "multiple_h1":
			n, _ := strconv.Atoi(i.Detail)
			item.Detail = strconv.Itoa(n)
		case "heavy":
			if heavySize.MatchString(i.Detail) {
				item.Detail = i.Detail
			}
		}
		out.Issues = append(out.Issues, item)
	}
	for _, v := range r.Browser.Views {
		out.Views = append(out.Views, view{v.Width, v.Overflow, v.Blocked, len(v.Errors), v.Check})
	}
	return out, paths
}

var auditReference = regexp.MustCompile(`\[\[P[0-9]+\]\]`)
var heavySize = regexp.MustCompile(`^>?[0-9]{1,6}\.[0-9] MB$`)

func (s *Server) handleAuditAnalyze(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	if !s.moduleAllowed(u, "siteaudit") || u.Impersonator != "" {
		apiError(w, 403, "forbidden")
		return
	}
	x, ok := s.siteFor(w, r)
	if !ok {
		return
	}
	var in struct{ Revision, Lang string }
	if !readJSON(w, r, &in) {
		return
	}
	state, err := s.lastAudit(x.ID, u.ID)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	if state.Report == nil || in.Revision == "" || state.Revision != in.Revision {
		apiError(w, 409, "audit_changed")
		return
	}
	lang := "uk"
	if in.Lang == "en" {
		lang = "en"
	}
	measurements, paths := auditMeasurements(state.Report)
	code, raw, err := s.moduleCall(r.Context(), u, "siteaudit", "POST", "/analyze", map[string]any{"Lang": lang, "Report": measurements}, http.Header{"X-Sova-Internal": {"1"}})
	var a auditAnalysis
	if err != nil || code != 200 || json.Unmarshal(raw, &a) != nil || strings.TrimSpace(a.Text) == "" || len(a.Text) > 48<<10 {
		var failure struct{ Error string }
		_ = json.Unmarshal(raw, &failure)
		switch failure.Error {
		case "no_key", "analyzing":
			apiError(w, 409, failure.Error)
		case "bad_key", "quota", "busy", "refusal", "provider", "network":
			apiError(w, 502, failure.Error)
		default:
			apiError(w, 502, "module_down")
		}
		return
	}
	if a.Plan = parsePlan(a.Text, paths); a.Plan != nil {
		a.Text = ""
	} else {
		a.Text = auditReference.ReplaceAllStringFunc(a.Text, func(key string) string {
			if p, ok := paths[key]; ok {
				return p
			}
			return key
		})
	}
	if !s.stillOwnsAudit(u, x) {
		apiError(w, 403, "forbidden")
		return
	}
	data, _ := json.Marshal(a)
	res, err := s.db.ExecContext(r.Context(), "UPDATE site_audits SET analysis=? WHERE site_id=? AND user_id=? AND revision=?", data, x.ID, u.ID, state.Revision)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		apiError(w, 409, "audit_changed")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, a)
}
