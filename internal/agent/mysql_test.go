package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLostDBServers(t *testing.T) {
	for name, c := range map[string]struct {
		sim  string
		want []string
	}{
		"mariadb over mysql": {`Remv default-mysql-client [1.1.0build1]
Remv mysql-server-8.0 [8.0.46-0ubuntu0.24.04.6] [mysql-server:amd64 ]
Inst mariadb-server (1:10.11.14-0ubuntu0.24.04.1 Ubuntu:24.04/noble-updates [amd64]) [mysql-server:amd64 ]
Remv mysql-server [8.0.46-0ubuntu0.24.04.6] []`, []string{"MySQL"}},
		"mysql over mariadb": {"Remv mariadb-server [1:10.11]\nInst mysql-server-8.0 (8.0.46 x [amd64])", []string{"MariaDB"}},
		"with architecture":  {"Remv mysql-server-8.0:amd64 [8.0.46]", []string{"MySQL"}},
		"oracle's packages":  {"Remv mysql-community-server [8.4.6]", []string{"MySQL"}},
		"postgresql":         {"Remv postgresql-16 [16.1]", []string{"PostgreSQL"}},
		"renamed on upgrade": {"Remv mariadb-server-10.6 [1:10.6]\nInst mariadb-server (1:10.11 x [amd64])", nil},
		"plain upgrade":      {"Inst mysql-server-8.0 [8.0.45] (8.0.46 x [amd64])", nil},
		"mail swap":          {"Remv exim4 [4.97]\nInst postfix (3.8 x [amd64])", nil},
		"clients only":       {"Remv mysql-client-8.0 [8.0.46]\nRemv postgresql-common [257]", nil},
	} {
		if got := lostDBServers(c.sim); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", name, got, c.want)
		}
	}
}

