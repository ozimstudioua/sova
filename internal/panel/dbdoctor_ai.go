package panel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"sova/internal/agent"
)

// DB Doctor's AI: the model reads the report, the statements and the schema
// of the tables they touch (names and types, never rows) and returns a plan.
// An action may carry one index change, which the panel checks against the
// live schema and the agent runs as a task; the change can be undone.

type doctorChange struct {
	Op      string   `json:"op"`
	Table   string   `json:"table"`
	Index   string   `json:"index"`
	Columns []string `json:"columns,omitempty"`
	Prefix  []int    `json:"prefix,omitempty"`
	SQL     string   `json:"sql,omitempty"`
}

type doctorAction struct {
	Title    string        `json:"title"`
	Level    string        `json:"level"`
	Evidence string        `json:"evidence"`
	Impact   string        `json:"impact"`
	Fix      string        `json:"fix"`
	Verify   string        `json:"verify"`
	Change   *doctorChange `json:"change,omitempty"`
}

type doctorPlan struct {
	Summary string         `json:"summary"`
	Actions []doctorAction `json:"actions"`
	Limits  []string       `json:"limits"`
}

type doctorAnalysis struct {
	Model     string      `json:"model"`
	Text      string      `json:"text,omitempty"`
	Plan      *doctorPlan `json:"plan,omitempty"`
	Cut       bool        `json:"cut"`
	TokensIn  int64       `json:"tokens_in"`
	TokensOut int64       `json:"tokens_out"`
	Created   int64       `json:"created"`
}

// doctorDone: one applied change, with what undoes it.
type doctorDone struct {
	Change doctorChange          `json:"change"`
	OK     bool                  `json:"ok"`
	Error  string                `json:"error,omitempty"`
	Before *agent.DoctorIndexDef `json:"before,omitempty"` // the index a drop removed
}

type doctorChanges struct {
	Status  string       `json:"status"` // running done undoing undone
	Applied int64        `json:"applied"`
	Undone  int64        `json:"undone,omitempty"`
	Items   []doctorDone `json:"items"`
}

type doctorReportView struct {
	Summary struct {
		Connections, Active, Waiting, Longest, Buffer, Capacity, Tables int64
	}
	History bool
	Tables  []struct {
		Name        string
		Rows, Bytes int64
	}
	Statements []struct {
		Text                  string
		Calls, Examined, Sent int64
		Mean, Total           float64
	}
	Findings []struct{ Code, Object, Detail string }
	Checks   []struct {
		Code  string `json:"code"`
		State string `json:"state"`
	}
	Server *struct {
		Version string `json:"version"`
		Flavor  string `json:"flavor"`
	}
	Slow []struct {
		Text     string  `json:"text"`
		Count    int     `json:"count"`
		Total    float64 `json:"total"`
		Max      float64 `json:"max"`
		Examined int64   `json:"examined"`
		Dump     bool    `json:"dump,omitempty"`
	}
}

// mentioned: tables of the report a statement names, the largest after.
func mentioned(v *doctorReportView, engine string) []string {
	var texts []string
	for _, q := range v.Statements {
		texts = append(texts, q.Text)
	}
	for _, q := range v.Slow {
		if !q.Dump {
			texts = append(texts, q.Text)
		}
	}
	all := strings.Join(texts, "\n")
	var out []string
	add := func(name string) {
		if len(out) < 24 && name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	for _, t := range v.Tables {
		short := t.Name
		if engine == "pgsql" {
			_, short, _ = strings.Cut(t.Name, ".")
		}
		if regexp.MustCompile("(?i)(^|[^A-Za-z0-9_$])`?" + regexp.QuoteMeta(short) + "`?($|[^A-Za-z0-9_$])").MatchString(all) {
			add(t.Name)
		}
	}
	for _, f := range v.Findings {
		if f.Code == "duplicate" || f.Code == "primary" || f.Code == "scan" {
			add(f.Object)
		}
	}
	for i, t := range v.Tables {
		if i == 5 {
			break
		}
		add(t.Name)
	}
	return out
}

// parseDoctorPlan reads the plan; cut tells that the answer ran out and
// only its complete actions were kept.
func parseDoctorPlan(text string) (*doctorPlan, bool) {
	text = strings.TrimSpace(text)
	i := strings.Index(text, "{")
	if i < 0 {
		return nil, false
	}
	text = strings.TrimSuffix(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(text[i:]), "```")), "```")
	var p doctorPlan
	cut, ok := salvageJSON(text, &p)
	if !ok || len(p.Actions) > 10 || len(p.Limits) > 10 || p.Summary == "" && len(p.Actions) == 0 {
		return nil, false
	}
	clip := func(v string, n int) string {
		v = strings.TrimSpace(v)
		if r := []rune(v); len(r) > n {
			v = string(r[:n]) + "…"
		}
		return v
	}
	p.Summary = clip(p.Summary, 800)
	for k := range p.Limits {
		p.Limits[k] = clip(p.Limits[k], 400)
	}
	for k := range p.Actions {
		a := &p.Actions[k]
		a.Title, a.Evidence, a.Impact, a.Fix, a.Verify = clip(a.Title, 200), clip(a.Evidence, 1500), clip(a.Impact, 800), clip(a.Fix, 2000), clip(a.Verify, 800)
		if a.Level != "high" && a.Level != "medium" && a.Level != "low" {
			a.Level = "medium"
		}
		if a.Title == "" {
			return nil, false
		}
	}
	return &p, cut
}

