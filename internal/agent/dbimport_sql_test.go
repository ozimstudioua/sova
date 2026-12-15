package agent

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

func myFiltered(t *testing.T, in string) string {
	t.Helper()
	var a, b bytes.Buffer
	if err := filterMySQL(strings.NewReader(in), &a, false, true); err != nil {
		t.Fatalf("%q: %v", in, err)
	}
	// The same however the bytes arrive.
	if err := filterMySQL(iotest.OneByteReader(strings.NewReader(in)), &b, false, true); err != nil || a.String() != b.String() {
		t.Fatalf("byte by byte: %v\n%q\n%q", err, a.String(), b.String())
	}
	return strings.TrimSuffix(a.String(), "\nCOMMIT;\n")
}

func TestFilterMySQL(t *testing.T) {
	for _, c := range [][2]string{
		{"SELECT 1;", "SELECT 1;"},
		{"SELECT 1", "SELECT 1\n;"},
		{"\xEF\xBB\xBFSELECT 1;", "SELECT 1;"},
		{"/*M!999999\\- enable the sandbox mode */ \nSELECT 1;", " \nSELECT 1;"},
		{"CREATE DATABASE /*!32312 IF NOT EXISTS*/ `old` /*!40100 DEFAULT CHARACTER SET utf8mb4 */;\nUSE `old`;\nSELECT 1;", "\n\nSELECT 1;"},
		{"/*!40000 DROP DATABASE IF EXISTS `old`*/;\nuse old\nSELECT 1;", "\n\nSELECT 1;"},
		{"SET @@GLOBAL.GTID_PURGED=/*!80000 '+'*/ 'a-b:1-5,\nc-d:1';\nSELECT 1;", "\n\nSELECT 1;"},
		{"SET @@SESSION.SQL_LOG_BIN= 0;\nSET NAMES utf8mb4;", "\nSET NAMES utf8mb4;"},
		{"/*!50003 CREATE*/ /*!50017 DEFINER=`ro``ot`@`%`*/ /*!50003 TRIGGER a */;", "/*!50003 CREATE*/ /*!50017 */ /*!50003 TRIGGER a */;"},
		{"CREATE ALGORITHM=UNDEFINED DEFINER='x'@'localhost' SQL SECURITY DEFINER VIEW v AS SELECT 1;", "CREATE ALGORITHM=UNDEFINED SQL SECURITY DEFINER VIEW v AS SELECT 1;"},
		{"CREATE DEFINER=root@10.0.0.% FUNCTION f() RETURNS INT RETURN 1;", "CREATE FUNCTION f() RETURNS INT RETURN 1;"},
		{"CREATE TABLE a (x TEXT COLLATE utf8mb4_0900_ai_ci, y TEXT COLLATE utf8mb4_0900_bin) COLLATE=utf8mb4_uca1400_ai_ci;", "CREATE TABLE a (x TEXT COLLATE utf8mb4_unicode_ci, y TEXT COLLATE utf8mb4_bin) COLLATE=utf8mb4_uca1400_ai_ci;"},
		// Data is never touched.
		{`INSERT INTO a VALUES ('it\'s; USE x; utf8mb4_0900_ai_ci', "CREATE DEFINER=a@b ''", 'q''', '\\');`, `INSERT INTO a VALUES ('it\'s; USE x; utf8mb4_0900_ai_ci', "CREATE DEFINER=a@b ''", 'q''', '\\');`},
		{"INSERT INTO a VALUES ('\nUSE x;\nCREATE DATABASE y;\n');", "INSERT INTO a VALUES ('\nUSE x;\nCREATE DATABASE y;\n');"},
		{"-- don't\n# it's\n/* isn't */ SELECT 1;", "-- don't\n# it's\n/* isn't */ SELECT 1;"},
		{"SELECT 5--1;", "SELECT 5--1;"},
		// A body between other delimiters is one statement.
		{"DELIMITER ;;\nCREATE DEFINER=`a`@`b` PROCEDURE p() BEGIN UPDATE t SET x=1 WHERE definer='z'; SELECT 2; END;;\nDELIMITER ;\nSELECT 3;", "DELIMITER ;;\nCREATE PROCEDURE p() BEGIN UPDATE t SET x=1 WHERE definer='z'; SELECT 2; END;;\nDELIMITER ;\nSELECT 3;"},
		{"DELIMITER $$\nCREATE PROCEDURE p() BEGIN SELECT 1; END$$\nDELIMITER ;\n", "DELIMITER $$\nCREATE PROCEDURE p() BEGIN SELECT 1; END$$\nDELIMITER ;\n"},
	} {
		if got := myFiltered(t, c[0]); got != c[1] {
			t.Errorf("%q\n got %q\nwant %q", c[0], got, c[1])
		}
	}
	for in, want := range map[string]error{
		"USE a;\nSELECT 1;\nUSE b;\nSELECT 1;": errManyDBs,
		"INSERT INTO a VALUES ('abc":           errCutDump,
		"\xFF\xFES\x00":                        errUTF16Dump,
		"-- nothing\n":                         errNotSQLDump,
	} {
		if err := filterMySQL(strings.NewReader(in), &bytes.Buffer{}, true, true); !errors.Is(err, want) {
			t.Errorf("%q: %v", in, err)
		}
	}
	// Longer than the window, and a broken source is never a success.
	big := "INSERT INTO a VALUES ('" + strings.Repeat("x;'' ", 600_000) + "'," + strings.Repeat("a", 3<<20) + ");"
	if got := myFiltered(t, big); got != big {
		t.Error("a long statement changed")
	}
	if err := filterMySQL(iotest.TimeoutReader(iotest.OneByteReader(strings.NewReader("SELECT 1;"))), &bytes.Buffer{}, true, true); err == nil {
		t.Error("a broken source passed")
	}
}

