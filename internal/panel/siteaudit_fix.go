package panel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"sova/internal/agent"
	"sova/internal/fsop"
)

// Site Audit fixes: the person ticks actions of the AI plan, the model reads
// the site's files and proposes edits through tools run here, inside the
// site's folder as its owner. Nothing is written until the person applies
// the edits; the files before are kept so the change can be undone.

type fixEdit struct {
	Old  string `json:"old"`
	New  string `json:"new"`
	Line int    `json:"line"`
}

type fixFile struct {
	Path    string    `json:"path"`
	Created bool      `json:"created"`
	Before  string    `json:"before,omitempty"`
	After   string    `json:"after,omitempty"`
	Edits   []fixEdit `json:"edits,omitempty"`
	// Risk "theme": an update of the theme overwrites this change.
	Risk string `json:"risk,omitempty"`
}

type fixLog struct {
	Kind string `json:"kind"` // list read search edit create note error
	Path string `json:"path,omitempty"`
	Text string `json:"text,omitempty"`
}

type fixJob struct {
	mu                  sync.Mutex
	site, user          int64
	owner, within       string
	copy                *Site  // the test copy the fix is written to, else nil
	php                 string // the site's PHP version
	cms                 *fixCMS
	made                map[string]bool // new theme and plugin folders of this fix
	status, err         string          // running review failed cancelled applied empty
	summary             string
	log                 []fixLog
	files               map[string]*fixFile
	order               []string
	tokensIn, tokensOut int64
	started             int64
	cancel              context.CancelFunc
}

// fixSnapshot is what the page shows.
type fixSnapshot struct {
	Status    string    `json:"status"`
	Error     string    `json:"error,omitempty"`
	Summary   string    `json:"summary,omitempty"`
	Log       []fixLog  `json:"log"`
	Changes   []fixFile `json:"changes"`
	TokensIn  int64     `json:"tokens_in"`
	TokensOut int64     `json:"tokens_out"`
	Started   int64     `json:"started,omitempty"`
	Applied   int64     `json:"applied,omitempty"`
	// Copy: the test copy the fix was written to; Transferred: when it
	// was carried from there to the site.
	Copy        string `json:"copy,omitempty"`
	Transferred int64  `json:"transferred,omitempty"`
	Undo        bool   `json:"undo"`
	CMS         string `json:"cms,omitempty"` // its files are replaced by updates
}

var fixJobs sync.Map // "site:user" → *fixJob

func fixKey(site, user int64) string { return fmt.Sprintf("%d:%d", site, user) }

const (
	maxFixFiles  = 25
	maxFixRead   = 400
	maxFixLog    = 250
	maxFixCreate = 256 << 10
)

var (
	// Never shown to a model: secrets, dumps and archives.
	fixSecret = regexp.MustCompile(`(?i)(^|/)(\.env[^/]*|wp-config\.php|configuration\.php|config\.inc\.php|local\.xml|env\.php|\.htpasswd|\.git|\.ssh|id_[a-z0-9]+|[^/]*\.(ya?ml|ini|conf|cnf|toml|properties|log|pem|key|p12|pfx|crt|sql|sqlite3?|db|bak|old|zip|tar|gz|tgz|7z|rar))(/|$)`)
	// Only markup and text may be edited, never .htaccess or scripts of the server.
	fixEditable = regexp.MustCompile(`(?i)\.(php|phtml|html?|tpl|twig|latte|hbs|mustache|ejs|njk|liquid|inc|txt|xml)$`)
	secretWord  = regexp.MustCompile(`(?i)pass(word|wd)?|secret|token|api[_-]?key|private[_-]?key|salt|auth[_-]?key|dsn|credential`)
	quoted      = regexp.MustCompile(`'[^'\n]*'|"[^"\n]*"`)
	// <password>x</password> and mysql://user:x@host.
	secretTag = regexp.MustCompile(`(?i)(<([\w:.-]*(?:pass|secret|token|key|salt|dsn|credential)[\w:.-]*)(?:\s[^<>]*)?>)[^<>\n]+(</)`)
	secretURL = regexp.MustCompile(`(?i)(\b[a-z][a-z0-9+.-]*://[^\s/:@'"]*:)[^\s/@'"]+@`)
	// What may stand before a quoted name: getenv('DB_PASSWORD'), $cfg['token'].
	nameCall = regexp.MustCompile(`(?i)(?:\b(?:define|defined|constant|getenv|env|config|isset|empty|input|post|get)\s*\(|[\w\])]\[)\s*$`)
	// Attributes that hold names, not values.
	nameAttr = regexp.MustCompile(`(?i)\s(?:type|name|id|for|class|autocomplete|placeholder)=$`)
	keyStart = regexp.MustCompile(`(?:^|[{,\[(])\s*$`)
)

// secretName tells whether a quoted text on such a line is a name (a key, a
// form field), judging by what is around it, and not by what it says: a
// password may have the word "password" in it.
func secretName(before, after string) bool {
	if nameAttr.MatchString(before) || nameCall.MatchString(before) {
		return true
	}
	after = strings.TrimLeft(after, " \t")
	return strings.HasPrefix(after, "=>") || strings.HasPrefix(after, ":") && keyStart.MatchString(before)
}

