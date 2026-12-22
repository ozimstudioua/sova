package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// What DB Doctor needs to know about the engine itself: whether statement
// history and the slow log are on, and how the buffer compares with the
// data. Read for administrators only; changed only on their request.
type DoctorServer struct {
	Version   string `json:"version"`
	Flavor    string `json:"flavor"`
	History   bool   `json:"history"` // performance_schema / pg_stat_statements loaded
	Digest    bool   `json:"digest"`  // MySQL: statements_digest consumer on
	Extension bool   `json:"extension"`
	SlowLog   bool   `json:"slow_log"`
	// Seconds; for PostgreSQL log_min_duration_statement, -1 when off.
	LongQuery float64 `json:"long_query"`
	Buffer    int64   `json:"buffer"`
	Data      int64   `json:"data"` // InnoDB data and indexes / all databases
	RAM       int64   `json:"ram"`
	// Written to the configuration but not running until a restart.
	ConfBuffer  int64    `json:"conf_buffer,omitempty"`
	ConfHistory *bool    `json:"conf_history,omitempty"`
	Pending     []string `json:"pending,omitempty"`
	slowFile    string
	fileLog     bool
}

// DoctorSlow is one kind of statement from the slow query log, its literal
// values replaced, so no data of a table leaves the engine.
type DoctorSlow struct {
	Text     string  `json:"text"`
	Count    int     `json:"count"`
	Total    float64 `json:"total"` // seconds
	Max      float64 `json:"max"`
	Examined int64   `json:"examined"`       // rows examined, on average
	Dump     bool    `json:"dump,omitempty"` // a backup reading a whole table
}

const myServer = `SELECT JSON_OBJECT('version',@@version,'pfs',@@performance_schema,
 'digest',(SELECT COUNT(*) FROM performance_schema.setup_consumers WHERE NAME='statements_digest' AND ENABLED='YES'),
 'slowlog',@@slow_query_log,'long',@@long_query_time,'output',@@log_output,'slowfile',@@slow_query_log_file,'datadir',@@datadir,
 'buffer',@@innodb_buffer_pool_size,
 'data',(SELECT COALESCE(SUM(DATA_LENGTH+INDEX_LENGTH),0) FROM information_schema.TABLES WHERE ENGINE='InnoDB'));
`

const pgServer = `SET search_path=pg_catalog;
SELECT json_build_object('version',current_setting('server_version'),
 'preload',current_setting('shared_preload_libraries') ~ '(^|[ ,])pg_stat_statements($|[ ,])',
 'ext',EXISTS(SELECT 1 FROM pg_extension WHERE extname='pg_stat_statements'),
 'long',(SELECT setting::numeric/1000 FROM pg_settings WHERE name='log_min_duration_statement'),
 'buffer',pg_size_bytes(current_setting('shared_buffers')),
 'data',(SELECT sum(pg_database_size(oid)) FROM pg_database),
 'pending',(SELECT coalesce(json_agg(name),'[]'::json) FROM pg_settings WHERE pending_restart));
`

func doctorServer(ctx context.Context, p DoctorParams, my, pg doctorQuery) (*DoctorServer, error) {
	s := &DoctorServer{RAM: int64(MemTotalMB()) << 20}
	if p.Engine == "pgsql" {
		out, err := pg(ctx, "\\c \""+p.Name+"\"\n"+pgServer)
		if err != nil {
			return nil, err
		}
		var v struct {
			Version      string
			Preload, Ext bool
			Long         float64
			Buffer, Data float64
			Pending      []string
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &v); err != nil {
			return nil, err
		}
		s.Flavor, s.Version, s.History, s.Extension = "postgresql", v.Version, v.Preload, v.Ext
		s.LongQuery, s.SlowLog = v.Long, v.Long >= 0
		s.Buffer, s.Data, s.Pending = int64(v.Buffer), int64(v.Data), v.Pending
		return s, nil
	}
	out, err := my(ctx, myServer)
	if err != nil {
		return nil, err
	}
	var v struct {
		Version, Output, Slowfile, Datadir string
		Pfs, Digest, Slowlog               int
		Long, Buffer, Data                 float64
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &v); err != nil {
		return nil, err
	}
	s.Flavor, s.Version = mysqlTitle(), v.Version
	s.History, s.Digest, s.SlowLog, s.LongQuery = v.Pfs == 1, v.Digest > 0, v.Slowlog == 1, v.Long
	s.Buffer, s.Data = int64(v.Buffer), int64(v.Data)
	s.fileLog = strings.Contains(strings.ToUpper(v.Output), "FILE")
	if s.slowFile = v.Slowfile; s.slowFile != "" && !filepath.IsAbs(s.slowFile) {
		s.slowFile = filepath.Join(v.Datadir, s.slowFile)
	}
	conf := myDefaults(ctx)
	if b := mySize(conf["innodb_buffer_pool_size"]); b > 0 && bufferPending(b, s.Buffer, bufferUnit(ctx, my)) {
		s.ConfBuffer = b
	}
	if raw, ok := conf["performance_schema"]; ok {
		on := myBool(raw)
		if on != s.History {
			s.ConfHistory = &on
		}
	}
	return s, nil
}

