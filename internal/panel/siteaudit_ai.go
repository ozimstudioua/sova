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
	Model     string `json:"model"`
	Text      string `json:"text"`
	Cut       bool   `json:"cut"`
	TokensIn  int64  `json:"tokens_in"`
	TokensOut int64  `json:"tokens_out"`
}

// Only measurements leave the panel. Paths are replaced with stable references
// within this report. Titles, HTML, selectors, JS messages and images stay local.
func auditMeasurements(r *auditReport) (any, map[string]string) {
	type page struct {
		Path          string
		Status, Forms int
		MS            int64
	}
	type issue struct {
		Code, Path string
		Source     string `json:",omitempty"`
		Related    string `json:",omitempty"`
		Count      int    `json:",omitempty"`
		Status     int    `json:",omitempty"`
	}
	type view struct {
		Width, Overflow, Blocked, Errors int
		Check                            string
	}
	out := struct {
		Partial bool
		Assets  int
		Pages   []page
		Issues  []issue
		Browser string
		Views   []view
	}{Partial: r.Partial, Assets: r.Assets, Browser: r.Browser.Status}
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
			p.Path = ref(p.Path)
			out.Pages = append(out.Pages, p)
		}
	}
	for _, raw := range r.Issues {
		var i struct {
			Code, Path, Detail, Source string
			Status                     int
		}
		if json.Unmarshal(raw, &i) != nil {
			continue
		}
		item := issue{Code: i.Code, Path: ref(i.Path), Source: ref(i.Source), Status: i.Status}
		switch i.Code {
		case "duplicate_title", "duplicate_description", "redirect":
			item.Related = ref(i.Detail)
		case "alt", "multiple_h1":
			item.Count, _ = strconv.Atoi(i.Detail)
		}
		out.Issues = append(out.Issues, item)
	}
	for _, v := range r.Browser.Views {
		out.Views = append(out.Views, view{v.Width, v.Overflow, v.Blocked, len(v.Errors), v.Check})
	}
	return out, paths
}

var auditReference = regexp.MustCompile(`\[\[P[0-9]+\]\]`)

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
	a.Text = auditReference.ReplaceAllStringFunc(a.Text, func(key string) string {
		if p, ok := paths[key]; ok {
			return p
		}
		return key
	})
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
