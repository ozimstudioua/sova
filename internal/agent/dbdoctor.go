package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Only the validated database name varies. Neither the browser nor a module
// supplies SQL. No table contents leave the engine: statements are shown
// only in their normalized form, values replaced with "?".
type DoctorParams struct {
	Engine string `json:"engine"`
	Name   string `json:"name"`
	Admin  bool   `json:"admin"`
}

type DoctorSample struct {
	Rows    []json.RawMessage `json:"rows"`
	History bool              `json:"history"`
	Load    map[string]int    `json:"load,omitempty"`
	Server  *DoctorServer     `json:"server,omitempty"`
	Slow    []DoctorSlow      `json:"slow,omitempty"`
}

const myDoctor = `
SET SESSION lock_wait_timeout=2;
SET SESSION group_concat_max_len=16384;
START TRANSACTION READ ONLY;
SELECT JSON_OBJECT('kind','summary','connections',COUNT(*),
 'active',COALESCE(SUM(COMMAND <> 'Sleep'),0),
 'waiting',COALESCE(SUM(COALESCE(LOWER(STATE) LIKE '%lock%',0) OR ID IN
    (SELECT trx_mysql_thread_id FROM information_schema.INNODB_TRX WHERE trx_state='LOCK WAIT')),0),
 'longest',COALESCE(MAX(IF(COMMAND <> 'Sleep',TIME,0)),0),
 'buffer',@@innodb_buffer_pool_size,'capacity',@@max_connections,
 'tables',(SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA=@db AND TABLE_TYPE='BASE TABLE'),
 'history',IF(@@performance_schema AND EXISTS(
   SELECT 1 FROM performance_schema.setup_consumers WHERE NAME='statements_digest' AND ENABLED='YES'),1,0))
 FROM information_schema.PROCESSLIST WHERE DB=@db AND ID<>CONNECTION_ID();
SELECT JSON_OBJECT('kind','table','name',TABLE_NAME,'rows',COALESCE(TABLE_ROWS,0),
 'bytes',COALESCE(DATA_LENGTH,0)+COALESCE(INDEX_LENGTH,0))
 FROM information_schema.TABLES WHERE TABLE_SCHEMA=@db AND TABLE_TYPE='BASE TABLE'
 ORDER BY DATA_LENGTH+INDEX_LENGTH DESC,TABLE_NAME LIMIT 101;
SELECT JSON_OBJECT('kind','index','table',TABLE_NAME,'name',INDEX_NAME,
 'primary',IF(INDEX_NAME='PRIMARY',1,0),'unique',1-NON_UNIQUE,
 'signature',IF(COUNT(COLUMN_NAME)=COUNT(*) AND INDEX_TYPE='BTREE',
 GROUP_CONCAT(CONCAT(HEX(COLUMN_NAME),':',COALESCE(SUB_PART,0),':',COALESCE(COLLATION,'')) ORDER BY SEQ_IN_INDEX),NULL))
 FROM information_schema.STATISTICS WHERE TABLE_SCHEMA=@db
 GROUP BY TABLE_NAME,INDEX_NAME,NON_UNIQUE,INDEX_TYPE ORDER BY TABLE_NAME,INDEX_NAME LIMIT 501;
COMMIT;
`

const myHistory = `
SELECT JSON_OBJECT('kind','statement','id',DIGEST,'calls',COUNT_STAR,
 'mean',ROUND(AVG_TIMER_WAIT/1000000000,2),'total',ROUND(SUM_TIMER_WAIT/1000000000,2),
 'scans',SUM_NO_INDEX_USED,'operation',SUBSTRING_INDEX(DIGEST_TEXT,' ',1),
 'text',LEFT(DIGEST_TEXT,1000),'examined',ROUND(SUM_ROWS_EXAMINED/COUNT_STAR),'sent',ROUND(SUM_ROWS_SENT/COUNT_STAR))
 FROM performance_schema.events_statements_summary_by_digest
 WHERE SCHEMA_NAME=@db AND DIGEST IS NOT NULL AND COUNT_STAR>0
 ORDER BY AVG_TIMER_WAIT DESC LIMIT 12;
`

// History is optional. Read only the system extension's own view.
const pgHistoryView = `EXISTS (SELECT 1 FROM pg_extension e JOIN pg_depend d ON d.refobjid=e.oid
 JOIN pg_class c ON d.objid=c.oid JOIN pg_namespace n ON c.relnamespace=n.oid
 JOIN pg_roles owner ON owner.oid=c.relowner
 WHERE owner.rolsuper AND c.relkind='v' AND e.extname='pg_stat_statements' AND n.nspname='public' AND c.relname='pg_stat_statements'
 AND d.classid='pg_class'::regclass AND d.refclassid='pg_extension'::regclass AND d.deptype='e')`