// redact hides values on lines that name a password or key. The quoted name
// itself stays: define('DB_PASSWORD', '***').
func redact(text string) string {
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		l = secretURL.ReplaceAllString(l, "${1}***@")
		lines[i] = l
		if !secretWord.MatchString(l) {
			continue
		}
		var b strings.Builder
		at := 0
		for _, m := range quoted.FindAllStringIndex(l, -1) {
			b.WriteString(l[at:m[0]])
			q := l[m[0]:m[1]]
			if len(q) > 2 && !secretName(l[:m[0]], l[m[1]:]) {
				q = q[:1] + "***" + q[len(q)-1:]
			}
			b.WriteString(q)
			at = m[1]
		}
		lines[i] = secretTag.ReplaceAllString(b.String()+l[at:], "${1}***${3}")
	}
	return strings.Join(lines, "\n")
}

func (j *fixJob) running() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.status == "running"
}

func (j *fixJob) add(kind, p, text string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if len(j.log) >= maxFixLog {
		j.log = j.log[1:]
	}
	if r := []rune(text); len(r) > 600 {
		text = string(r[:600]) + "…"
	}
	j.log = append(j.log, fixLog{kind, p, text})
}

func (j *fixJob) snapshot() *fixSnapshot {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := &fixSnapshot{Status: j.status, Error: j.err, Summary: j.summary, Log: append([]fixLog{}, j.log...), Changes: []fixFile{},
		TokensIn: j.tokensIn, TokensOut: j.tokensOut, Started: j.started}
	if j.cms != nil {
		out.CMS = fixCMSTitle[j.cms.name]
	}
	if j.copy != nil {
		out.Copy = j.copy.Domain
	}
	for _, p := range j.order {
		f := j.files[p]
		if len(f.Edits) == 0 && !f.Created {
			continue
		}
		c := fixFile{Path: f.Path, Created: f.Created, Edits: f.Edits, Risk: f.Risk}
		if f.Created {
			c.After = f.After
		}
		out.Changes = append(out.Changes, c)
	}
	return out
}

// fixState: the running or reviewed fix, else the latest applied one.
func (s *Server) fixState(site, user int64) *fixSnapshot {
	var snap *fixSnapshot
	if v, ok := fixJobs.Load(fixKey(site, user)); ok {
		snap = v.(*fixJob).snapshot()
	}
	var applied, undone, transferred int64
	var copyID sql.NullInt64
	var raw []byte
	err := s.db.QueryRow("SELECT applied,undone,files,copy_id,transferred FROM site_audit_fixes WHERE site_id=? AND user_id=?", site, user).Scan(&applied, &undone, &raw, &copyID, &transferred)
	if err != nil {
		return snap
	}
	if snap == nil || snap.Status == "applied" {
		var files []fixFile
		_ = json.Unmarshal(raw, &files)
		if snap == nil {
			snap = &fixSnapshot{Status: "applied", Log: []fixLog{}, Changes: []fixFile{}}
			for _, f := range files {
				snap.Changes = append(snap.Changes, fixFile{Path: f.Path, Created: f.Created, Risk: f.Risk})
			}
		}
		if undone > 0 {
			snap.Status = "undone"
		}
	}
	snap.Applied = applied
	snap.Undo = undone == 0
	if snap.Status == "applied" || snap.Status == "undone" {
		snap.Transferred, snap.Copy = transferred, ""
		if copyID.Valid {
			_ = s.db.QueryRow("SELECT domain FROM sites WHERE id=?", copyID.Int64).Scan(&snap.Copy)
		}
	}
	return snap
}

// fixCopy: the site's test copy, when a fix may be written there.
func (s *Server) fixCopy(u *User, x *Site) *Site {
	if x.StagingOf != nil {
		return nil
	}
	_, cp := s.stagingPair(x)
	if cp == nil || cp.Status != "active" || !cp.Enabled || cp.OwnerID != x.OwnerID || cp.Owner != x.Owner || !s.canSeeSite(u, cp.ID) ||
		!agent.ValidDataDir(strings.Trim(cp.DocRoot, "/")) {
		return nil
	}
	return cp
}

// sitePath: where a file of the copy's web root lies in the site's folder.
func (s *Server) sitePath(x *Site, within, p string) (string, bool) {
	doc := strings.Trim(strings.TrimPrefix("www/"+strings.Trim(x.DocRoot, "/"), within), "/")
	if !strings.HasPrefix("www/"+strings.Trim(x.DocRoot, "/")+"/", within+"/") {
		return "", false
	}
	return path.Join(doc, p), true
}

// ownsSiteFiles: the site's files are this person's to change. A guest of a
// shared site is not enough.
func (s *Server) ownsSiteFiles(u *User, x *Site) bool {
	if u.IsAdmin() {
		return true
	}
	for _, o := range s.visibleOwners(u) {
		if o.Name == x.Owner {
			return true
		}
	}
	return false
}