// bufferUnit: MySQL silently rounds the buffer up to a multiple of chunk size
// times instances (often 1 GiB). MariaDB has no instances; 0 there.
func bufferUnit(ctx context.Context, my doctorQuery) int64 {
	if !isMySQL() {
		return 0
	}
	out, err := my(ctx, "SELECT @@innodb_buffer_pool_chunk_size*@@innodb_buffer_pool_instances;\n")
	if err != nil {
		return 0
	}
	n, _ := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	return n
}

// bufferPending: whether a restart would make the running buffer differ.
func bufferPending(conf, running, unit int64) bool {
	if unit > 0 {
		conf = (conf + unit - 1) / unit * unit
	}
	return conf != running
}

// myDefaults: the [mysqld] options the configuration files give, the last
// one of each winning, as the server reads them at its start.
func myDefaults(ctx context.Context) map[string]string {
	out := map[string]string{}
	// MariaDB's tool takes --mysqld (its server groups); MySQL's the group names.
	for _, args := range [][]string{{"my_print_defaults", "--mysqld"}, {"my_print_defaults", "mysqld", "server"}, {"mariadb-print-defaults", "--mysqld"}} {
		if _, err := exec.LookPath(args[0]); err != nil {
			continue
		}
		b, err := exec.CommandContext(ctx, args[0], args[1:]...).Output()
		if err != nil {
			continue
		}
		for line := range strings.Lines(string(b)) {
			k, v, _ := strings.Cut(strings.TrimPrefix(strings.TrimSpace(line), "--"), "=")
			out[strings.ReplaceAll(strings.ToLower(k), "-", "_")] = strings.TrimSpace(v)
		}
		break
	}
	return out
}

func myBool(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "1", "on", "true", "yes":
		return true
	}
	return false
}