// checkChanges keeps only the changes that fit the schema, with the SQL
// that will run.
func checkChanges(p *doctorPlan, engine, db string, schema []agent.DoctorTable) {
	for k := range p.Actions {
		c := p.Actions[k].Change
		if c == nil {
			continue
		}
		var t *agent.DoctorTable
		for i := range schema {
			if schema[i].Name == c.Table {
				t = &schema[i]
			}
		}
		params := agent.DoctorIndexParams{Engine: engine, Name: db, Op: c.Op, Table: c.Table, Index: c.Index, Columns: c.Columns, Prefix: c.Prefix}
		if c.Op == "drop_index" {
			params.Columns, params.Prefix = nil, nil
		}
		if len(params.Prefix) > 0 && !slices.ContainsFunc(params.Prefix, func(n int) bool { return n != 0 }) {
			params.Prefix = nil
		}
		if agent.CheckIndexChange(engine, t, params) != nil {
			p.Actions[k].Change = nil
			continue
		}
		name := c.Index
		if c.Op == "drop_index" {
			name = t.Index(c.Index).Name
		}
		p.Actions[k].Change = &doctorChange{Op: c.Op, Table: c.Table, Index: name, Columns: params.Columns, Prefix: params.Prefix,
			SQL: agent.IndexSQL(engine, db, params, name)}
	}
}

func (s *Server) doctorScope(w http.ResponseWriter, r *http.Request) (*User, *Database, bool) {
	u := userFrom(r)
	if !s.moduleAllowed(u, "dbdoctor") || u.Impersonator != "" {
		apiError(w, 403, "forbidden")
		return nil, nil, false
	}
	d, ok := s.dbFor(w, r)
	if !ok {
		return nil, nil, false
	}
	// The database's own owner or an administrator: guests of a shared
	// site see the report, but do not change the schema.
	if !u.IsAdmin() && (d.UserID == nil || *d.UserID != u.ID) {
		apiError(w, 403, "forbidden")
		return nil, nil, false
	}
	w.Header().Set("Cache-Control", "no-store")
	return u, d, true
}

func (s *Server) doctorAI(db, user int64) (*doctorAnalysis, *doctorChanges) {
	var a, c []byte
	if s.db.QueryRow("SELECT analysis,changes FROM db_doctor_ai WHERE db_id=? AND user_id=?", db, user).Scan(&a, &c) != nil {
		return nil, nil
	}
	var analysis *doctorAnalysis
	var changes *doctorChanges
	if len(a) > 0 {
		_ = json.Unmarshal(a, &analysis)
	}
	if len(c) > 0 {
		_ = json.Unmarshal(c, &changes)
	}
	return analysis, changes
}

func (s *Server) handleDBDoctorAI(w http.ResponseWriter, r *http.Request) {
	u, d, ok := s.doctorScope(w, r)
	if !ok {
		return
	}
	a, c := s.doctorAI(d.ID, u.ID)
	writeJSON(w, 200, map[string]any{"analysis": a, "changes": c})
}

