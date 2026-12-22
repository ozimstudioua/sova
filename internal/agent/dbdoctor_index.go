package agent

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// DB Doctor's AI may propose one index change at a time. It names a table,
// an index and columns; the agent checks them against the live schema and
// builds the statement itself. No SQL text ever comes from outside.

var (
	myName = regexp.MustCompile(`^[A-Za-z0-9_$]{1,64}$`)
	pgName = regexp.MustCompile(`^[a-z_][a-z0-9_$]{0,62}$`)
)

type DoctorSchemaParams struct {
	Engine, Name string
	Tables       []string
}

type DoctorColumn struct {
	Name, Type string
	Null       bool `json:",omitempty"`
}

type DoctorIndexDef struct {
	Name            string
	Unique, Primary bool `json:",omitempty"`
	Columns         []string
	Prefix          []int `json:",omitempty"`
	// Kind: "" is a plain index, which the panel can build again as it was;
	// otherwise what is special (GIN, FULLTEXT, partial…): never dropped here.
	Kind string `json:",omitempty"`
}

type DoctorTable struct {
	Name    string
	Rows    int64
	Columns []DoctorColumn
	Indexes []DoctorIndexDef
}

// DoctorIndexParams: Op add_index or drop_index. Columns and Prefix only
// for add_index; Prefix is a length per column, 0 for the whole value.
type DoctorIndexParams struct {
	Engine, Name, Op, Table, Index string
	Columns                        []string
	Prefix                         []int
	// Undo: put back a dropped index, even one that another one covers.
	Undo bool
}

func (t *DoctorTable) Column(name string) *DoctorColumn {
	for i := range t.Columns {
		if t.Columns[i].Name == name {
			return &t.Columns[i]
		}
	}
	return nil
}

func (t *DoctorTable) Index(name string) *DoctorIndexDef {
	for i := range t.Indexes {
		if strings.EqualFold(t.Indexes[i].Name, name) {
			return &t.Indexes[i]
		}
	}
	return nil
}

// splitPgTable: schema.table as DB Doctor names it, plain identifiers only.
func splitPgTable(name string) (string, string, bool) {
	schema, table, ok := strings.Cut(name, ".")
	if !ok {
		schema, table = "public", name
	}
	return schema, table, pgName.MatchString(schema) && pgName.MatchString(table)
}

func validTable(engine, name string) bool {
	if engine == "pgsql" {
		_, _, ok := splitPgTable(name)
		return ok
	}
	return myName.MatchString(name)
}