func mySize(v string) int64 {
	v = strings.TrimSpace(strings.ToUpper(v))
	if v == "" {
		return 0
	}
	mult := int64(1)
	switch v[len(v)-1] {
	case 'K':
		mult = 1 << 10
	case 'M':
		mult = 1 << 20
	case 'G':
		mult = 1 << 30
	case 'T':
		mult = 1 << 40
	}
	if mult > 1 {
		v = v[:len(v)-1]
	}
	n, err := strconv.ParseFloat(v, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return int64(n * float64(mult))
}

var (
	slowQuoted  = regexp.MustCompile(`(?s)'(?:[^'\\]|\\.|'')*'|"(?:[^"\\]|\\.)*"`)
	slowNumber  = regexp.MustCompile(`\b-?\d+(?:\.\d+)?\b|\b0x[0-9a-fA-F]+\b`)
	slowList    = regexp.MustCompile(`\(\s*\?(?:\s*,\s*\?)+\s*\)`)
	slowValues  = regexp.MustCompile(`(?i)(VALUES\s*\(\.\.\.\))(?:\s*,\s*\(\.\.\.\))+`)
	slowSpace   = regexp.MustCompile(`\s+`)
	slowSchema  = regexp.MustCompile(`Schema:\s*(\S+)`)
	slowMetrics = regexp.MustCompile(`Query_time:\s*([\d.]+).*?Rows_examined:\s*(\d+)`)
)

// normalizeSQL keeps a statement's shape and drops its values.
func normalizeSQL(q string) string {
	q = slowQuoted.ReplaceAllString(q, "?")
	// The log cuts long statements: a value may have no end. Nothing after it
	// can be told from data.
	if i := strings.IndexAny(q, `'"`); i >= 0 {
		q = q[:i] + "?…"
	}
	q = slowNumber.ReplaceAllString(q, "?")
	q = slowSpace.ReplaceAllString(strings.TrimSpace(q), " ")
	q = slowList.ReplaceAllString(q, "(...)")
	q = slowValues.ReplaceAllString(q, "$1, ...")
	q = strings.TrimSuffix(q, ";")
	if r := []rune(q); len(r) > 600 {
		q = string(r[:600]) + "…"
	}
	return q
}

// slowLog reads the end of the slow query log for one database.
func slowLog(path, db string) []DoctorSlow {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	const tail = 8 << 20
	if st, err := f.Stat(); err == nil && st.Size() > tail {
		_, _ = f.Seek(st.Size()-tail, io.SeekStart)
	}
	return parseSlowLog(f, db)
}

// systemQuery: the server's own catalogues (a panel or a tool measuring the
// databases), not this database's work, whatever database was selected.
var systemQuery = regexp.MustCompile("(?i)\\b(?:information_schema|performance_schema|sys)\\s*\\.|\\bFROM\\s+`?(?:information_schema|performance_schema)\\b")

func parseSlowLog(r io.Reader, db string) []DoctorSlow {
	type entry struct {
		time     float64
		examined int64
		sql      strings.Builder
		db       string
	}
	agg := map[string]*DoctorSlow{}
	var cur *entry
	last := "" // MySQL writes "use db;" only when the database changes
	flush := func() {
		if cur == nil {
			return
		}
		if cur.db == db && cur.sql.Len() > 0 && !systemQuery.MatchString(cur.sql.String()) {
			text := normalizeSQL(cur.sql.String())
			s := agg[text]
			if s == nil {
				if len(agg) >= 500 {
					cur = nil
					return
				}
				s = &DoctorSlow{Text: text, Dump: strings.HasPrefix(text, "SELECT /*!? SQL_NO_CACHE */ * FROM")}
				agg[text] = s
			}
			s.Count++
			s.Total += cur.time
			s.Max = max(s.Max, cur.time)
			s.Examined += cur.examined
		}
		cur = nil
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	schema := ""
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "# Time:") || strings.HasPrefix(line, "# User@Host:"):
			flush()
			schema = ""
		case strings.HasPrefix(line, "#"):
			if m := slowSchema.FindStringSubmatch(line); m != nil {
				schema = m[1]
			}
			if m := slowMetrics.FindStringSubmatch(line); m != nil {
				flush()
				cur = &entry{db: last}
				if schema != "" {
					cur.db = schema
				}
				cur.time, _ = strconv.ParseFloat(m[1], 64)
				cur.examined, _ = strconv.ParseInt(m[2], 10, 64)
			}
		case cur == nil:
		case strings.HasPrefix(line, "use ") && strings.HasSuffix(line, ";") && cur.sql.Len() == 0:
			last = strings.Trim(strings.TrimSuffix(strings.TrimPrefix(line, "use "), ";"), "`")
			cur.db = last
		case strings.HasPrefix(line, "SET timestamp=") && cur.sql.Len() == 0:
		default:
			if cur.sql.Len() < 64<<10 {
				cur.sql.WriteString(line)
				cur.sql.WriteByte('\n')
			}
		}
	}
	flush()
	out := make([]DoctorSlow, 0, len(agg))
	for _, s := range agg {
		s.Examined /= int64(s.Count)
		s.Total = float64(int64(s.Total*1000)) / 1000
		out = append(out, *s)
	}
	// Backups (mysqldump) read whole tables on purpose: after the rest.
	slices.SortFunc(out, func(a, b DoctorSlow) int {
		switch {
		case a.Dump != b.Dump:
			if b.Dump {
				return -1
			}
			return 1
		case a.Total > b.Total:
			return -1
		case a.Total < b.Total:
			return 1
		}
		return strings.Compare(a.Text, b.Text)
	})
	var keep []DoctorSlow
	dumps := 0
	for _, s := range out {
		if s.Dump {
			if dumps++; dumps > 3 {
				continue
			}
		}
		if len(keep) < 15 {
			keep = append(keep, s)
		}
	}
	return keep
}

// ---------------------------------------------------------------- changes

type DoctorTuneParams struct {
	Engine  string `json:"engine"`
	Name    string `json:"name"`
	Action  string `json:"action"` // history slowlog buffer restart
	Value   int64  `json:"value,omitempty"`
	Restart bool   `json:"restart,omitempty"`
}

const doctorConf = "zzz-sova-doctor.cnf"

// setMyConf keeps the panel's own options in a file read after the others,
// so they also hold after a restart.
func setMyConf(set map[string]string) error {
	path := filepath.Join(mysqlConfDir(), doctorConf)
	keys, vals := []string{}, map[string]string{}
	if b, err := os.ReadFile(path); err == nil {
		for line := range strings.Lines(string(b)) {
			k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
			if k = strings.TrimSpace(k); ok && k != "" && !strings.HasPrefix(k, "#") {
				keys = append(keys, k)
				vals[k] = strings.TrimSpace(v)
			}
		}
	}
	for k, v := range set {
		if _, ok := vals[k]; !ok {
			keys = append(keys, k)
		}
		vals[k] = v
	}
	var b bytes.Buffer
	b.WriteString("# Managed by SOVA: DB Doctor settings, changed from the panel.\n[mysqld]\n")
	for _, k := range keys {
		fmt.Fprintf(&b, "%s = %s\n", k, vals[k])
	}
	_, err := writeIfChanged(path, b.Bytes(), 0o644)
	return err
}