func (s *Server) fixScope(w http.ResponseWriter, r *http.Request) (*User, *Site, bool) {
	u := userFrom(r)
	if !s.moduleAllowed(u, "siteaudit") || u.Impersonator != "" {
		apiError(w, 403, "forbidden")
		return nil, nil, false
	}
	x, ok := s.siteFor(w, r)
	if !ok {
		return nil, nil, false
	}
	if !s.ownsSiteFiles(u, x) {
		apiError(w, 403, "forbidden")
		return nil, nil, false
	}
	w.Header().Set("Cache-Control", "no-store")
	return u, x, true
}

func (s *Server) handleAuditFix(w http.ResponseWriter, r *http.Request) {
	u, x, ok := s.fixScope(w, r)
	if !ok {
		return
	}
	key := fixKey(x.ID, u.ID)
	switch r.Method {
	case "GET":
		writeJSON(w, 200, s.fixState(x.ID, u.ID))
		return
	case "DELETE":
		if v, ok := fixJobs.LoadAndDelete(key); ok {
			j := v.(*fixJob)
			j.mu.Lock()
			if j.cancel != nil {
				j.cancel()
			}
			j.mu.Unlock()
		}
		writeJSON(w, 200, s.fixState(x.ID, u.ID))
		return
	}
	var in struct {
		Revision string
		Actions  []int
		Lang     string
		Target   string // site or copy
	}
	if !readJSON(w, r, &in) {
		return
	}
	state, err := s.lastAudit(x.ID, u.ID)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	if state.Report == nil || state.Analysis == nil || state.Analysis.Plan == nil || in.Revision == "" || state.Revision != in.Revision {
		apiError(w, 409, "audit_changed")
		return
	}
	plan := state.Analysis.Plan
	var chosen []auditAction
	for _, i := range in.Actions {
		if i < 0 || i >= len(plan.Actions) {
			apiError(w, 400, "bad_request")
			return
		}
		chosen = append(chosen, plan.Actions[i])
	}
	if len(chosen) == 0 {
		apiError(w, 400, "bad_request")
		return
	}
	within := s.siteFolder(x.ID, x.DocRoot)
	if within == "" || !x.Enabled || x.Mode == "proxy" || x.Mode == "panel" {
		apiError(w, 409, "fix_unavailable")
		return
	}
	var cp *Site
	if in.Target == "copy" {
		if cp = s.fixCopy(u, x); cp == nil {
			apiError(w, 409, "fix_no_copy")
			return
		}
		// Only the web root travels between the copy and the site.
		within = "www/" + strings.Trim(cp.DocRoot, "/")
	}
	old, _ := fixJobs.Load(key)
	if old != nil && old.(*fixJob).running() {
		apiError(w, 409, "fix_running")
		return
	}
	lang := "uk"
	if in.Lang == "en" {
		lang = "en"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	j := &fixJob{php: x.PHPVersion, site: x.ID, user: u.ID, owner: x.Owner, within: within, copy: cp, status: "running", files: map[string]*fixFile{}, log: []fixLog{},
		started: time.Now().Unix(), cancel: cancel}
	brief, err := s.fixBrief(ctx, j, x, state.Report, chosen)
	if err != nil {
		cancel()
		apiError(w, 502, "fix_failed")
		return
	}
	// Reading the site took a while: another tab may have begun meanwhile.
	if v, loaded := fixJobs.Swap(key, j); loaded && v != old {
		if other := v.(*fixJob); other.running() {
			fixJobs.Store(key, other)
			cancel()
			apiError(w, 409, "fix_running")
			return
		}
	}
	where := x.Domain
	if cp != nil {
		where += " (copy " + cp.Domain + ")"
	}
	s.audit(r, u, "siteaudit.fix", where, true, strconv.Itoa(len(chosen)))
	go func() {
		defer cancel()
		s.runFix(ctx, j, u, lang, brief)
	}()
	writeJSON(w, 202, j.snapshot())
}

// fixBrief is the first message: the site, its top folder, the actions and
// the pages they concern.
func (s *Server) fixBrief(ctx context.Context, j *fixJob, x *Site, report *auditReport, actions []auditAction) (string, error) {
	listing, err := j.list(ctx, s, ".")
	if err != nil {
		return "", err
	}
	doc := strings.Trim(strings.TrimPrefix("www/"+strings.Trim(x.DocRoot, "/"), j.within), "/")
	if j.copy != nil {
		doc = ""
	}
	if doc == "" {
		doc = "."
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Site: %s\nWeb root (document root) inside the site's folder: %s\nServer mode: %s", x.Domain, doc, x.Mode)
	if j.copy != nil {
		fmt.Fprintf(&b, "\nYou work on the site's test copy %s (its web root); the owner checks it there and then carries the changes to %s. Write absolute links with %s, never with the copy's address.", j.copy.Domain, x.Domain, x.Domain)
	}
	if x.PHPVersion != "" {
		fmt.Fprintf(&b, ", PHP %s", x.PHPVersion)
	}
	if j.cms = s.detectFixCMS(ctx, j, doc, "."); j.cms != nil {
		b.WriteString(j.cms.brief())
	}
	fmt.Fprintf(&b, "\n\nThe site's folder:\n%s\n\nActions to fix:\n", listing)
	for i, a := range actions {
		fmt.Fprintf(&b, "%d. %s\nEvidence: %s\nFix: %s\n", i+1, a.Title, a.Evidence, a.Fix)
		if len(a.Paths) > 0 {
			fmt.Fprintf(&b, "Pages: %s\n", strings.Join(a.Paths, ", "))
		}
		if len(a.Codes) > 0 {
			fmt.Fprintf(&b, "Finding codes: %s\n", strings.Join(a.Codes, ", "))
		}
		b.WriteString("\n")
	}
	b.WriteString("Pages the audit opened (address · template · kind):\n")
	for i, raw := range report.Pages {
		if i == 60 {
			break
		}
		var p struct {
			Path, Template, Kind string
			Noindex              bool
		}
		if json.Unmarshal(raw, &p) == nil {
			fmt.Fprintf(&b, "%s · %s · %s", p.Path, p.Template, p.Kind)
			if p.Noindex {
				b.WriteString(" · noindex")
			}
			b.WriteString("\n")
		}
	}
	return b.String(), nil
}

type fixStep struct {
	Session string
	Text    string
	Calls   []struct {
		ID, Name string
		Input    json.RawMessage
	}
	Done      bool
	Stopped   string
	TokensIn  int64
	TokensOut int64
}

type fixResult struct {
	ID      string `json:"id"`
	Content string `json:"content"`
	Failed  bool   `json:"failed"`
}

func (s *Server) fixCall(ctx context.Context, u *User, path string, body any) (fixStep, string) {
	var step fixStep
	code, raw, err := s.moduleCall(ctx, u, "siteaudit", "POST", path, body, http.Header{"X-Sova-Internal": {"1"}})
	if err != nil {
		if ctx.Err() != nil {
			return step, "cancelled"
		}
		return step, "module_down"
	}
	if code != 200 || json.Unmarshal(raw, &step) != nil {
		var failure struct{ Error string }
		_ = json.Unmarshal(raw, &failure)
		switch failure.Error {
		case "no_key", "bad_key", "quota", "busy", "refusal", "provider", "network", "analyzing", "not_found":
			return step, failure.Error
		}
		return step, "module_down"
	}
	return step, ""
}

func (s *Server) runFix(ctx context.Context, j *fixJob, u *User, lang, brief string) {
	finish := func(status, code string) {
		j.mu.Lock()
		defer j.mu.Unlock()
		if j.status != "running" {
			return
		}
		j.status, j.err = status, code
		if status == "review" && len(j.changed()) == 0 {
			j.status = "empty"
		}
	}
	step, code := s.fixCall(ctx, u, "/fix/start", map[string]string{"Lang": lang, "Brief": brief})
	session := step.Session
	defer func() {
		if session != "" {
			_, _, _ = s.moduleCall(context.Background(), u, "siteaudit", "DELETE", "/fix/"+session, nil, http.Header{"X-Sova-Internal": {"1"}})
		}
	}()
	for {
		if code != "" {
			finish("failed", code)
			return
		}
		j.mu.Lock()
		j.tokensIn, j.tokensOut = step.TokensIn, step.TokensOut
		j.mu.Unlock()
		if t := strings.TrimSpace(step.Text); t != "" {
			j.add("note", "", t)
		}
		if step.Stopped == "refusal" {
			finish("failed", "refusal")
			return
		}
		if step.Done {
			if step.Stopped == "steps" {
				j.add("error", "", "step limit")
			}
			finish("review", "")
			return
		}
		var results []fixResult
		done := false
		for _, c := range step.Calls {
			text, failed := s.fixTool(ctx, j, c.Name, c.Input)
			if c.Name == "finish" && !failed {
				done = true
			}
			results = append(results, fixResult{c.ID, text, failed})
		}
		if ctx.Err() != nil {
			finish("cancelled", "")
			return
		}
		if done {
			finish("review", "")
			return
		}
		step, code = s.fixCall(ctx, u, "/fix/step", map[string]any{"Session": session, "Results": results})
	}
}

func (j *fixJob) changed() []*fixFile {
	var out []*fixFile
	for _, p := range j.order {
		if f := j.files[p]; f.Created || len(f.Edits) > 0 {
			out = append(out, f)
		}
	}
	return out
}

func (j *fixJob) fs(ctx context.Context, s *Server, op fsop.Op, out any) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	return s.agent.CallTimeout(ctx, time.Minute, "fs", agent.FSParams{Owner: j.owner, Within: j.within, Op: op}, out)
}

func (j *fixJob) list(ctx context.Context, s *Server, p string) (string, error) {
	var entries []fsop.Entry
	if err := j.fs(ctx, s, fsop.Op{Op: "list", Path: p}, &entries); err != nil {
		return "", err
	}
	var b strings.Builder
	for i, e := range entries {
		if i == 300 {
			fmt.Fprintf(&b, "… %d more\n", len(entries)-i)
			break
		}
		full := path.Join(p, e.Name)
		switch {
		case fixSecret.MatchString(full):
			continue
		case e.Type == "dir":
			fmt.Fprintf(&b, "%s/\n", full)
		default:
			fmt.Fprintf(&b, "%s  %d B\n", full, e.Size)
		}
	}
	if b.Len() == 0 {
		return "(empty)", nil
	}
	return b.String(), nil
}

// load gives a file's current text, staged edits included.
func (j *fixJob) load(ctx context.Context, s *Server, p string) (*fixFile, error) {
	j.mu.Lock()
	f := j.files[p]
	j.mu.Unlock()
	if f != nil {
		return f, nil
	}
	var out struct{ Content string }
	if err := j.fs(ctx, s, fsop.Op{Op: "read", Path: p}, &out); err != nil {
		return nil, err
	}
	f = &fixFile{Path: p, Before: out.Content, After: out.Content}
	j.mu.Lock()
	defer j.mu.Unlock()
	if old := j.files[p]; old != nil {
		return old, nil
	}
	j.files[p] = f
	j.order = append(j.order, p)
	return f, nil
}

func cleanFixPath(raw string) (string, bool) {
	p, err := fsop.Clean(strings.TrimSpace(raw))
	if err != nil || len(p) > 400 || fixSecret.MatchString(p) {
		return "", false
	}
	return p, true
}

func fsMessage(err error) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "no such file"):
		return "No such file or folder."
	case strings.Contains(msg, "binary"):
		return "A binary file, not text."
	case strings.Contains(msg, "too large"):
		return "The file is too large to open."
	case strings.Contains(msg, "permission denied"):
		return "No access to this file."
	case strings.Contains(msg, "not a directory"):
		return "Not a folder."
	}
	return "Cannot open it."
}