const pgDoctor = `
SET search_path=pg_catalog;
SET statement_timeout='4s';
SET lock_timeout='2s';
BEGIN READ ONLY;
SELECT json_build_object('kind','summary','connections',count(*),
 'active',count(*) FILTER (WHERE state='active'),
 'waiting',count(*) FILTER (WHERE wait_event_type='Lock'),
 'longest',coalesce(max(extract(epoch from now()-query_start)::int) FILTER (WHERE state='active'),0),
 'buffer',pg_size_bytes(current_setting('shared_buffers')),'capacity',current_setting('max_connections')::int,
 'tables',(SELECT count(*) FROM pg_stat_user_tables),
 'history',(` + pgHistoryView + `)::int)
 FROM pg_stat_activity WHERE datname=current_database() AND pid<>pg_backend_pid() AND backend_type='client backend';
SELECT json_build_object('kind','table','name',quote_ident(schemaname)||'.'||quote_ident(relname),
 'rows',n_live_tup,'bytes',pg_total_relation_size(relid),'scans',seq_scan,'lookups',coalesce(idx_scan,0),
 'dead',n_dead_tup)
 FROM pg_stat_user_tables ORDER BY pg_total_relation_size(relid) DESC,relid LIMIT 101;
SELECT json_build_object('kind','index','table',quote_ident(s.schemaname)||'.'||quote_ident(s.relname),
 'name',s.indexrelname,'primary',i.indisprimary::int,'unique',i.indisunique::int,
 'signature',CASE WHEN i.indpred IS NULL AND i.indexprs IS NULL AND i.indisvalid AND NOT i.indisexclusion
 THEN concat_ws(':',c.relam,i.indkey,i.indnkeyatts,i.indclass,i.indcollation,i.indoption) END)
 FROM pg_stat_user_indexes s JOIN pg_index i ON s.indexrelid=i.indexrelid JOIN pg_class c ON i.indexrelid=c.oid
 ORDER BY s.relid,s.indexrelid LIMIT 501;
COMMIT;
`

const pgHistory = `
SET search_path=pg_catalog;
SET statement_timeout='3s';
SET lock_timeout='1s';
BEGIN READ ONLY;
SET LOCAL ROLE pg_read_all_stats;
LOCK TABLE public.pg_stat_statements IN ACCESS SHARE MODE;
SELECT ` + pgHistoryView + ` AS trusted_view \gset
\if :trusted_view
SELECT json_build_object('kind','statement','id',queryid::text,'calls',calls,
 'mean',round(mean_exec_time::numeric,2),'total',round(total_exec_time::numeric,2),
 'text',left(query,1000),'examined',CASE WHEN calls>0 THEN rows/calls END)
 FROM public.pg_stat_statements WHERE dbid=(SELECT oid FROM pg_database WHERE datname=current_database())
 AND calls>0 AND queryid IS NOT NULL ORDER BY mean_exec_time DESC LIMIT 12;
\endif
COMMIT;
`

func handleDBDoctor(ctx context.Context, raw json.RawMessage) (any, error) {
	var p DoctorParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if !ValidEngine(p.Engine) || !ValidDBName(p.Name) {
		return nil, errors.New("invalid database")
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	return doctorSample(ctx, p, mysqlRaw, pgExec)
}

type doctorQuery func(context.Context, string) (string, error)

func doctorSample(ctx context.Context, p DoctorParams, my, pg doctorQuery) (DoctorSample, error) {
	var sample DoctorSample
	prefix := "SET @db=" + myLit(p.Name) + ";\n"
	exec, sql, history := my, myDoctor, myHistory
	load := `SELECT JSON_OBJECT('name',DB,'active',COUNT(*)) FROM information_schema.PROCESSLIST
 WHERE ID<>CONNECTION_ID() AND DB IS NOT NULL AND COMMAND<>'Sleep' GROUP BY DB ORDER BY COUNT(*) DESC LIMIT 100;`
	if p.Engine == "pgsql" {
		prefix = "\\c \"" + p.Name + "\"\n"
		exec, sql, history = pg, pgDoctor, pgHistory
		load = `SET search_path=pg_catalog;
SELECT json_build_object('name',datname,'active',count(*)) FROM pg_stat_activity
 WHERE pid<>pg_backend_pid() AND datname IS NOT NULL AND state='active' AND backend_type='client backend'
 GROUP BY datname ORDER BY count(*) DESC LIMIT 100;`
	}
	read := func(q string) ([]json.RawMessage, error) {
		out, err := exec(ctx, prefix+q+"\n")
		if err != nil || len(out) > 2<<20 {
			return nil, errors.New("database statistics unavailable")
		}
		var rows []json.RawMessage
		for line := range strings.Lines(out) {
			if strings.TrimSpace(line) == "" {
				continue
			}
			row := json.RawMessage(line)
			if !json.Valid(row) {
				return nil, errors.New("invalid database statistics")
			}
			rows = append(rows, row)
		}
		return rows, nil
	}
	rows, err := read(sql)
	var summary struct{ History int }
	if err != nil || len(rows) == 0 || json.Unmarshal(rows[0], &summary) != nil {
		return sample, errors.New("database statistics unavailable")
	}
	sample.Rows = rows
	if summary.History == 1 {
		if stmts, err := read(history); err == nil {
			sample.History = true
			for _, row := range stmts {
				sample.Rows = append(sample.Rows, normalizeRow(row))
			}
		}
	}
	if server, err := doctorServer(ctx, p, my, pg); err == nil {
		sample.Server = server
		if server.SlowLog && server.fileLog && server.slowFile != "" && p.Engine != "pgsql" {
			sample.Slow = slowLog(server.slowFile, p.Name)
		}
	}
	if p.Admin {
		if dbs, err := read(load); err == nil {
			sample.Load = map[string]int{}
			for _, row := range dbs {
				var db struct {
					Name   string
					Active int
				}
				if json.Unmarshal(row, &db) == nil && ValidDBName(db.Name) {
					sample.Load[db.Name] = db.Active
				}
			}
		}
	}
	return sample, nil
}

// normalizeRow replaces any values left in a statement's text.
func normalizeRow(row json.RawMessage) json.RawMessage {
	var m map[string]any
	if json.Unmarshal(row, &m) != nil {
		return row
	}
	if text, ok := m["text"].(string); ok {
		m["text"] = normalizeSQL(text)
	}
	b, err := json.Marshal(m)
	if err != nil {
		return row
	}
	return b
}