func handleDBDoctorTune(ctx context.Context, raw json.RawMessage) (any, error) {
	var p DoctorTuneParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if !ValidEngine(p.Engine) || !ValidDBName(p.Name) {
		return nil, errors.New("invalid database")
	}
	configMu.Lock()
	defer configMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 6*time.Minute)
	defer cancel()
	if p.Engine == "pgsql" {
		return nil, pgTune(ctx, p)
	}
	return nil, myTune(ctx, p)
}

func myTune(ctx context.Context, p DoctorTuneParams) error {
	server, err := doctorServer(ctx, DoctorParams{Engine: "mysql", Name: p.Name}, mysqlRaw, pgExec)
	if err != nil {
		return err
	}
	switch p.Action {
	case "history":
		if !server.History {
			// Read only at start: written now, running after a restart.
			if err := setMyConf(map[string]string{"performance_schema": "ON", "performance-schema-consumer-statements-digest": "ON"}); err != nil {
				return err
			}
			if p.Restart {
				return restartMySQL(ctx)
			}
			return nil
		}
		if _, err := mysqlExec(ctx, "UPDATE performance_schema.setup_consumers SET ENABLED='YES' WHERE NAME IN ('events_statements_current','statements_digest');"); err != nil {
			return err
		}
		return setMyConf(map[string]string{"performance-schema-consumer-statements-digest": "ON"})
	case "slowlog":
		long := server.LongQuery
		if !server.SlowLog || long <= 0 || long > 2 {
			long = 1
		}
		q := fmt.Sprintf("SET GLOBAL slow_query_log=ON; SET GLOBAL long_query_time=%g;", long)
		if !server.fileLog {
			q += " SET GLOBAL log_output='FILE';"
		}
		if _, err := mysqlExec(ctx, q); err != nil {
			return err
		}
		set := map[string]string{"slow_query_log": "ON", "long_query_time": strconv.FormatFloat(long, 'g', -1, 64)}
		if !server.fileLog {
			set["log_output"] = "FILE"
		}
		return setMyConf(set)
	case "buffer":
		limit := server.RAM * 3 / 4
		if p.Value < 128<<20 || limit > 0 && p.Value > limit {
			return errors.New("buffer size out of range")
		}
		// innodb_buffer_pool_size changes on a running server in chunks.
		value := (p.Value + 128<<20 - 1) / (128 << 20) * (128 << 20)
		if _, err := mysqlExec(ctx, fmt.Sprintf("SET GLOBAL innodb_buffer_pool_size=%d;", value)); err != nil {
			return err
		}
		if unit := bufferUnit(ctx, mysqlRaw); unit > 0 {
			value = (value + unit - 1) / unit * unit
		}
		return setMyConf(map[string]string{"innodb_buffer_pool_size": strconv.FormatInt(value>>20, 10) + "M"})
	case "restart":
		return restartMySQL(ctx)
	}
	return errors.New("unknown action")
}

func pgTune(ctx context.Context, p DoctorTuneParams) error {
	server, err := doctorServer(ctx, DoctorParams{Engine: "pgsql", Name: p.Name}, mysqlRaw, pgExec)
	if err != nil {
		return err
	}
	restart := func() error {
		if out, err := run(ctx, 5*time.Minute, "systemctl", "restart", "postgresql"); err != nil {
			return fmt.Errorf("postgresql: %s", strings.TrimSpace(string(out)))
		}
		return nil
	}
	switch p.Action {
	case "history":
		if !server.History {
			q := `SET search_path=pg_catalog;
SELECT CASE WHEN current_setting('shared_preload_libraries') = '' THEN 'pg_stat_statements'
 ELSE current_setting('shared_preload_libraries') || ',pg_stat_statements' END AS libs \gset
ALTER SYSTEM SET shared_preload_libraries = :'libs';
`
			if _, err := pgExec(ctx, q); err != nil {
				return err
			}
			if !p.Restart {
				return nil
			}
			if err := restart(); err != nil {
				return err
			}
		}
		_, err := pgExec(ctx, "\\c \""+p.Name+"\"\nCREATE EXTENSION IF NOT EXISTS pg_stat_statements WITH SCHEMA public;\n")
		return err
	case "slowlog":
		_, err := pgExec(ctx, "ALTER SYSTEM SET log_min_duration_statement = '1s';\nSELECT pg_reload_conf();\n")
		return err
	case "restart":
		return restart()
	}
	return errors.New("unknown action")
}