// fixTool runs one call of the model. Its answer goes back to the model.
func (s *Server) fixTool(ctx context.Context, j *fixJob, name string, raw json.RawMessage) (string, bool) {
	var a struct {
		Path, Text, OldText, NewText, Content, Summary string
		StartLine                                      int
	}
	var in map[string]any
	if json.Unmarshal(raw, &in) != nil {
		return "Arguments are not valid JSON.", true
	}
	str := func(k string) string { v, _ := in[k].(string); return v }
	a.Path, a.Text, a.OldText, a.NewText, a.Content, a.Summary = str("path"), str("text"), str("old_text"), str("new_text"), str("content"), str("summary")
	if n, ok := in["start_line"].(float64); ok {
		a.StartLine = int(n)
	}
	switch name {
	case "finish":
		j.mu.Lock()
		var changed []*fixFile
		for _, f := range j.changed() {
			v := *f
			changed = append(changed, &v)
		}
		j.mu.Unlock()
		if p, msg := s.lintFix(ctx, j.owner, j.php, changed); p != "" {
			j.add("error", p, msg)
			return "Not finished: PHP does not accept " + p + ": " + msg + ". Correct it with edit_file and call finish again.", true
		}
		j.mu.Lock()
		j.summary = strings.TrimSpace(a.Summary)
		if r := []rune(j.summary); len(r) > 3000 {
			j.summary = string(r[:3000]) + "…"
		}
		j.mu.Unlock()
		return "Done. The owner will review the changes.", false
	case "list_dir":
		p, ok := cleanFixPath(cmpOr(a.Path, "."))
		if !ok {
			return "This path is not available.", true
		}
		j.add("list", p, "")
		text, err := j.list(ctx, s, p)
		if err != nil {
			return fsMessage(err), true
		}
		return text, false
	case "read_file":
		p, ok := cleanFixPath(a.Path)
		if !ok || p == "." {
			return "This file is not available: it may hold passwords or keys.", true
		}
		j.add("read", p, "")
		f, err := j.load(ctx, s, p)
		if err != nil {
			return fsMessage(err), true
		}
		j.mu.Lock()
		text := f.After
		j.mu.Unlock()
		return numbered(redact(text), max(a.StartLine, 1)), false
	case "search":
		p, ok := cleanFixPath(cmpOr(a.Path, "."))
		if !ok || strings.TrimSpace(a.Text) == "" || len(a.Text) > 200 || strings.ContainsAny(a.Text, "\r\n") {
			return "Give one line of text, up to 200 characters, and a folder of the site.", true
		}
		j.add("search", p, a.Text)
		var out struct {
			Hits []fsop.Hit
			More bool
		}
		if err := j.fs(ctx, s, fsop.Op{Op: "grep", Path: p, Text: a.Text}, &out); err != nil {
			return fsMessage(err), true
		}
		var b strings.Builder
		for _, h := range out.Hits {
			if !fixSecret.MatchString(h.Path) {
				fmt.Fprintf(&b, "%s:%d: %s\n", h.Path, h.Line, redact(h.Text))
			}
		}
		if out.More {
			b.WriteString("… more matches: narrow the folder or the text\n")
		}
		if b.Len() == 0 {
			return "Nothing found.", false
		}
		return b.String(), false
	case "edit_file", "create_file":
		p, ok := cleanFixPath(a.Path)
		if !ok || p == "." {
			return "This file is not available.", true
		}
		risk, refusal := s.guardCMS(ctx, j, p)
		if refusal != "" {
			return refusal, true
		}
		if !fixEditable.MatchString(p) && !j.childStyle(p) {
			return "Only templates, HTML, PHP, text and XML files of the site may be changed; never .htaccess, scripts or secrets.", true
		}
		j.mu.Lock()
		count := len(j.changed())
		_, staged := j.files[p]
		j.mu.Unlock()
		if !staged && count >= maxFixFiles {
			return "Too many files changed already: finish with what is done.", true
		}
		if name == "create_file" {
			return j.staged(p, risk)(j.create(ctx, s, p, a.Content))
		}
		return j.staged(p, risk)(j.edit(ctx, s, p, a.OldText, a.NewText))
	}
	return "There is no such tool.", true
}

