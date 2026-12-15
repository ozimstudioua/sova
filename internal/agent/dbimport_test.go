package agent

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testToken = "1-2-0123456789abcdef01234567"

// An upload arrives in pieces and goes on after a break.
func TestDBImportUpload(t *testing.T) {
	old := ImportRoot
	ImportRoot = filepath.Join(t.TempDir(), "imports")
	defer func() { ImportRoot = old }()
	begin := func(token string, size int64) error {
		_, err := handleDBImportBegin(t.Context(), mustJSON(DBImportChunkParams{Token: token, Size: size}))
		return err
	}
	send := func(off, n int64, body string) error {
		return importChunk(mustJSON(DBImportChunkParams{Token: testToken, Size: 10, Offset: off, Length: n}), strings.NewReader(body))
	}
	if send(0, 5, "01234") == nil {
		t.Fatal("a piece of an unknown upload")
	}
	for _, bad := range []string{"", "../x", "1-2-x", testToken + "/.."} {
		if begin(bad, 1) == nil {
			t.Errorf("token %q", bad)
		}
	}
	if err := begin(testToken, 1<<60); !errors.Is(err, errNoRoom) {
		t.Fatal(err)
	}
	if err := begin(testToken, 10); err != nil {
		t.Fatal(err)
	}
	if send(5, 5, "56789") == nil {
		t.Error("a gap was accepted")
	}
	if err := send(0, 5, "012"); !errors.Is(err, errShortUpload) {
		t.Error(err)
	}
	st, _ := handleDBImportStatus(t.Context(), mustJSON(DBImportStatusParams{Token: testToken}))
	if st.(DBImportState).Received != 3 {
		t.Errorf("%+v", st)
	}
	for _, err := range []error{send(3, 7, "3456789"), send(5, 5, "56789")} { // the last again
		if err != nil {
			t.Fatal(err)
		}
	}
	if b, _ := os.ReadFile(importUpload(testToken)); string(b) != "0123456789" {
		t.Errorf("%q", b)
	}
	if send(8, 5, "xxxxx") == nil || send(-1, 5, "xxxxx") == nil || send(0, 0, "") == nil {
		t.Error("a piece outside the file")
	}
	// A new upload for the same database takes the old one's place, one for
	// another does not; what has to be undone stays.
	other := "3-2-0123456789abcdef01234567"
	if err := begin(other, 10); err != nil {
		t.Fatal(err)
	}
	if err := begin("1-2-aaaaaaaaaaaaaaaaaaaaaaaa", 10); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(importDir(testToken)); err == nil {
		t.Error("the old upload stayed")
	}
	if err := os.WriteFile(importPending(other), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	dropImport(other)
	if _, err := os.Stat(importDir(other)); err != nil {
		t.Error("an unfinished import was swept away")
	}
}

func TestDBImportInspect(t *testing.T) {
	old := ImportRoot
	ImportRoot = filepath.Join(t.TempDir(), "imports")
	defer func() { ImportRoot = old }()
	if err := os.MkdirAll(importDir(testToken), 0o700); err != nil {
		t.Fatal(err)
	}
	gz := func(s string) string {
		var b bytes.Buffer
		w := gzip.NewWriter(&b)
		_, _ = io.WriteString(w, s)
		w.Close()
		return b.String()
	}
	zipped := func(names ...string) string {
		var b bytes.Buffer
		w := zip.NewWriter(&b)
		for _, n := range names {
			f, _ := w.Create(n)
			_, _ = io.WriteString(f, "SELECT 1;")
		}
		w.Close()
		return b.String()
	}
	long := strings.Repeat("SELECT 1; ", 5000)
	for _, c := range []struct {
		engine, body string
		max          int64
		want         error
	}{
		{"mysql", "SELECT 1;", 0, nil},
		{"mysql", gz("SELECT 1;"), 0, nil},
		{"mysql", zipped("a.sql"), 0, nil},
		{"mysql", zipped("a/", "__MACOSX/a.sql", "a/a.sql"), 0, nil},
		{"mysql", zipped("a.sql", "b.sql"), 0, errManyFiles},
		{"mysql", gz(long)[:60], 0, errBadArchive},
		{"mysql", gz(long), 1000, errOverPlan},
		{"mysql", "\xfd7zXZ\x00", 0, errPacking},
		{"mysql", "PGDMP\x01", 0, errPgForMy},
		{"pgsql", "-- MySQL dump 10.13\n", 0, errMyForPg},
		{"mysql", gz(strings.Repeat("\x00", 257) + "ustar" + strings.Repeat("\x00", 300)), 0, errFileArchive},
	} {
		if err := os.WriteFile(importUpload(testToken), []byte(c.body), 0o600); err != nil {
			t.Fatal(err)
		}
		j := &importJob{p: DBImportParams{Engine: c.engine, Name: "a", Token: testToken, Size: int64(len(c.body)), MaxBytes: c.max}}
		src, err := j.inspect(t.Context())
		if dbFreeUnknown := errors.Is(err, errNoRoom); dbFreeUnknown {
			t.Skip("no room where databases would be")
		}
		if !errors.Is(err, c.want) {
			t.Errorf("%.20q: %v, want %v", c.body, err, c.want)
		}
		if err == nil {
			r, err := src.open(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if b, _ := io.ReadAll(r); string(b) != "SELECT 1;" || src.size != 9 {
				t.Errorf("%.20q: %q, %d", c.body, b, src.size)
			}
			r.Close()
		}
	}
	for _, e := range []error{errNoRoom, errManyDBs, errUTF16Dump} {
		if ImportErrorCode("x: "+e.Error()) == "" {
			t.Error("no code for", e)
		}
	}
}

func TestClientError(t *testing.T) {
	b := &tailBuffer{max: 4 << 10}
	_, _ = b.Write([]byte("--------------\nINSERT ERROR x" + strings.Repeat("ї", 1<<20)))
	_, _ = b.Write([]byte("\n--------------\n\nERROR 1050 (42S01) at line 2: Table 'a' already exists\n"))
	if got := clientError(b.String()); got != "ERROR 1050 (42S01) at line 2: Table 'a' already exists" {
		t.Errorf("%q", got)
	}
	if got := clientError("psql:<stdin>:3: ERROR:  x\nLINE 1: y\n"); got != "psql:<stdin>:3: ERROR:  x\nLINE 1: y" {
		t.Errorf("%q", got)
	}
}

// With real servers, as root: SOVA_TEST_DBIMPORT=1 on a test machine only.
func TestDBImportLive(t *testing.T) {
	if os.Getenv("SOVA_TEST_DBIMPORT") == "" || os.Getuid() != 0 {
		t.Skip("set SOVA_TEST_DBIMPORT=1 and run as root on a test server")
	}
	ctx := context.Background()
	old := ImportRoot
	ImportRoot = filepath.Join(t.TempDir(), "imports")
	defer func() { ImportRoot = old }()
	runs := 0
	load := func(engine, name, body string, empty bool) error {
		t.Helper()
		_ = os.MkdirAll(importDir(testToken), 0o700)
		if err := os.WriteFile(importUpload(testToken), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		runs++
		_, err := handleDBImport(ctx, mustJSON(DBImportParams{Engine: engine, Name: name, Users: []string{name, name + "2"}, Token: testToken,
			Run: fmt.Sprintf("%012x", runs), Size: int64(len(body)), Empty: empty}))
		return err
	}
	must := func(_ any, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	fresh := func(engine, name string) {
		t.Helper()
		_, _ = handleDBDrop(ctx, mustJSON(DBDropParams{Engine: engine, Name: name, Users: []string{name, name + "2"}}))
		must(handleDBCreate(ctx, mustJSON(DBCreateParams{Engine: engine, Name: name, User: name, Password: "Abcdefgh-123"})))
		must(handleDBCreate(ctx, mustJSON(DBCreateParams{Engine: engine, Name: name, User: name + "2", Password: "Abcdefgh-123", AddUser: true, Owner: name})))
	}
	for _, e := range []string{"mysql", "pgsql"} {
		defer func() {
			_, _ = handleDBDrop(ctx, mustJSON(DBDropParams{Engine: e, Name: "t_imp", Users: []string{"t_imp", "t_imp2"}}))
		}()
	}

	// What was exported can be imported, under a user without other rights.
	export := func(engine string) string {
		t.Helper()
		var b bytes.Buffer
		if err := streamDBExport(ctx, mustJSON(DBExportParams{Engine: engine, Name: "t_imp"}), nil, &b); err != nil {
			t.Fatal(err)
		}
		if line, _ := b.ReadString('\n'); !strings.Contains(line, `"ok":true`) {
			t.Fatal(line)
		}
		dump, err := io.ReadAll(&FrameReader{R: &b})
		if err != nil {
			t.Fatal(err)
		}
		return string(dump)
	}

	t.Run("mysql", func(t *testing.T) {
		q := func(sql string) string {
			t.Helper()
			out, err := mysqlExec(ctx, sql)
			if err != nil {
				t.Fatal(err)
			}
			return strings.TrimSpace(out)
		}
		clean := func() {
			t.Helper()
			if n := q("SELECT COUNT(*) FROM mysql.user WHERE User LIKE 'sova\\_imp%';"); n != "0" {
				t.Errorf("%s accounts left", n)
			}
			if v := q("SELECT @@GLOBAL.max_allowed_packet;"); v == "1073741824" {
				t.Error("max_allowed_packet left raised")
			}
			if _, err := os.Stat(importPending(testToken)); err == nil {
				t.Error("the record to undo is left")
			}
		}
		fresh("mysql", "t_imp")
		// As another hosting's MySQL 8 writes it.
		foreign := "-- MySQL dump 10.13\n/*!40101 SET NAMES utf8mb4 */;\nSET @MYSQLDUMP_TEMP_LOG_BIN = @@SESSION.SQL_LOG_BIN;\nSET @@SESSION.SQL_LOG_BIN= 0;\nSET @@GLOBAL.GTID_PURGED=/*!80000 '+'*/ 'x:1-5';\n" +
			"CREATE DATABASE /*!32312 IF NOT EXISTS*/ `client_old` /*!40100 DEFAULT CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci */ /*!80016 DEFAULT ENCRYPTION='N' */;\nUSE `client_old`;\n" +
			"DROP TABLE IF EXISTS `a`;\nCREATE TABLE `a` (`id` int NOT NULL AUTO_INCREMENT, `v` varchar(100) COLLATE utf8mb4_0900_ai_ci, `b` blob, PRIMARY KEY (`id`)) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;\n" +
			"LOCK TABLES `a` WRITE;\nINSERT INTO `a` VALUES (1,'їжак; USE mysql; \\'q\\'',0x00FF),(2,'DEFINER=`x`@`y`',NULL);\nUNLOCK TABLES;\n" +
			"DELIMITER ;;\n/*!50003 CREATE*/ /*!50017 DEFINER=`client`@`%`*/ /*!50003 TRIGGER `a_bi` BEFORE INSERT ON `a` FOR EACH ROW BEGIN SET NEW.v = CONCAT(NEW.v, '+'); END */;;\n" +
			"CREATE DEFINER=`client`@`%` PROCEDURE `p`() BEGIN SELECT COUNT(*) FROM a; END ;;\nDELIMITER ;\n" +
			"/*!50001 CREATE ALGORITHM=UNDEFINED */\n/*!50013 DEFINER=`client`@`%` SQL SECURITY DEFINER */\n/*!50001 VIEW `w` AS select `a`.`v` AS `v` from `a` where (`a`.`id` = 1) */;\n"
		if err := load("mysql", "t_imp", foreign, false); err != nil {
			t.Fatal(err)
		}
		clean()
		if v := q("SELECT v, HEX(b) FROM t_imp.a WHERE id = 1; SELECT v FROM t_imp.w;"); v != "їжак; USE mysql; 'q'\t00FF\nїжак; USE mysql; 'q'" {
			t.Errorf("%q", v)
		}
		if v := q("SELECT DEFINER FROM information_schema.VIEWS WHERE TABLE_SCHEMA='t_imp'; SELECT DEFINER FROM information_schema.TRIGGERS WHERE TRIGGER_SCHEMA='t_imp'; SELECT DEFINER FROM information_schema.ROUTINES WHERE ROUTINE_SCHEMA='t_imp';"); v != "t_imp@localhost\nt_imp@localhost\nt_imp@localhost" {
			t.Errorf("definers %q", v)
		}
		if v := q("INSERT INTO t_imp.a (v) VALUES ('n'); SELECT v FROM t_imp.a WHERE id=3; CALL t_imp.p();"); v != "n+\n3" {
			t.Errorf("trigger and procedure: %q", v)
		}

		sum := q("CHECKSUM TABLE t_imp.a;")
		if err := load("mysql", "t_imp", export("mysql"), true); err != nil {
			t.Fatal(err)
		}
		if v := q("CHECKSUM TABLE t_imp.a; SELECT v FROM t_imp.w; CALL t_imp.p();"); v != sum+"\nїжак; USE mysql; 'q'\n3" {
			t.Errorf("exported and imported: %q", v)
		}

		// A failure, however late, leaves everything as it was.
		before := q("CHECKSUM TABLE t_imp.a;")
		asBefore := func(what string) {
			t.Helper()
			clean()
			if v := q("CHECKSUM TABLE t_imp.a;"); v != before {
				t.Errorf("%s: the table changed: %s, was %s", what, v, before)
			}
			if v := q("SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA='t_imp'; SELECT DEFINER FROM information_schema.TRIGGERS WHERE TRIGGER_SCHEMA='t_imp';"); v != "2\nt_imp@localhost" {
				t.Errorf("%s: %q", what, v)
			}
		}
		for _, empty := range []bool{false, true} {
			err := load("mysql", "t_imp", "DROP TABLE IF EXISTS a; CREATE TABLE z (i INT); INSERT INTO z VALUES (1); SELECT nonsense FROM nowhere;", empty)
			if err == nil || !strings.Contains(err.Error(), "nowhere") {
				t.Errorf("%v", err)
			}
			asBefore("a bad statement")
		}
		if err := load("mysql", "t_imp", "DROP TABLE a;\nINSERT INTO z VALUES ('", false); !errors.Is(err, errCutDump) && (err == nil || !strings.Contains(err.Error(), "cut")) {
			t.Error(err)
		}
		asBefore("a cut dump")
		if err := load("mysql", "t_imp", "CREATE TABLE a (i INT);", false); ImportErrorCode(fmt.Sprint(err)) != "exists" {
			t.Error(err)
		}

		// What a hostile dump may try.
		mark := filepath.Join("/tmp", "sova-import-mark")
		q("DROP DATABASE IF EXISTS t_other; CREATE DATABASE t_other; CREATE TABLE t_other.s (i INT);")
		defer q("DROP DATABASE t_other;")
		for _, evil := range []string{
			"\\! touch " + mark, "system touch " + mark, "SELECT 1;\n\\! touch " + mark + "\n", "\\. /etc/passwd", "source /etc/passwd", "tee " + mark,
			"DELIMITER //\n\\! touch " + mark + "\n//",
			"INSERT INTO t_other.s VALUES (1);", "DROP TABLE t_other.s;", "SELECT * FROM mysql.user;",
			"CREATE USER evil@localhost;", "GRANT ALL ON *.* TO t_imp@localhost;", "SET PASSWORD FOR root@localhost = PASSWORD('x');",
			"SELECT 1 INTO OUTFILE '" + mark + "';", "SELECT LOAD_FILE('/etc/passwd') IS NULL OR evil;",
			"CREATE TABLE l (x TEXT); LOAD DATA LOCAL INFILE '/etc/passwd' INTO TABLE l;", "LOAD DATA INFILE '/etc/passwd' INTO TABLE a;",
			"CREATE /*x*/ DEFINER/**/=/**/root@localhost PROCEDURE e() SELECT 1;",
			"CREATE a b c d e f g h DEFINER=root@localhost PROCEDURE e() SELECT 1;",
			"SET @s = 'CREATE DEFINER=root@localhost PROCEDURE e() DELETE FROM mysql.user'; PREPARE s FROM @s; EXECUTE s;",
		} {
			if err := load("mysql", "t_imp", evil+"\n", false); err == nil {
				t.Errorf("%q was accepted", evil)
			}
			if _, err := os.Stat(mark); err == nil {
				t.Errorf("%q left a file", evil)
				_ = os.Remove(mark)
			}
			asBefore(evil)
		}
		if v := q("SELECT COUNT(*) FROM t_other.s;"); v != "0" {
			t.Error("another database was changed")
		}

		// A row over the server's usual packet, and clearing first.
		big := "CREATE TABLE big (b LONGTEXT); INSERT INTO big VALUES ('" + strings.Repeat("x", 40<<20) + "');"
		if err := load("mysql", "t_imp", big, true); err != nil {
			t.Fatal(err)
		}
		clean()
		if v := q("SELECT LENGTH(b) FROM t_imp.big; SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA='t_imp'; SELECT COUNT(*) FROM mysql.db WHERE Db LIKE 't%imp' AND User LIKE 't_imp%';"); v != "41943040\n1\n2" {
			t.Errorf("%q", v)
		}

		// The agent dies half way: the next start undoes it, then imports.
		q("DROP TABLE t_imp.big; CREATE TABLE t_imp.keep (i INT); INSERT INTO t_imp.keep VALUES (7);")
		_ = os.MkdirAll(importDir(testToken), 0o700)
		dying, die := context.WithCancel(ctx)
		slow := "DROP TABLE keep; CREATE TABLE half (i INT); SELECT SLEEP(20); CREATE TABLE done (i INT);"
		must(nil, os.WriteFile(importUpload(testToken), []byte(slow), 0o600))
		p := mustJSON(DBImportParams{Engine: "mysql", Name: "t_imp", Users: []string{"t_imp"}, Token: testToken, Run: "aaaaaaaaaaaa", Size: int64(len(slow))})
		go func() { time.Sleep(4 * time.Second); die() }()
		if _, err := handleDBImport(dying, p); !errors.Is(err, ErrStopping) {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		must(nil, lowerMySQLLimits(ctx)) // as the agent's start does
		packet := q("SELECT @@GLOBAL.max_allowed_packet;")
		if packet == "1073741824" {
			t.Error("max_allowed_packet left raised by a dead agent")
		}
		if v := q("SHOW TABLES IN t_imp;"); v != "half" {
			t.Errorf("the half-way state is %q", v)
		}
		imports.jobs = map[string]*importJob{} // a new process
		slow = "INSERT INTO keep VALUES (8); CREATE TABLE done (i INT);"
		must(nil, os.WriteFile(importUpload(testToken), []byte(slow), 0o600))
		var pp DBImportParams
		_ = json.Unmarshal(p, &pp)
		pp.Size = int64(len(slow))
		must(handleDBImport(ctx, mustJSON(pp)))
		if v := q("SHOW TABLES IN t_imp; SELECT SUM(i) FROM t_imp.keep;"); v != "done\nkeep\n15" {
			t.Errorf("after the restart: %q", v)
		}
		clean()

		// Cancelled, with someone asking meanwhile.
		slow = "DROP TABLE keep; SELECT SLEEP(20);"
		_ = os.MkdirAll(importDir(testToken), 0o700)
		must(nil, os.WriteFile(importUpload(testToken), []byte(slow), 0o600))
		pp.Size, pp.Run = int64(len(slow)), "bbbbbbbbbbbb"
		go func() {
			time.Sleep(3 * time.Second)
			st, _ := handleDBImportStatus(ctx, mustJSON(DBImportStatusParams{Token: testToken}))
			if st.(DBImportState).Phase != "load" {
				t.Errorf("%+v", st)
			}
			_, _ = handleDBImportCancel(ctx, mustJSON(DBImportStatusParams{Token: testToken}))
		}()
		start := time.Now()
		if _, err := handleDBImport(ctx, mustJSON(pp)); !errors.Is(err, errImportCancel) || time.Since(start) > 15*time.Second {
			t.Errorf("cancel: %v after %v", err, time.Since(start))
		}
		if v := q("SELECT SUM(i) FROM t_imp.keep;"); v != "15" {
			t.Errorf("after a cancel: %q", v)
		}
		clean()
	})

	t.Run("pgsql", func(t *testing.T) {
		q := func(sql string) string {
			t.Helper()
			out, err := pgExecIn(ctx, "t_imp", sql)
			if err != nil {
				t.Fatal(err)
			}
			return strings.TrimSpace(out)
		}
		clean := func() {
			t.Helper()
			if n := q("SELECT COUNT(*) FROM pg_roles WHERE rolname LIKE 'sova_imp%';"); n != "0" {
				t.Errorf("%s roles left", n)
			}
		}
		fresh("pgsql", "t_imp")
		foreign := "--\n-- PostgreSQL database dump\n--\n\\restrict abc\nSET transaction_timeout = 0;\nSELECT pg_catalog.set_config('search_path', '', false);\n" +
			"CREATE EXTENSION IF NOT EXISTS pgcrypto WITH SCHEMA public;\nCOMMENT ON EXTENSION pgcrypto IS 'x';\n" +
			"CREATE FUNCTION public.f() RETURNS integer LANGUAGE plpgsql AS $$\nBEGIN\n  RETURN 5;\nEND $$;\nALTER FUNCTION public.f() OWNER TO olduser;\n" +
			"CREATE TABLE public.a (id integer NOT NULL, v text);\nALTER TABLE public.a OWNER TO olduser;\nCOPY public.a (id, v) FROM stdin;\n1\tїжак; \\\\! x\n2\t\\N\n\\.\nGRANT ALL ON TABLE public.a TO olduser;\n\\unrestrict abc\n"
		if err := load("pgsql", "t_imp", foreign, false); err != nil {
			t.Fatal(err)
		}
		clean()
		if v := q("SELECT v FROM a WHERE id = 1; SELECT f(); SELECT tableowner FROM pg_tables WHERE tablename='a'; SELECT has_table_privilege('t_imp2','a','INSERT');"); v != "їжак; \\! x\n5\nt_imp\nt" {
			t.Errorf("%q", v)
		}
		if err := load("pgsql", "t_imp", export("pgsql"), true); err != nil {
			t.Fatal(err)
		}
		if v := q("SELECT COUNT(*), MAX(v) FROM a; SELECT f();"); v != "2|їжак; \\! x\n5" {
			t.Errorf("exported and imported: %q", v)
		}
		// Nobody reads on: the dump ends with the download.
		if err := load("pgsql", "t_imp", "DROP TABLE IF EXISTS big; CREATE TABLE big AS SELECT g, md5(g::text) v FROM generate_series(1, 400000) g;", false); err != nil {
			t.Fatal(err)
		}
		r, w := io.Pipe()
		done := make(chan error, 1)
		go func() {
			done <- streamDBExport(ctx, mustJSON(DBExportParams{Engine: "pgsql", Name: "t_imp"}), nil, w)
		}()
		_, _ = io.CopyN(io.Discard, r, 300<<10)
		r.Close()
		select {
		case err := <-done:
			if err == nil {
				t.Error("no error")
			}
		case <-time.After(8 * time.Second):
			t.Fatal("the export hangs")
		}
		if out, _ := exec.Command("pgrep", "-x", "pg_dump").Output(); len(out) > 0 {
			t.Errorf("pg_dump is still there: %s", out)
		}
		for _, bad := range []string{
			"DELETE FROM a; SELECT nonsense;", "DELETE FROM a;\n\\! touch /tmp/sova-import-mark\n", "DELETE FROM a;\n\\copy a from /etc/passwd\n", "DELETE FROM a;\n\\i /etc/passwd\n", "DELETE FROM a; \\! id\n",
			"DELETE FROM a;\nCOPY a (v) FROM PROGRAM 'id';", "DELETE FROM a;\nCOPY a (v) FROM '/etc/passwd';", "DELETE FROM a;\nRESET ROLE; CREATE ROLE evil;", "DELETE FROM a;\nSET ROLE postgres;", "DELETE FROM a;\nCOPY a (id) FROM stdin;\n5\n",
			"DELETE FROM a;\nALTER ROLE t_imp SUPERUSER;",
		} {
			for _, empty := range []bool{false, true} {
				if empty {
					bad = strings.Replace(bad, "DELETE FROM a", "SELECT 1", 1)
				}
				if err := load("pgsql", "t_imp", bad, empty); err == nil {
					t.Errorf("%q was accepted", bad)
				}
				if v := q("SELECT COUNT(*) FROM a;"); v != "2" {
					t.Fatalf("%q changed the table: %s", bad, v)
				}
				clean()
			}
		}
		if _, err := os.Stat("/tmp/sova-import-mark"); err == nil {
			t.Error("a program ran")
		}
		// pg_dump's own format, into a cleared database; the other user keeps its rights.
		cmd := exec.Command("runuser", "-u", "postgres", "--", "pg_dump", "-Fc", "t_imp")
		cmd.Dir = "/"
		custom, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		q("CREATE TABLE public.gone (i int); CREATE SCHEMA extra AUTHORIZATION t_imp;")
		if err := load("pgsql", "t_imp", string(custom[:len(custom)/2]), true); err == nil {
			t.Error("half of an archive was accepted")
		}
		if v := q("SELECT COUNT(*) FROM gone;"); v != "0" {
			t.Error(v)
		}
		if err := load("pgsql", "t_imp", string(custom), true); err != nil {
			t.Fatal(err)
		}
		clean()
		if v := q("SELECT COUNT(*) FROM a; SELECT to_regclass('gone') IS NULL; SELECT COUNT(*) FROM pg_namespace WHERE nspname='extra'; SELECT has_table_privilege('t_imp2','a','INSERT'), has_schema_privilege('t_imp2','public','USAGE'); SELECT tableowner FROM pg_tables WHERE tablename='a';"); v != "2\nt\n0\nt|t\nt_imp" {
			t.Errorf("%q", v)
		}
	})
}
