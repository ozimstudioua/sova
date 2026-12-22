package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestDoctorInput(t *testing.T) {
	for _, raw := range []string{`{"name":"mysql","engine":"mysql"}`, `{"name":"shop;drop","engine":"mysql"}`, `{"name":"shop","engine":"sqlite"}`, `{"name":"shop","engine":"pgsql","sql":"SELECT 1"}`} {
		if _, err := handleDBDoctor(t.Context(), json.RawMessage(raw)); err == nil || strings.Contains(err.Error(), "unavailable") {
			t.Fatal(raw, err)
		}
	}
}
func TestDoctorSample(t *testing.T) {
	for _, engine := range []string{"pgsql", "mysql"} {
		for _, admin := range []bool{true, false} {
			loads := 0
			exec := func(_ context.Context, q string) (string, error) {
				if !strings.Contains(q, "shop") && !strings.Contains(q, "'version'") || strings.Contains(q, "SELECT *") {
					t.Fatal(q)
				}
				switch {
				case strings.Contains(q, "'summary'"):
					return "{\"kind\":\"summary\",\"history\":1}\n{\"kind\":\"table\",\"name\":\"\\\"abc\"}\n", nil
				case strings.Contains(q, "'statement'"):
					return "", errors.New("no history")
				case strings.Contains(q, "'version'"):
					return `{"version":"8.0","pfs":0,"buffer":134217728,"long":-0.001}`, nil
				default:
					loads++
					return "{\"name\":\"shop\",\"active\":4}\n", nil
				}
			}
			sample, err := doctorSample(t.Context(), DoctorParams{engine, "shop", admin}, exec, exec)
			if err != nil || len(sample.Rows) != 2 || sample.History || (sample.Load["shop"] == 4) != admin || (loads == 1) != admin || sample.Server == nil || sample.Server.Buffer != 128<<20 {
				t.Fatal(sample, loads, err)
			}
		}
	}
}

func TestSlowLog(t *testing.T) {
	const mysql = `/usr/sbin/mysqld, Version: 8.0.46 (Ubuntu). started with:
Time                 Id Command    Argument
# Time: 2026-12-21T10:00:00.000000Z
# User@Host: game[game] @ localhost []  Id:    12
# Query_time: 0.500000  Lock_time: 0.000001 Rows_sent: 1  Rows_examined: 1000
use acore_characters;
SET timestamp=1766311200;
SELECT * FROM characters WHERE account = 15 AND name = 'Secret';
# Time: 2026-12-21T10:00:01.000000Z
# User@Host: game[game] @ localhost []  Id:    12
# Query_time: 1.500000  Lock_time: 0.000001 Rows_sent: 1  Rows_examined: 3000
SET timestamp=1766311201;
SELECT * FROM characters WHERE account = 99 AND name = 'Other';
# Time: 2026-12-21T10:00:02.000000Z
# User@Host: web[web] @ localhost []  Id:    13
# Query_time: 9.000000  Lock_time: 0.000001 Rows_sent: 1  Rows_examined: 1
use site_db;
SET timestamp=1766311202;
UPDATE users SET password = "hash" WHERE id IN (1, 2, 3);
`
	dump := "# Time: y\n# User@Host: panel[panel]\n# Query_time: 2.0 Lock_time: 0 Rows_sent: 9 Rows_examined: 9\nuse acore_characters;\nSET timestamp=1;\nSELECT table_schema, SUM(data_length) FROM information_schema.tables GROUP BY table_schema;\n" +
		"# Time: x\n# User@Host: dump[dump]\n# Query_time: 30.0 Lock_time: 0 Rows_sent: 9 Rows_examined: 9\nuse acore_characters;\nSET timestamp=1;\nSELECT /*!40001 SQL_NO_CACHE */ * FROM `characters`;\n"
	got := parseSlowLog(strings.NewReader(mysql+dump), "acore_characters")
	if len(got) != 2 || !got[1].Dump || got[0].Dump {
		t.Fatalf("%+v", got)
	}
	got = got[:1]
	if len(got) != 1 || got[0].Text != "SELECT * FROM characters WHERE account = ? AND name = ?" || got[0].Count != 2 || got[0].Total != 2 || got[0].Max != 1.5 || got[0].Examined != 2000 {
		t.Fatalf("%+v", got)
	}
	const mariadb = `# Time: 261221 10:00:00
# User@Host: web[web] @ localhost []
# Thread_id: 5  Schema: site_db  QC_hit: No
# Query_time: 2.000000  Lock_time: 0.000000  Rows_sent: 0  Rows_examined: 50
# Rows_affected: 3  Bytes_sent: 52
SET timestamp=1766311200;
INSERT INTO log VALUES (1,'a'),(2,'b');
`
	got = parseSlowLog(strings.NewReader(mariadb), "site_db")
	if len(got) != 1 || got[0].Text != "INSERT INTO log VALUES (...), ..." {
		t.Fatalf("%+v", got)
	}
	if got := normalizeSQL("SELECT 'it''s', 0x1F, 3.14 FROM t WHERE a IN (1,2, 3)"); got != "SELECT ?, ?, ? FROM t WHERE a IN (...)" {
		t.Fatal(got)
	}
	for in, want := range map[string]int64{"2G": 2 << 30, "128M": 128 << 20, "134217728": 134217728, "": 0, "x": 0} {
		if mySize(in) != want {
			t.Fatal(in, mySize(in))
		}
	}
}

func TestDoctorBufferRounding(t *testing.T) {
	const m = 1 << 20
	// 8 instances of 128M chunks: MySQL runs 3G when told 2304M.
	if bufferPending(2304*m, 3072*m, 1024*m) {
		t.Fatal("rounded value reported as pending")
	}
	if !bufferPending(2048*m, 3072*m, 1024*m) || !bufferPending(2304*m, 3072*m, 0) {
		t.Fatal("real difference not reported")
	}
}