// aptRun must not reach the real run when the simulation loses a server.
func TestAptRunKeepsServer(t *testing.T) {
	// aptEnv sets the PATH of the child only; the program is looked up here.
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	script := "#!/bin/sh\necho \"$@\" >>" + log + "\ncase \"$*\" in\n*broken*) [ \"$1\" = -s ] && exit 100;;\n*mariadb-server*) echo 'Remv mysql-server-8.0 [8.0]';;\nesac\nexit 0\n"
	if err := os.WriteFile(dir+"/apt-get", []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	calls := func() []string {
		b, _ := os.ReadFile(log)
		_ = os.Remove(log)
		return strings.Split(strings.TrimSpace(string(b)), "\n")
	}
	err := aptGet(context.Background(), "install", "mariadb-server")
	if err == nil || !strings.Contains(err.Error(), "MySQL") {
		t.Fatalf("must refuse: %v", err)
	}
	if c := calls(); len(c) != 1 || !strings.HasPrefix(c[0], "-s ") {
		t.Fatalf("only the simulation may run: %q", c)
	}
	if err := aptGet(context.Background(), "install", "curl"); err != nil {
		t.Fatal(err)
	}
	if c := calls(); len(c) != 2 || strings.HasPrefix(c[1], "-s ") {
		t.Fatalf("simulation, then the real run: %q", c)
	}
	if err := aptGet(context.Background(), "install", "broken"); err != nil {
		t.Fatal(err)
	}
	if c := calls(); len(c) != 2 || !strings.HasPrefix(c[1], "--no-remove ") {
		t.Fatalf("without a simulation nothing may be removed: %q", c)
	}
}

func TestIdentifiedBy(t *testing.T) {
	native := DBAuth{Plugin: "mysql_native_password", Hash: "*6BB4837EB74329105EE4568DDA7DC67ED2CA2AD9"}
	sha := DBAuth{Plugin: "caching_sha2_password", Hash: "0x24412430303524" + strings.Repeat("AB", 60)}
	if s, err := identifiedBy(flavorMySQL, native); err != nil || s != "IDENTIFIED WITH mysql_native_password AS '"+native.Hash+"'" {
		t.Error(s, err)
	}
	if s, err := identifiedBy(flavorMariaDB, native); err != nil || s != "IDENTIFIED VIA mysql_native_password USING '"+native.Hash+"'" {
		t.Error(s, err)
	}
	if _, err := identifiedBy(flavorMySQL, sha); err != nil {
		t.Error(err)
	}
	if _, err := identifiedBy(flavorMariaDB, sha); err == nil {
		t.Error("MariaDB has no caching_sha2_password logins")
	}
	for _, a := range []DBAuth{{Plugin: "ed25519", Hash: "abc"}, {Plugin: "caching_sha2_password", Hash: "0x24' OR 1"}, {}} {
		if _, err := identifiedBy(flavorMySQL, a); err == nil {
			t.Errorf("%+v must be refused", a)
		}
	}
}

// TestLiveMySQL runs the database handlers against a throwaway MySQL:
// SOVA_TEST_MYSQL_CNF is a client option file for its superuser. Never point
// it at a server with data.
func TestLiveMySQL(t *testing.T) {
	cnf := os.Getenv("SOVA_TEST_MYSQL_CNF")
	if cnf == "" {
		t.Skip("SOVA_TEST_MYSQL_CNF not set")
	}
	old := mysqlLoginFiles
	mysqlLoginFiles = []string{cnf}
	defer func() { mysqlLoginFiles = old }()
	if !isMySQL() {
		t.Skip("no MySQL here")
	}
	ctx := context.Background()
	if !slices.Contains(mysqlLoginArgs(ctx), "--defaults-file="+cnf) {
		t.Fatal("signed in to another server: refusing to go on")
	}
	call := func(h func(context.Context, json.RawMessage) (any, error), p any) any {
		t.Helper()
		res, err := h(ctx, mustJSON(p))
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	query := func(q string) string {
		t.Helper()
		out, err := mysqlExec(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out)
	}
	defer func() {
		_, _ = mysqlExec(ctx, "DROP DATABASE IF EXISTS t_shop; DROP DATABASE IF EXISTS t_copy; DROP USER IF EXISTS t_shop@localhost, t_copy@localhost, t_old@localhost;")
	}()

	st := call(handleDBStatus, nil).(DBStatus)
	if !st.MySQL.Installed || st.MySQL.Flavor != "mysql" || st.MySQL.Version == "" {
		t.Fatalf("status %+v", st.MySQL)
	}
	if _, err := handleDBInstall(ctx, mustJSON(DBInstallParams{Engine: "mysql"})); err == nil {
		t.Fatal("installing MariaDB over MySQL must be refused")
	}

	call(handleDBCreate, DBCreateParams{Engine: "mysql", Name: "t_shop", User: "t_shop", Password: `Abc'"\;--12`})
	if _, err := handleDBCreate(ctx, mustJSON(DBCreateParams{Engine: "mysql", Name: "t_shop2", User: "t_shop", Password: "Abcdefgh123"})); err == nil {
		t.Fatal("an existing user must be noticed")
	}
	if g := query("SHOW GRANTS FOR t_shop@localhost;"); !strings.Contains(g, `t\\_shop`) && !strings.Contains(g, `t\_shop`) {
		t.Errorf("grant is not exact: %s", g)
	}
	call(handleDBUserPassword, DBParams{Engine: "mysql", User: "t_shop", Password: "Another-pass-1"})

	query("USE t_shop; CREATE TABLE a (id INT PRIMARY KEY, v TEXT, b BLOB); INSERT INTO a VALUES (1, 'https://old.example/ їжак \\\\! x', 0x00FF0D0A);" +
		"\nDELIMITER //\nCREATE TRIGGER a_bi BEFORE INSERT ON a FOR EACH ROW BEGIN SET NEW.v = CONCAT(NEW.v, '+'); END//\nCREATE PROCEDURE p1() BEGIN SELECT 1; SELECT 2; END//\nDELIMITER ;\n")

	// A copy with the same password, whatever its type.
	if err := stageDatabase(ctx, StageDB{From: "t_shop", To: "t_copy", FromUser: "t_shop", ToUser: "t_copy"}); err != nil {
		t.Fatal(err)
	}
	h := "SELECT HEX(authentication_string), plugin FROM mysql.user WHERE User = '"
	if a, b := query(h+"t_shop';"), query(h+"t_copy';"); a != b || a == "" {
		t.Errorf("password not copied: %s / %s", a, b)
	}
	if err := copyDatabase(ctx, "t_shop", "t_copy", newURLRewriter("old.example", "new.example", true, true)); err != nil {
		t.Fatal(err)
	}
	if v := query("SELECT v, HEX(b) FROM t_copy.a;"); !strings.Contains(v, "new.example") || !strings.HasSuffix(v, "00FF0D0A") {
		t.Errorf("copied row: %q", v)
	}

	// Dump, change, load back.
	var dump bytes.Buffer
	d := mysqlDumper(ctx, "t_shop", "--events")
	d.Stdout = &dump
	if err := d.Run(); err != nil {
		t.Fatal(err)
	}
	query("DROP TABLE t_shop.a; DROP PROCEDURE t_shop.p1;")
	load, safe := mysqlLoader(ctx, "t_shop")
	load.Stdin = &dump
	if out, err := load.CombinedOutput(); err != nil || !safe {
		t.Fatalf("load: %v %s", err, out)
	}
	if v := query("INSERT INTO t_shop.a (id, v) VALUES (2, 'x'); SELECT v FROM t_shop.a WHERE id = 2; CALL t_shop.p1();"); v != "x+\n1\n2" {
		t.Errorf("trigger and procedure after a restore: %q", v)
	}

	// A hostile dump runs nothing on the server.
	mark := filepath.Join(t.TempDir(), "mark")
	for _, evil := range []string{`\! touch ` + mark, "system touch " + mark, `\T ` + mark, "tee " + mark, `\. /etc/passwd`,
		"SELECT 1;\n\\! touch " + mark + "\nSELECT 2;", "DELIMITER //\nSELECT 1//\n\\! touch " + mark + "\n//"} {
		load, _ := mysqlLoader(ctx, "t_shop")
		load.Stdin = strings.NewReader(evil + "\n")
		out, _ := load.CombinedOutput()
		if _, err := os.Stat(mark); err == nil {
			t.Errorf("%q ran", evil)
			_ = os.Remove(mark)
		}
		if strings.Contains(string(out), "root:") {
			t.Errorf("%q read a file", evil)
		}
	}

	query("CREATE USER t_old@localhost IDENTIFIED WITH mysql_native_password BY 'Old-password-1';")
	if a, err := mysqlUserAuth(ctx, "t_old"); err != nil || !validDBAuth("mysql", a) {
		t.Errorf("native hash: %+v %v", a, err)
	} else {
		call(handleDBUserDrop, DBParams{Engine: "mysql", User: "t_old"})
		call(handleDBCreate, DBCreateParams{Engine: "mysql", Name: "t_shop", User: "t_old", AddUser: true, Hash: &a})
	}
	if s := call(handleDBSizes, DBSizesParams{Engine: "mysql"}).(map[string]int64); s["t_shop"] == 0 {
		t.Errorf("sizes %v", s)
	}
	call(handleDBRevoke, DBParams{Engine: "mysql", Name: "t_shop", User: "t_old"})
	call(handleDBRevoke, DBParams{Engine: "mysql", Name: "t_shop", User: "t_old"})
	query("SET GLOBAL partial_revokes = ON;")
	defer func() { _, _ = mysqlExec(ctx, "SET GLOBAL partial_revokes = OFF;") }()
	call(handleDBCreate, DBCreateParams{Engine: "mysql", Name: "t_shop", User: "t_old", AddUser: true, Existing: true})
	if g := query("SHOW GRANTS FOR t_old@localhost;"); strings.Contains(g, `\`) {
		t.Errorf("partial_revokes: the name must be literal: %s", g)
	}
	call(handleDBDrop, DBDropParams{Engine: "mysql", Name: "t_shop", Users: []string{"t_shop"}, Revoke: []string{"t_old"}})
	if query("SELECT COUNT(*) FROM mysql.user WHERE User IN ('t_shop');") != "0" {
		t.Error("user left behind")
	}
}