func handleDBDoctorSchema(ctx context.Context, raw json.RawMessage) (any, error) {
	var p DoctorSchemaParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if !ValidEngine(p.Engine) || !ValidDBName(p.Name) || len(p.Tables) == 0 || len(p.Tables) > 30 {
		return nil, errors.New("invalid database")
	}
	var tables []string
	for _, t := range p.Tables {
		if validTable(p.Engine, t) && !slices.Contains(tables, t) {
			tables = append(tables, t)
		}
	}
	if len(tables) == 0 {
		return []DoctorTable{}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return doctorSchema(ctx, p.Engine, p.Name, tables, mysqlRaw, pgExec)
}

func doctorSchema(ctx context.Context, engine, db string, tables []string, my, pg doctorQuery) ([]DoctorTable, error) {
	var query string
	exec := my
	if engine == "pgsql" {
		exec = pg
		var pairs []string
		for _, t := range tables {
			schema, table, _ := splitPgTable(t)
			pairs = append(pairs, "("+pgLit(schema)+","+pgLit(table)+")")
		}
		in := "(n.nspname,c.relname) IN (" + strings.Join(pairs, ",") + ")"
		query = `\c ` + pgIdent(db) + `
SET search_path=pg_catalog;
SET statement_timeout='5s';
BEGIN READ ONLY;
SELECT json_build_object('kind','table','table',n.nspname||'.'||c.relname,'rows',greatest(c.reltuples,0)::bigint)
 FROM pg_class c JOIN pg_namespace n ON c.relnamespace=n.oid WHERE c.relkind IN ('r','p') AND ` + in + `;
SELECT json_build_object('kind','column','table',n.nspname||'.'||c.relname,'name',a.attname,
 'type',format_type(a.atttypid,a.atttypmod),'null',NOT a.attnotnull)
 FROM pg_attribute a JOIN pg_class c ON a.attrelid=c.oid JOIN pg_namespace n ON c.relnamespace=n.oid
 WHERE c.relkind IN ('r','p') AND a.attnum>0 AND NOT a.attisdropped AND ` + in + ` ORDER BY c.oid,a.attnum LIMIT 2000;
SELECT json_build_object('kind','index','table',n.nspname||'.'||c.relname,'name',ic.relname,
 'unique',i.indisunique,'primary',i.indisprimary,
 'special',CASE WHEN am.amname<>'btree' THEN am.amname WHEN i.indpred IS NOT NULL THEN 'partial'
   WHEN i.indnkeyatts<>i.indnatts THEN 'include' WHEN EXISTS(SELECT 1 FROM unnest(i.indoption) o WHERE o<>0) THEN 'order'
   WHEN EXISTS(SELECT 1 FROM unnest(i.indclass) o JOIN pg_opclass oc ON oc.oid=o WHERE NOT oc.opcdefault) THEN 'opclass'
   WHEN EXISTS(SELECT 1 FROM unnest(i.indkey,i.indcollation) k(num,coll) JOIN pg_attribute a ON a.attrelid=i.indrelid AND a.attnum=k.num
     WHERE k.coll<>0 AND k.coll<>a.attcollation) THEN 'collation'
   WHEN NOT i.indisvalid THEN 'invalid' ELSE '' END,
 'columns',(SELECT json_agg(coalesce(a.attname,'(expression)') ORDER BY k.ord)
   FROM unnest(i.indkey) WITH ORDINALITY k(attnum,ord) LEFT JOIN pg_attribute a ON a.attrelid=i.indrelid AND a.attnum=k.attnum))
 FROM pg_index i JOIN pg_class ic ON ic.oid=i.indexrelid JOIN pg_am am ON am.oid=ic.relam JOIN pg_class c ON c.oid=i.indrelid
 JOIN pg_namespace n ON c.relnamespace=n.oid WHERE ` + in + ` ORDER BY c.oid,ic.relname LIMIT 500;
COMMIT;
`
	} else {
		var names []string
		for _, t := range tables {
			names = append(names, myLit(t))
		}
		in := "TABLE_SCHEMA=" + myLit(db) + " AND TABLE_NAME IN (" + strings.Join(names, ",") + ")"
		query = `SET SESSION lock_wait_timeout=2;
SELECT JSON_OBJECT('kind','table','table',TABLE_NAME,'rows',COALESCE(TABLE_ROWS,0))
 FROM information_schema.TABLES WHERE TABLE_TYPE='BASE TABLE' AND ` + in + `;
SELECT JSON_OBJECT('kind','column','table',TABLE_NAME,'name',COLUMN_NAME,'type',COLUMN_TYPE,'null',IS_NULLABLE='YES')
 FROM information_schema.COLUMNS WHERE ` + in + ` ORDER BY TABLE_NAME,ORDINAL_POSITION LIMIT 2000;
SELECT JSON_OBJECT('kind','index','table',TABLE_NAME,'name',INDEX_NAME,'unique',NON_UNIQUE=0,'primary',INDEX_NAME='PRIMARY',
 'column',COALESCE(COLUMN_NAME,'(expression)'),'prefix',COALESCE(SUB_PART,0),
 'special',CASE WHEN INDEX_TYPE<>'BTREE' THEN INDEX_TYPE WHEN s.COLLATION='D' THEN 'order' ELSE '' END)
 FROM information_schema.STATISTICS s WHERE ` + in + ` ORDER BY TABLE_NAME,INDEX_NAME,SEQ_IN_INDEX LIMIT 2000;
`
	}
	out, err := exec(ctx, query)
	if err != nil || len(out) > 4<<20 {
		return nil, errors.New("database schema unavailable")
	}
	var result []DoctorTable
	byName := map[string]int{}
	for line := range strings.Lines(out) {
		var row struct {
			Kind, Table, Name, Type, Column, Special string
			Rows                                     int64
			Null, Unique, Primary                    bool
			Prefix                                   int
			Columns                                  []string
		}
		if strings.TrimSpace(line) == "" || json.Unmarshal([]byte(line), &row) != nil {
			continue
		}
		if row.Kind == "table" {
			byName[row.Table] = len(result)
			result = append(result, DoctorTable{Name: row.Table, Rows: row.Rows, Columns: []DoctorColumn{}, Indexes: []DoctorIndexDef{}})
			continue
		}
		i, ok := byName[row.Table]
		if !ok {
			continue
		}
		t := &result[i]
		switch row.Kind {
		case "column":
			t.Columns = append(t.Columns, DoctorColumn{Name: row.Name, Type: row.Type, Null: row.Null})
		case "index":
			x := t.Index(row.Name)
			if x == nil {
				t.Indexes = append(t.Indexes, DoctorIndexDef{Name: row.Name, Unique: row.Unique, Primary: row.Primary})
				x = &t.Indexes[len(t.Indexes)-1]
			}
			x.Kind = cmp.Or(x.Kind, row.Special)
			if row.Columns != nil {
				x.Columns = row.Columns
			} else {
				x.Columns = append(x.Columns, row.Column)
				x.Prefix = append(x.Prefix, row.Prefix)
			}
		}
	}
	for i := range result {
		for j := range result[i].Indexes {
			if !slices.ContainsFunc(result[i].Indexes[j].Prefix, func(n int) bool { return n > 0 }) {
				result[i].Indexes[j].Prefix = nil
			}
		}
	}
	return result, nil
}

// CheckIndexChange tells whether a change fits the table as it is now.
func CheckIndexChange(engine string, t *DoctorTable, p DoctorIndexParams) error {
	valid := myName.MatchString
	if engine == "pgsql" {
		valid = pgName.MatchString
	}
	if t == nil || !valid(p.Index) {
		return errors.New("unknown table or bad index name")
	}
	switch p.Op {
	case "add_index":
		if len(p.Columns) == 0 || len(p.Columns) > 8 && !p.Undo || len(p.Columns) > 32 || len(p.Prefix) > len(p.Columns) {
			return errors.New("bad columns")
		}
		if t.Index(p.Index) != nil {
			return errors.New("index exists")
		}
		for i, c := range p.Columns {
			if t.Column(c) == nil || slices.Index(p.Columns, c) != i {
				return fmt.Errorf("unknown column %s", c)
			}
			if i < len(p.Prefix) && (p.Prefix[i] < 0 || p.Prefix[i] > 3072 || p.Prefix[i] > 0 && engine == "pgsql") {
				return errors.New("bad prefix")
			}
		}
		// An index that an existing one already starts with adds nothing.
		for _, x := range t.Indexes {
			if !p.Undo && x.Kind == "" && len(x.Columns) >= len(p.Columns) && slices.Equal(x.Columns[:len(p.Columns)], p.Columns) {
				return fmt.Errorf("index %s already covers these columns", x.Name)
			}
		}
	case "drop_index":
		x := t.Index(p.Index)
		if x == nil {
			return errors.New("no such index")
		}
		if x.Primary || x.Unique || slices.Contains(x.Columns, "(expression)") {
			return errors.New("primary, unique and expression indexes are kept")
		}
		if x.Kind != "" {
			return fmt.Errorf("special index (%s) is kept", x.Kind)
		}
	default:
		return errors.New("unknown change")
	}
	return nil
}

func handleDBDoctorIndex(ctx context.Context, raw json.RawMessage) (any, error) {
	var p DoctorIndexParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if !ValidEngine(p.Engine) || !ValidDBName(p.Name) || !validTable(p.Engine, p.Table) {
		return nil, errors.New("invalid database")
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	return doctorIndex(ctx, p, mysqlRaw, pgExec)
}

// doctorIndex applies one change and returns the index as it was before a
// drop, so the change can be undone.
func doctorIndex(ctx context.Context, p DoctorIndexParams, my, pg doctorQuery) (*DoctorIndexDef, error) {
	tables, err := doctorSchema(ctx, p.Engine, p.Name, []string{p.Table}, my, pg)
	if err != nil {
		return nil, err
	}
	var t *DoctorTable
	if len(tables) == 1 {
		t = &tables[0]
	}
	if err := CheckIndexChange(p.Engine, t, p); err != nil {
		return nil, err
	}
	var before *DoctorIndexDef
	if p.Op == "drop_index" {
		x := *t.Index(p.Index)
		before = &x
	}
	name := p.Index
	if before != nil {
		name = before.Name
	}
	sql := IndexSQL(p.Engine, p.Name, p, name)
	if p.Engine == "pgsql" {
		head := `\c ` + pgIdent(p.Name) + "\nSET lock_timeout='10s';\n"
		// A name is one for the whole schema: another table may have it.
		schema, table, _ := splitPgTable(p.Table)
		from := " FROM pg_catalog.pg_class ic JOIN pg_catalog.pg_namespace n ON n.oid=ic.relnamespace"
		where := " WHERE n.nspname=" + pgLit(schema) + " AND ic.relname=" + pgLit(p.Index)
		if p.Op == "add_index" {
			out, err := pg(ctx, head+"SELECT 'taken'"+from+where+";\n")
			if err != nil {
				return nil, errors.New(shortError(err))
			}
			if strings.Contains(out, "taken") {
				return nil, errors.New("this name is taken in the schema")
			}
		}
		if _, err := pg(ctx, head+sql+"\n"); err != nil {
			if p.Op == "add_index" {
				// A failed concurrent build leaves an invalid index behind.
				// Only that one goes, not an index somebody else has made.
				clean, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
				defer stop()
				out, e := pg(clean, head+"SELECT 'leftover'"+from+" JOIN pg_catalog.pg_index i ON i.indexrelid=ic.oid JOIN pg_catalog.pg_class c ON c.oid=i.indrelid"+
					where+" AND c.relname="+pgLit(table)+" AND NOT i.indisvalid;\n")
				if e != nil || !strings.Contains(out, "leftover") {
					return nil, errors.New(shortError(err))
				}
				_, _ = pg(clean, head+"DROP INDEX CONCURRENTLY IF EXISTS "+pgIdent(schema)+"."+pgIdent(p.Index)+";\n")
			}
			return nil, errors.New(shortError(err))
		}
		return before, nil
	}
	if _, err := my(ctx, "SET SESSION lock_wait_timeout=10;\n"+sql+"\n"); err != nil {
		return nil, errors.New(shortError(err))
	}
	return before, nil
}

func myIdent(s string) string { return "`" + strings.ReplaceAll(s, "`", "``") + "`" }

// IndexSQL is the statement a change runs, as it is shown to the person.
// Online: InnoDB keeps the table readable and writable while it builds;
// PostgreSQL builds concurrently.
func IndexSQL(engine, db string, p DoctorIndexParams, index string) string {
	if engine == "pgsql" {
		schema, table, _ := splitPgTable(p.Table)
		if p.Op == "drop_index" {
			return "DROP INDEX CONCURRENTLY " + pgIdent(schema) + "." + pgIdent(index) + ";"
		}
		var cols []string
		for _, c := range p.Columns {
			cols = append(cols, pgIdent(c))
		}
		return "CREATE INDEX CONCURRENTLY " + pgIdent(index) + " ON " + pgIdent(schema) + "." + pgIdent(table) + " (" + strings.Join(cols, ", ") + ");"
	}
	sql := "ALTER TABLE " + myIdent(db) + "." + myIdent(p.Table) + " "
	if p.Op == "drop_index" {
		sql += "DROP INDEX " + myIdent(index)
	} else {
		var cols []string
		for i, c := range p.Columns {
			col := myIdent(c)
			if i < len(p.Prefix) && p.Prefix[i] > 0 {
				col += fmt.Sprintf("(%d)", p.Prefix[i])
			}
			cols = append(cols, col)
		}
		sql += "ADD INDEX " + myIdent(index) + " (" + strings.Join(cols, ", ") + ")"
	}
	return sql + ", ALGORITHM=INPLACE, LOCK=NONE;"
}

func shortError(err error) string {
	l := firstLine(err.Error())
	return l[:min(len(l), 300)]
}
