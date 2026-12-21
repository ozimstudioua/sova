package agent

import (
	"context"
	"strings"
	"testing"
)

func TestDoctorIndex(t *testing.T) {
	schema := `{"kind":"table","table":"characters","rows":5561}
{"kind":"column","table":"characters","name":"guid","type":"int unsigned","null":false}
{"kind":"column","table":"characters","name":"account","type":"int unsigned","null":false}
{"kind":"column","table":"characters","name":"name","type":"varchar(12)","null":false}
{"kind":"index","table":"characters","name":"PRIMARY","unique":true,"primary":true,"column":"guid","prefix":0}
{"kind":"index","table":"characters","name":"idx_account","unique":false,"primary":false,"column":"account","prefix":0}
{"kind":"index","table":"characters","name":"idx_characters_account","unique":false,"primary":false,"column":"account","prefix":0}
`
	var ran []string
	my := func(_ context.Context, sql string) (string, error) {
		if strings.Contains(sql, "information_schema") {
			if !strings.Contains(sql, "TABLE_NAME IN ('characters')") || !strings.Contains(sql, "TABLE_SCHEMA='acore'") {
				t.Fatal(sql)
			}
			return schema, nil
		}
		ran = append(ran, sql)
		return "", nil
	}
	ctx := context.Background()
	tables, err := doctorSchema(ctx, "mysql", "acore", []string{"characters"}, my, nil)
	if err != nil || len(tables) != 1 || len(tables[0].Columns) != 3 || len(tables[0].Indexes) != 3 || tables[0].Rows != 5561 {
		t.Fatalf("%+v %v", tables, err)
	}
	bad := []DoctorIndexParams{
		{Op: "add_index", Table: "characters", Index: "idx_x", Columns: []string{"missing"}},
		{Op: "add_index", Table: "characters", Index: "idx_x", Columns: []string{"account"}},      // covered
		{Op: "add_index", Table: "characters", Index: "idx_account", Columns: []string{"name"}},   // exists
		{Op: "add_index", Table: "characters", Index: "bad name", Columns: []string{"name"}},      // name
		{Op: "add_index", Table: "characters", Index: "idx_n", Columns: []string{"name", "name"}}, // twice
		{Op: "drop_index", Table: "characters", Index: "PRIMARY"},
		{Op: "drop_index", Table: "characters", Index: "nope"},
		{Op: "drop_table", Table: "characters", Index: "idx_account"},
	}
	for _, p := range bad {
		if CheckIndexChange("mysql", &tables[0], p) == nil {
			t.Errorf("allowed %+v", p)
		}
	}
	p := DoctorIndexParams{Engine: "mysql", Name: "acore", Op: "add_index", Table: "characters", Index: "idx_characters_name_account", Columns: []string{"name", "account"}, Prefix: []int{8, 0}}
	if before, err := doctorIndex(ctx, p, my, nil); err != nil || before != nil {
		t.Fatal(before, err)
	}
	if want := "ALTER TABLE `acore`.`characters` ADD INDEX `idx_characters_name_account` (`name`(8), `account`), ALGORITHM=INPLACE, LOCK=NONE;"; !strings.Contains(ran[0], want) || !strings.Contains(ran[0], "lock_wait_timeout") {
		t.Fatal(ran[0])
	}
	before, err := doctorIndex(ctx, DoctorIndexParams{Engine: "mysql", Name: "acore", Op: "drop_index", Table: "characters", Index: "idx_characters_account"}, my, nil)
	if err != nil || before == nil || before.Columns[0] != "account" || !strings.Contains(ran[1], "DROP INDEX `idx_characters_account`") {
		t.Fatal(before, err, ran)
	}
	if got := IndexSQL("pgsql", "shop", DoctorIndexParams{Op: "add_index", Table: "public.orders", Columns: []string{"user_id", "created"}}, "idx_orders_user_id_created"); got != `CREATE INDEX CONCURRENTLY "idx_orders_user_id_created" ON "public"."orders" ("user_id", "created");` {
		t.Fatal(got)
	}
}