func cmpOr(v, d string) string {
	if strings.TrimSpace(v) == "" {
		return d
	}
	return v
}

func numbered(text string, from int) string {
	lines := strings.Split(text, "\n")
	if from > len(lines) {
		return fmt.Sprintf("The file has %d lines.", len(lines))
	}
	var b strings.Builder
	end := min(len(lines), from-1+maxFixRead)
	for i := from - 1; i < end; i++ {
		l := lines[i]
		if len(l) > 2000 {
			l = l[:2000] + "… (line cut)"
		}
		fmt.Fprintf(&b, "%d\t%s\n", i+1, l)
		if b.Len() > 60<<10 {
			end = i + 1
			break
		}
	}
	if end < len(lines) {
		fmt.Fprintf(&b, "… lines %d–%d not shown: read again with start_line %d\n", end+1, len(lines), end+1)
	}
	return b.String()
}

func (j *fixJob) edit(ctx context.Context, s *Server, p, old, repl string) (string, bool) {
	if old == "" || old == repl {
		return "old_text must be a fragment of the file and differ from new_text.", true
	}
	if strings.Contains(old, "***") {
		return "That fragment holds a hidden value: edit around it.", true
	}
	f, err := j.load(ctx, s, p)
	if err != nil {
		return fsMessage(err), true
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	n := strings.Count(f.After, old)
	if n == 0 && strings.Contains(f.After, "\r\n") {
		old, repl = strings.ReplaceAll(old, "\n", "\r\n"), strings.ReplaceAll(repl, "\n", "\r\n")
		n = strings.Count(f.After, old)
	}
	switch {
	case n == 0:
		return "old_text was not found: read the file again and copy it exactly.", true
	case n > 1:
		return fmt.Sprintf("old_text appears %d times: include more lines around it.", n), true
	}
	at := strings.Index(f.After, old)
	next := f.After[:at] + repl + f.After[at+len(old):]
	if len(next) > fsop.MaxEdit {
		return "The file would be too large.", true
	}
	line := strings.Count(f.After[:at], "\n") + 1
	f.After = next
	f.Edits = append(f.Edits, fixEdit{Old: old, New: repl, Line: line})
	j.log = append(j.log, fixLog{"edit", p, fmt.Sprintf("%d", line)})
	return fmt.Sprintf("Staged: %s, line %d.", p, line), false
}

func (j *fixJob) create(ctx context.Context, s *Server, p, content string) (string, bool) {
	if len(content) > maxFixCreate || strings.TrimSpace(content) == "" {
		return "Give the content, up to 256 KB.", true
	}
	j.mu.Lock()
	_, staged := j.files[p]
	j.mu.Unlock()
	var st fsop.Entry
	if staged || j.fs(ctx, s, fsop.Op{Op: "stat", Path: p}, &st) == nil {
		return "The file exists: read it and use edit_file.", true
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.files[p] = &fixFile{Path: p, Created: true, After: content}
	j.order = append(j.order, p)
	j.log = append(j.log, fixLog{"create", p, ""})
	return "Staged: new file " + p + ".", false
}

// handleAuditFixApply writes the reviewed edits. A file changed by someone
// else in the meantime stops the whole apply: nothing is half done.
func (s *Server) handleAuditFixApply(w http.ResponseWriter, r *http.Request) {
	u, x, ok := s.fixScope(w, r)
	if !ok {
		return
	}
	v, ok := fixJobs.Load(fixKey(x.ID, u.ID))
	if !ok {
		apiError(w, 409, "fix_changed")
		return
	}
	j := v.(*fixJob)
	status, code, detail := s.applyFix(r, u, x, j)
	if code != "" {
		apiError(w, status, code, detail)
		return
	}
	writeJSON(w, 200, s.fixState(x.ID, u.ID))
}

func (s *Server) applyFix(r *http.Request, u *User, x *Site, j *fixJob) (int, string, string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	files := j.changed()
	if j.status != "review" || len(files) == 0 || j.copy == nil && j.owner != x.Owner {
		return 409, "fix_changed", ""
	}
	ctx := r.Context()
	for _, f := range files {
		var cur struct{ Content string }
		err := s.agent.CallTimeout(ctx, time.Minute, "fs", agent.FSParams{Owner: j.owner, Within: j.within, Op: fsop.Op{Op: "read", Path: f.Path}}, &cur)
		if f.Created && err == nil || !f.Created && (err != nil || cur.Content != f.Before) {
			return 409, "fix_file_changed", f.Path
		}
	}
	if p, msg := s.lintFix(ctx, j.owner, j.php, files); p != "" {
		return 409, "fix_syntax", p + ": " + msg
	}
	var written []fixFile
	for _, f := range files {
		q := s.panelWriting(j.owner, j.within+"/"+f.Path, "siteaudit:"+u.Login)
		err := s.agent.CallTimeout(ctx, 2*time.Minute, "fs.write", agent.FSWriteParams{Owner: j.owner, Within: j.within, Path: f.Path, Content: f.After, Create: f.Created, Dirs: f.Created}, nil)
		s.panelWrote(j.owner, q, err == nil)
		if err != nil {
			// Put back what was written, so the site is as it was.
			s.revertFix(context.Background(), j.owner, j.within, written)
			return 502, "fix_write_failed", f.Path
		}
		written = append(written, fixFile{Path: f.Path, Created: f.Created, Before: f.Before, After: f.After, Risk: f.Risk})
		s.audit(r, u, "file.save", j.owner+":"+j.within+"/"+f.Path, true, "siteaudit")
	}
	data, _ := json.Marshal(written)
	var copyID any
	where := x.Domain
	if j.copy != nil {
		copyID, where = j.copy.ID, j.copy.Domain
	}
	if _, err := s.db.Exec(`INSERT INTO site_audit_fixes(site_id,user_id,applied,undone,files,copy_id,transferred,site_files) VALUES(?,?,?,0,?,?,0,NULL)
 ON CONFLICT(site_id,user_id) DO UPDATE SET applied=excluded.applied,undone=0,files=excluded.files,copy_id=excluded.copy_id,transferred=0,site_files=NULL`,
		x.ID, u.ID, time.Now().Unix(), data, copyID); err != nil {
		return 500, "internal", ""
	}
	j.status = "applied"
	s.audit(r, u, "siteaudit.fix.apply", where, true, strconv.Itoa(len(written)))
	return 0, "", ""
}

// revertFix puts back files whose content is still what the fix wrote. It
// returns the paths changed since, which it leaves alone.
func (s *Server) revertFix(ctx context.Context, owner, within string, files []fixFile) []string {
	var kept []string
	for _, f := range files {
		var cur struct{ Content string }
		err := s.agent.CallTimeout(ctx, time.Minute, "fs", agent.FSParams{Owner: owner, Within: within, Op: fsop.Op{Op: "read", Path: f.Path}}, &cur)
		if err != nil || cur.Content != f.After {
			if !(f.Created && err != nil && strings.Contains(err.Error(), "no such file")) {
				kept = append(kept, f.Path)
			}
			continue
		}
		q := s.panelWriting(owner, within+"/"+f.Path, "siteaudit")
		if f.Created {
			err = s.agent.CallTimeout(ctx, time.Minute, "fs", agent.FSParams{Owner: owner, Within: within, Op: fsop.Op{Op: "delete", Paths: []string{f.Path}}}, nil)
		} else {
			err = s.agent.CallTimeout(ctx, 2*time.Minute, "fs.write", agent.FSWriteParams{Owner: owner, Within: within, Path: f.Path, Content: f.Before}, nil)
		}
		s.panelWrote(owner, q, err == nil)
		if err != nil {
			kept = append(kept, f.Path)
		}
	}
	return kept
}

func (s *Server) handleAuditFixUndo(w http.ResponseWriter, r *http.Request) {
	u, x, ok := s.fixScope(w, r)
	if !ok {
		return
	}
	var raw, siteRaw []byte
	var undone, transferred int64
	var copyID sql.NullInt64
	err := s.db.QueryRow("SELECT files,undone,copy_id,transferred,site_files FROM site_audit_fixes WHERE site_id=? AND user_id=?", x.ID, u.ID).Scan(&raw, &undone, &copyID, &transferred, &siteRaw)
	if errors.Is(err, sql.ErrNoRows) || err == nil && undone > 0 {
		apiError(w, 409, "fix_changed")
		return
	}
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	// The latest place the fix reached is undone: the site once it was
	// carried there (the copy keeps it), else where it was written.
	owner, within, where := x.Owner, s.siteFolder(x.ID, x.DocRoot), x.Domain
	if transferred > 0 {
		raw = siteRaw
	} else if copyID.Valid {
		cp := s.fixCopy(u, x)
		if cp == nil || cp.ID != copyID.Int64 {
			apiError(w, 409, "fix_no_copy")
			return
		}
		owner, within, where = cp.Owner, "www/"+strings.Trim(cp.DocRoot, "/"), cp.Domain
	}
	var files []fixFile
	if json.Unmarshal(raw, &files) != nil {
		apiError(w, 500, "internal")
		return
	}
	if within == "" {
		apiError(w, 409, "fix_unavailable")
		return
	}
	kept := s.revertFix(r.Context(), owner, within, files)
	if _, err := s.db.Exec("UPDATE site_audit_fixes SET undone=? WHERE site_id=? AND user_id=?", time.Now().Unix(), x.ID, u.ID); err != nil {
		apiError(w, 500, "internal")
		return
	}
	fixJobs.Delete(fixKey(x.ID, u.ID))
	s.audit(r, u, "siteaudit.fix.undo", where, len(kept) == 0, strings.Join(kept, " "))
	writeJSON(w, 200, map[string]any{"kept": kept, "fix": s.fixState(x.ID, u.ID)})
}

// handleAuditFixTransfer carries a fix checked on the test copy to the site:
// the changed files only, never the whole copy, and only if the site's file
// is still what the copy had before the fix.
func (s *Server) handleAuditFixTransfer(w http.ResponseWriter, r *http.Request) {
	u, x, ok := s.fixScope(w, r)
	if !ok {
		return
	}
	var raw []byte
	var undone, transferred int64
	var copyID sql.NullInt64
	err := s.db.QueryRow("SELECT files,undone,copy_id,transferred FROM site_audit_fixes WHERE site_id=? AND user_id=?", x.ID, u.ID).Scan(&raw, &undone, &copyID, &transferred)
	if err != nil || undone > 0 || transferred > 0 || !copyID.Valid {
		apiError(w, 409, "fix_changed")
		return
	}
	cp := s.fixCopy(u, x)
	within := s.siteFolder(x.ID, x.DocRoot)
	if cp == nil || cp.ID != copyID.Int64 || within == "" {
		apiError(w, 409, "fix_no_copy")
		return
	}
	var files []fixFile
	if json.Unmarshal(raw, &files) != nil {
		apiError(w, 500, "internal")
		return
	}
	type move struct {
		path, before, after, risk string
		created                   bool
	}
	var moves []move
	var differ []string
	for _, f := range files {
		p, ok := s.sitePath(x, within, f.Path)
		if !ok {
			apiError(w, 409, "fix_unavailable")
			return
		}
		after := f.After
		if !strings.Contains(f.Before, cp.Domain) {
			after = strings.ReplaceAll(after, cp.Domain, x.Domain)
		}
		var cur struct{ Content string }
		err := s.agent.CallTimeout(r.Context(), time.Minute, "fs", agent.FSParams{Owner: x.Owner, Within: within, Op: fsop.Op{Op: "read", Path: p}}, &cur)
		switch {
		case f.Created && err == nil, !f.Created && (err != nil || cur.Content != f.Before):
			differ = append(differ, p)
		}
		moves = append(moves, move{p, cur.Content, after, f.Risk, f.Created})
	}
	if len(differ) > 0 {
		apiError(w, 409, "fix_site_differs", strings.Join(differ, ", "))
		return
	}
	var written []fixFile
	for _, m := range moves {
		q := s.panelWriting(x.Owner, within+"/"+m.path, "siteaudit:"+u.Login)
		err := s.agent.CallTimeout(r.Context(), 2*time.Minute, "fs.write", agent.FSWriteParams{Owner: x.Owner, Within: within, Path: m.path, Content: m.after, Create: m.created, Dirs: m.created}, nil)
		s.panelWrote(x.Owner, q, err == nil)
		if err != nil {
			s.revertFix(context.Background(), x.Owner, within, written)
			apiError(w, 502, "fix_write_failed", m.path)
			return
		}
		written = append(written, fixFile{Path: m.path, Created: m.created, Before: m.before, After: m.after, Risk: m.risk})
		s.audit(r, u, "file.save", x.Owner+":"+within+"/"+m.path, true, "siteaudit")
	}
	data, _ := json.Marshal(written)
	if _, err := s.db.Exec("UPDATE site_audit_fixes SET transferred=?,site_files=? WHERE site_id=? AND user_id=?", time.Now().Unix(), data, x.ID, u.ID); err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, u, "siteaudit.fix.transfer", cp.Domain+" → "+x.Domain, true, strconv.Itoa(len(written)))
	writeJSON(w, 200, s.fixState(x.ID, u.ID))
}

// handleAuditFixPatch: the fix as a unified diff against the site's folder,
// for those who change the site in their own repository and deploy it.
func (s *Server) handleAuditFixPatch(w http.ResponseWriter, r *http.Request) {
	u, x, ok := s.fixScope(w, r)
	if !ok {
		return
	}
	within := s.siteFolder(x.ID, x.DocRoot)
	var files []fixFile
	var copyDomain string
	if v, ok := fixJobs.Load(fixKey(x.ID, u.ID)); ok {
		j := v.(*fixJob)
		j.mu.Lock()
		for _, f := range j.changed() {
			files = append(files, *f)
		}
		if j.copy != nil {
			copyDomain = j.copy.Domain
		}
		j.mu.Unlock()
	} else {
		var raw []byte
		var copyID sql.NullInt64
		if s.db.QueryRow("SELECT files,copy_id FROM site_audit_fixes WHERE site_id=? AND user_id=?", x.ID, u.ID).Scan(&raw, &copyID) == nil {
			_ = json.Unmarshal(raw, &files)
			if copyID.Valid {
				_ = s.db.QueryRow("SELECT domain FROM sites WHERE id=?", copyID.Int64).Scan(&copyDomain)
			}
		}
	}
	if len(files) == 0 || within == "" {
		apiError(w, 404, "not_found")
		return
	}
	var b strings.Builder
	for _, f := range files {
		p := f.Path
		if copyDomain != "" {
			if p, ok = s.sitePath(x, within, f.Path); !ok {
				apiError(w, 409, "fix_unavailable")
				return
			}
			if !strings.Contains(f.Before, copyDomain) {
				f.After = strings.ReplaceAll(f.After, copyDomain, x.Domain)
			}
		}
		b.WriteString(unifiedDiff(p, f.Before, f.After, f.Created))
	}
	w.Header().Set("Content-Type", "text/x-diff; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+x.Domain+`-siteaudit.diff"`)
	_, _ = w.Write([]byte(b.String()))
}