func TestFilterPg(t *testing.T) {
	in := `--
-- don't
\restrict AbC
SET transaction_timeout = 0;
SET client_encoding = 'UTF8';
ALTER TABLE public.a OWNER TO olduser;
GRANT ALL ON TABLE public.a TO olduser;
CREATE SCHEMA public;
CREATE FUNCTION public.f() RETURNS void LANGUAGE plpgsql AS $_$
BEGIN
GRANT ALL ON a TO b;
END $_$;
COPY public.a (id, v) FROM stdin;
1	GRANT x;
GRANT ALL ON TABLE a TO b;
\\restrict x
\N
\.
INSERT INTO a VALUES ('
GRANT x;
');
\unrestrict AbC
`
	want := `--
-- don't


SET client_encoding = 'UTF8';



CREATE FUNCTION public.f() RETURNS void LANGUAGE plpgsql AS $_$
BEGIN
GRANT ALL ON a TO b;
END $_$;
COPY public.a (id, v) FROM stdin;
1	GRANT x;
GRANT ALL ON TABLE a TO b;
\\restrict x
\N
\.
INSERT INTO a VALUES ('
GRANT x;
');

`
	var out bytes.Buffer
	if err := filterPg(strings.NewReader(in), &out); err != nil || out.String() != want {
		t.Errorf("%v\n%s", err, out.String())
	}
	for in, want := range map[string]error{
		"SELECT 1;\n\\connect other\n": errManyDBs,
		"COPY a (x) FROM stdin;\n1\n":  errCutDump,
		"-- nothing\n":                 errNotSQLDump,
	} {
		if err := filterPg(strings.NewReader(in), &bytes.Buffer{}); !errors.Is(err, want) {
			t.Errorf("%q: %v", in, err)
		}
	}
	long := "COPY a (x) FROM stdin;\n" + strings.Repeat("y", 3<<20) + "\n\\.\n"
	out.Reset()
	if err := filterPg(strings.NewReader(long), &out); err != nil || out.String() != long {
		t.Error("a long row changed", err)
	}
}

func BenchmarkFilterMySQL(b *testing.B) {
	row := "INSERT INTO `a` VALUES " + strings.Repeat("(1,'some text with it\\'s quotes',3.5,NULL),", 20000) + "(1,'x',1,1);\n"
	b.SetBytes(int64(len(row)))
	for b.Loop() {
		_ = filterMySQL(strings.NewReader(row), io.Discard, true, true)
	}
}
