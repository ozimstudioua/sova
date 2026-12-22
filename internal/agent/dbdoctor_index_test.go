package agent

import (
	"context"
	"errors"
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

func TestDoctorIndexPostgres(t *testing.T) {
	schema := `{"kind":"table","table":"public.orders","rows":10}
{"kind":"column","table":"public.orders","name":"a","type":"integer"}
{"kind":"column","table":"public.orders","name":"b","type":"integer"}
{"kind":"index","table":"public.orders","name":"idx_a","columns":["a"],"special":""}
{"kind":"index","table":"public.orders","name":"idx_a_open","columns":["a","b"],"special":"partial"}
`
	taken, leftover := "", ""
	var ran []string
	pg := func(_ context.Context, sql string) (string, error) {
		switch {
		case strings.Contains(sql, "json_build_object"):
			return schema, nil
		case strings.Contains(sql, "'taken'"):
			return taken, nil
		case strings.Contains(sql, "'leftover'"):
			return leftover, nil
		}
		ran = append(ran, sql)
		if strings.Contains(sql, "CREATE INDEX") {
			return "", errors.New("deadlock")
		}
		return "", nil
	}
	ctx := context.Background()
	add := DoctorIndexParams{Engine: "pgsql", Name: "shop", Op: "add_index", Table: "public.orders", Index: "idx_b", Columns: []string{"b"}}
	// The name belongs to another table's index: nothing runs at all.
	taken = "taken\n"
	if _, err := doctorIndex(ctx, add, nil, pg); err == nil || len(ran) != 0 {
		t.Fatal(err, ran)
	}
	// The build fails: only an unfinished index of this table is cleaned up.
	taken = ""
	if _, err := doctorIndex(ctx, add, nil, pg); err == nil || len(ran) != 1 {
		t.Fatal(err, ran)
	}
	ran, leftover = nil, "leftover\n"
	if _, err := doctorIndex(ctx, add, nil, pg); err == nil || len(ran) != 2 || !strings.Contains(ran[1], "DROP INDEX") {
		t.Fatal(err, ran)
	}
	tables, _ := doctorSchema(ctx, "pgsql", "shop", []string{"public.orders"}, nil, pg)
	drop := DoctorIndexParams{Op: "drop_index", Table: "public.orders", Index: "idx_a_open"}
	if CheckIndexChange("pgsql", &tables[0], drop) == nil {
		t.Fatal("a partial index may be dropped")
	}
	// A partial index covers nothing; a dropped duplicate can be put back.
	if err := CheckIndexChange("pgsql", &tables[0], DoctorIndexParams{Op: "add_index", Index: "idx_ab", Columns: []string{"a", "b"}}); err != nil {
		t.Fatal(err)
	}
	dup := DoctorIndexParams{Op: "add_index", Index: "idx_a2", Columns: []string{"a"}}
	if CheckIndexChange("pgsql", &tables[0], dup) == nil {
		t.Fatal("a duplicate may be added")
	}
	dup.Undo = true
	if err := CheckIndexChange("pgsql", &tables[0], dup); err != nil {
		t.Fatal(err)
	}
}

func TestNormalizeCutStatement(t *testing.T) {
	for in, want := range map[string]string{
		"SELECT * FROM t WHERE mail = 'ivan@exam":        "SELECT * FROM t WHERE mail = ?…",
		"UPDATE t SET a = 'x', b = \"secret text":        "UPDATE t SET a = ?, b = ?…",
		"SELECT 'line \\\n two' FROM t WHERE a = 'done'": "SELECT ? FROM t WHERE a = ?",
	} {
		if got := normalizeSQL(in); got != want {
			t.Errorf("%q → %q", in, got)
		}
	}
}