func (s *Server) handleDBDoctorAnalyze(w http.ResponseWriter, r *http.Request) {
	u, d, ok := s.doctorScope(w, r)
	if !ok {
		return
	}
	var in struct{ Lang string }
	if !readJSON(w, r, &in) {
		return
	}
	if _, c := s.doctorAI(d.ID, u.ID); c != nil && (c.Status == "running" || c.Status == "undoing") {
		apiError(w, 409, "doctor_changing")
		return
	}
	raw, code := s.doctorReport(r.Context(), u, d)
	if code != "" {
		apiError(w, 502, code)
		return
	}
	var v doctorReportView
	if json.Unmarshal(raw, &v) != nil {
		apiError(w, 502, "module_down")
		return
	}
	var schema []agent.DoctorTable
	if tables := mentioned(&v, d.Engine); len(tables) > 0 {
		if err := s.agent.CallTimeout(r.Context(), 20*time.Second, "db.doctor.schema", agent.DoctorSchemaParams{Engine: d.Engine, Name: d.Name, Tables: tables}, &schema); err != nil {
			apiError(w, 502, "doctor_failed")
			return
		}
	}
	engine := map[string]string{"mysql": "MySQL", "pgsql": "PostgreSQL"}[d.Engine]
	version := ""
	if v.Server != nil {
		engine, version = cmpOr(v.Server.Flavor, engine), v.Server.Version
	}
	if len(v.Statements) > 12 {
		v.Statements = v.Statements[:12]
	}
	measurements := map[string]any{"Engine": engine, "Version": version, "Summary": v.Summary, "History": v.History,
		"Checks": v.Checks, "Findings": v.Findings, "Statements": v.Statements, "Slow": v.Slow, "Schema": schema}
	lang := "uk"
	if in.Lang == "en" {
		lang = "en"
	}
	code2, body, err := s.moduleCall(r.Context(), u, "dbdoctor", "POST", "/analyze", map[string]any{"Lang": lang, "Report": measurements}, http.Header{"X-Sova-Internal": {"1"}})
	var a doctorAnalysis
	if err != nil || code2 != 200 || json.Unmarshal(body, &a) != nil || strings.TrimSpace(a.Text) == "" || len(a.Text) > 48<<10 {
		var failure struct{ Error string }
		_ = json.Unmarshal(body, &failure)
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
	var cut bool
	if a.Plan, cut = parseDoctorPlan(a.Text); a.Plan != nil {
		a.Text, a.Cut = "", a.Cut || cut
		checkChanges(a.Plan, d.Engine, d.Name, schema)
	}
	a.Created = time.Now().Unix()
	data, _ := json.Marshal(a)
	if _, err := s.db.Exec(`INSERT INTO db_doctor_ai(db_id,user_id,analysis) VALUES(?,?,?)
 ON CONFLICT(db_id,user_id) DO UPDATE SET analysis=excluded.analysis`, d.ID, u.ID, data); err != nil {
		apiError(w, 500, "internal")
		return
	}
	writeJSON(w, 200, a)
}

type doctorTask struct {
	DB   int64
	User int64
	Undo bool
}

func (s *Server) handleDBDoctorApply(w http.ResponseWriter, r *http.Request) {
	u, d, ok := s.doctorScope(w, r)
	if !ok {
		return
	}
	var in struct {
		Actions []int
		Created int64
	}
	if !readJSON(w, r, &in) {
		return
	}
	a, c := s.doctorAI(d.ID, u.ID)
	if a == nil || a.Plan == nil || a.Created != in.Created {
		apiError(w, 409, "audit_changed")
		return
	}
	if c != nil && (c.Status == "running" || c.Status == "undoing") {
		apiError(w, 409, "doctor_changing")
		return
	}
	next := doctorChanges{Status: "running", Applied: time.Now().Unix(), Items: []doctorDone{}}
	for _, i := range in.Actions {
		if i < 0 || i >= len(a.Plan.Actions) || a.Plan.Actions[i].Change == nil {
			apiError(w, 400, "bad_request")
			return
		}
		next.Items = append(next.Items, doctorDone{Change: *a.Plan.Actions[i].Change})
	}
	if len(next.Items) == 0 {
		apiError(w, 400, "bad_request")
		return
	}
	s.queueDoctor(w, r, u, d, next, false)
}

func (s *Server) handleDBDoctorUndo(w http.ResponseWriter, r *http.Request) {
	u, d, ok := s.doctorScope(w, r)
	if !ok {
		return
	}
	_, c := s.doctorAI(d.ID, u.ID)
	if c == nil || c.Status != "done" || !slices.ContainsFunc(c.Items, func(x doctorDone) bool { return x.OK }) {
		apiError(w, 409, "audit_changed")
		return
	}
	c.Status = "undoing"
	s.queueDoctor(w, r, u, d, *c, true)
}

func (s *Server) queueDoctor(w http.ResponseWriter, r *http.Request, u *User, d *Database, c doctorChanges, undo bool) {
	data, _ := json.Marshal(c)
	// The lane of database imports: an index build on a large table may
	// take minutes and must not hold up the sites' tasks.
	kind := "dbimport.doctor"
	err := s.changeAndQueue(kind, nil, u, d.Engine+":"+d.Name, doctorTask{DB: d.ID, User: u.ID, Undo: undo}, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO db_doctor_ai(db_id,user_id,changes) VALUES(?,?,?)
 ON CONFLICT(db_id,user_id) DO UPDATE SET changes=excluded.changes`, d.ID, u.ID, data)
		return err
	})
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	action := "db.doctor.change"
	if undo {
		action = "db.doctor.undo"
	}
	s.audit(r, u, action, d.Engine+":"+d.Name, true, "")
	writeJSON(w, 202, c)
}

// taskDoctorChange runs the queued index changes one by one, or undoes the
// ones that succeeded, newest first.
func (s *Server) taskDoctorChange(ctx context.Context, params string, logf func(string, ...any)) error {
	var t doctorTask
	if err := json.Unmarshal([]byte(params), &t); err != nil {
		return err
	}
	_, c := s.doctorAI(t.DB, t.User)
	if c == nil {
		return errors.New("nothing to change")
	}
	save := func() {
		data, _ := json.Marshal(c)
		_, _ = s.db.Exec("UPDATE db_doctor_ai SET changes=? WHERE db_id=? AND user_id=?", data, t.DB, t.User)
	}
	d, err := scanDB(s.db.QueryRow(`SELECT `+dbCols+`WHERE d.id = ? AND d.trashed = 0`, t.DB))
	if err != nil {
		// Out of the trash again, the database must not be busy for ever.
		c.Status = "done"
		save()
		return errors.New("the database no longer exists")
	}
	failed := 0
	if !t.Undo {
		for i := range c.Items {
			x := &c.Items[i]
			if x.OK || x.Error != "" { // done before the panel was restarted
				if !x.OK {
					failed++
				}
				continue
			}
			p := agent.DoctorIndexParams{Engine: d.Engine, Name: d.Name, Op: x.Change.Op, Table: x.Change.Table, Index: x.Change.Index, Columns: x.Change.Columns, Prefix: x.Change.Prefix}
			logf("%s", x.Change.SQL)
			var before *agent.DoctorIndexDef
			if err := s.agent.CallTimeout(ctx, 21*time.Minute, "db.doctor.index", p, &before); err != nil {
				if ctx.Err() != nil {
					return ctx.Err() // the panel stops: it goes on after the start
				}
				x.Error = errText(err)
				failed++
				logf("failed: %s", x.Error)
			} else {
				x.OK, x.Before = true, before
			}
			save()
		}
		c.Status = "done"
		save()
		if failed == len(c.Items) {
			return errors.New("no change was applied")
		}
		return nil
	}
	for i := len(c.Items) - 1; i >= 0; i-- {
		x := &c.Items[i]
		if !x.OK {
			continue
		}
		p := agent.DoctorIndexParams{Engine: d.Engine, Name: d.Name, Table: x.Change.Table, Index: x.Change.Index}
		if x.Change.Op == "add_index" {
			p.Op = "drop_index"
		} else if x.Before != nil {
			p.Op, p.Columns, p.Prefix, p.Undo = "add_index", x.Before.Columns, x.Before.Prefix, true
		} else {
			continue
		}
		logf("%s", agent.IndexSQL(d.Engine, d.Name, p, p.Index))
		if err := s.agent.CallTimeout(ctx, 21*time.Minute, "db.doctor.index", p, nil); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			failed++
			logf("failed: %s", errText(err))
			x.Error = errText(err)
			save()
			continue
		}
		x.OK, x.Error = false, ""
		save()
	}
	if failed > 0 {
		// What is left can be undone once more.
		c.Status = "done"
		save()
		return errors.New("some changes could not be undone")
	}
	c.Status, c.Undone = "undone", time.Now().Unix()
	save()
	return nil
}

func errText(err error) string {
	m := err.Error()
	return m[:min(len(m), 300)]
}
