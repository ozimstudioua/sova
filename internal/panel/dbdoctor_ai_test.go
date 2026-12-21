package panel

import (
	"strings"
	"testing"

	"sova/internal/agent"
)

func TestDoctorPlan(t *testing.T) {
	schema := []agent.DoctorTable{{Name: "character_hardcore", Rows: 1024,
		Columns: []agent.DoctorColumn{{Name: "id", Type: "int"}, {Name: "completed", Type: "tinyint"}, {Name: "death_time", Type: "int"}, {Name: "death_details", Type: "text"}},
		Indexes: []agent.DoctorIndexDef{{Name: "PRIMARY", Primary: true, Unique: true, Columns: []string{"id"}}, {Name: "idx_done", Columns: []string{"completed"}}}}}
	text := "```json\n" + `{"summary":"ok","actions":[
 {"title":"Index the hardcore list","level":"high","evidence":"e","fix":"f","change":{"op":"add_index","table":"character_hardcore","index":"idx_character_hardcore_completed_death_time","columns":["completed","death_time"],"prefix":[0,0]}},
 {"title":"Bad column","level":"x","change":{"op":"add_index","table":"character_hardcore","index":"idx_y","columns":["nope"]}},
 {"title":"Drop primary","change":{"op":"drop_index","table":"character_hardcore","index":"PRIMARY"}},
 {"title":"Other table","change":{"op":"add_index","table":"users","index":"idx_u","columns":["id"]}},
 {"title":"Rewrite LOCATE"}],"limits":[]}` + "\n```"
	p, _ := parseDoctorPlan(text)
	if p == nil || len(p.Actions) != 5 || p.Actions[1].Level != "medium" {
		t.Fatalf("%+v", p)
	}
	checkChanges(p, "mysql", "acore_characters", schema)
	c := p.Actions[0].Change
	if c == nil || c.Prefix != nil || c.SQL != "ALTER TABLE `acore_characters`.`character_hardcore` ADD INDEX `idx_character_hardcore_completed_death_time` (`completed`, `death_time`), ALGORITHM=INPLACE, LOCK=NONE;" {
		t.Fatalf("%+v", c)
	}
	for _, i := range []int{1, 2, 3, 4} {
		if p.Actions[i].Change != nil {
			t.Fatalf("action %d kept a change: %+v", i, p.Actions[i].Change)
		}
	}
	if bad, _ := parseDoctorPlan("no json"); bad != nil {
		t.Fatal("text accepted")
	}
	if bad, _ := parseDoctorPlan(`{"actions":[{"title":""}]}`); bad != nil {
		t.Fatal("bad plan accepted")
	}
	var v doctorReportView
	v.Tables = append(v.Tables, struct {
		Name        string
		Rows, Bytes int64
	}{Name: "characters"}, struct {
		Name        string
		Rows, Bytes int64
	}{Name: "character_hardcore"}, struct {
		Name        string
		Rows, Bytes int64
	}{Name: "mail"})
	v.Slow = append(v.Slow, struct {
		Text     string  `json:"text"`
		Count    int     `json:"count"`
		Total    float64 `json:"total"`
		Max      float64 `json:"max"`
		Examined int64   `json:"examined"`
		Dump     bool    `json:"dump,omitempty"`
	}{Text: "SELECT hc.id FROM character_hardcore hc LEFT JOIN characters c ON c.guid = hc.guid"})
	got := strings.Join(mentioned(&v, "mysql"), ",")
	if got != "characters,character_hardcore,mail" {
		t.Fatal(got)
	}
}
