package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Databases: MariaDB (or the MySQL a server already had, see mysql.go) and
// PostgreSQL from the distribution. The agent talks
// to them through their own clients as the superuser (unix socket / peer
// authentication), with SQL on stdin so passwords never appear in argv.

var (
	dbNameRe     = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)
	reservedDBs  = map[string]bool{"mysql": true, "information_schema": true, "performance_schema": true, "sys": true, "test": true, "postgres": true, "template0": true, "template1": true, "phpmyadmin": true}
	reservedUser = map[string]bool{"root": true, "mysql": true, "mariadb.sys": true, "debian-sys-maint": true, "postgres": true, "phpmyadmin": true, "pma": true}
)

func ValidDBName(n string) bool { return dbNameRe.MatchString(n) && !reservedDBs[n] }
func ValidDBUser(n string) bool { return dbNameRe.MatchString(n) && len(n) <= 32 && !reservedUser[n] }
func ValidEngine(e string) bool { return e == "mysql" || e == "pgsql" }
func ValidDBPassword(p string) bool {
	if len(p) < 10 || len(p) > 128 {
		return false
	}
	for _, c := range p {
		if c < 0x21 || c > 0x7e {
			return false
		}
	}
	return true
}

// SQL literals. Names are validated by regex before they get here.
func myLit(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}
func pgLit(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// myGrantName escapes a database name for a database-level GRANT, where
// MariaDB reads _ and % as wildcards: `a_b` would also grant `axb`, and a
// name like m____ would grant the mysql schema.
func myGrantName(name string) string {
	return strings.NewReplacer(`_`, `\_`, `%`, `\%`).Replace(name)
}

// fixMySQLGrants turns grants the panel made with an unescaped name into
// exact ones. Only rows naming an existing database exactly are changed, with
// their privileges as they are.
func fixMySQLGrants(ctx context.Context, log *slog.Logger) {
	// The panel never made such grants on MySQL, and those of others there
	// are not its to change.
	if mysqlFlavor() != flavorMariaDB {
		return
	}
	out, err := mysqlExec(ctx, "SELECT User, Host, Db FROM mysql.db;\nSELECT '--';\nSELECT SCHEMA_NAME FROM information_schema.SCHEMATA;\n")
	if err != nil {
		return
	}
	rows, schemas, _ := strings.Cut(out, "--\n")
	exists := map[string]bool{}
	for _, l := range strings.Split(schemas, "\n") {
		if l != "" {
			exists[l] = true
		}
	}
	var sql strings.Builder
	for _, l := range strings.Split(rows, "\n") {
		f := strings.Split(l, "\t")
		if len(f) != 3 {
			continue
		}
		db := f[2]
		if !exists[db] || strings.Contains(db, `\\`) || !strings.ContainsAny(db, "_%") {
			continue
		}
		fmt.Fprintf(&sql, "UPDATE mysql.db SET Db = %s WHERE User = %s AND Host = %s AND Db = %s;\n",
			myLit(myGrantName(db)), myLit(f[0]), myLit(f[1]), myLit(db))
	}
	if sql.Len() == 0 {
		return
	}
	sql.WriteString("FLUSH PRIVILEGES;\n")
	if _, err := mysqlExec(ctx, sql.String()); err != nil {
		log.Warn("database grants", "err", err)
		return
	}
	log.Info("database grants made exact")
}

func mysqlExec(ctx context.Context, sql string) (string, error) {
	return mysqlRun(ctx, sql, "--batch", "--skip-column-names")
}

// mysqlRaw answers without the escapes of --batch.
func mysqlRaw(ctx context.Context, sql string) (string, error) {
	return mysqlRun(ctx, sql, "--batch", "--skip-column-names", "--raw")
}

func mysqlRun(ctx context.Context, sql string, args ...string) (string, error) {
	cmd := mysqlClient(ctx, args...)
	cmd.Stdin = strings.NewReader(sql)
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%s: %s", mysqlTitle(), strings.TrimSpace(stderr.String()))
	}
	return out.String(), nil
}

func mysqlTitle() string {
	if isMySQL() {
		return "MySQL"
	}
	return "MariaDB"
}

func pgExec(ctx context.Context, sql string) (string, error) {
	cmd := exec.CommandContext(ctx, "runuser", "-u", "postgres", "--", "psql", "-X", "-q", "-A", "-t", "-v", "ON_ERROR_STOP=1", "-d", "postgres")
	cmd.Dir = "/"
	cmd.Stdin = strings.NewReader(sql)
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("PostgreSQL: %s", strings.TrimSpace(stderr.String()))
	}
	return out.String(), nil
}

// ---------------------------------------------------------------- status

type DBEngineStatus struct {
	Installed bool   `json:"installed"`
	Active    bool   `json:"active"`
	Version   string `json:"version"`
	// Flavor of the "mysql" engine: mariadb, or mysql when the server had
	// Oracle's MySQL before the panel.
	Flavor string `json:"flavor,omitempty"`
}

type DBStatus struct {
	MySQL      DBEngineStatus `json:"mysql"`
	PgSQL      DBEngineStatus `json:"pgsql"`
	PhpMyAdmin bool           `json:"phpmyadmin"`
}

func unitActive(ctx context.Context, unit string) bool {
	_, err := run(ctx, 10*time.Second, "systemctl", "is-active", "--quiet", unit)
	return err == nil
}

func handleDBStatus(ctx context.Context, _ json.RawMessage) (any, error) {
	var st DBStatus
	if fl := mysqlFlavor(); fl != "" {
		unit, bin := "mariadb", mariadbdPath
		if fl == flavorMySQL {
			unit, bin = "mysql", mysqldPath
		}
		st.MySQL.Installed, st.MySQL.Flavor = true, fl
		st.MySQL.Active = unitActive(ctx, unit)
		if out, err := run(ctx, 10*time.Second, bin, "--version"); err == nil {
			if m := regexp.MustCompile(`Ver ([0-9.]+)`).FindStringSubmatch(string(out)); m != nil {
				st.MySQL.Version = m[1]
			}
		}
	}
	if _, err := exec.LookPath("pg_lsclusters"); err == nil {
		st.PgSQL.Installed = true
		st.PgSQL.Active = unitActive(ctx, "postgresql")
		if out, err := run(ctx, 10*time.Second, "pg_lsclusters", "-h"); err == nil {
			if f := strings.Fields(string(out)); len(f) > 0 {
				st.PgSQL.Version = f[0]
			}
		}
	}
	_, err := os.Stat(pmaNginx)
	st.PhpMyAdmin = err == nil
	return st, nil
}

// ---------------------------------------------------------------- install

type DBInstallParams struct {
	Engine string `json:"engine"`
}

func handleDBInstall(ctx context.Context, params json.RawMessage) (any, error) {
	var p DBInstallParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	switch p.Engine {
	case "mysql":
		if isMySQL() {
			return nil, errKeepMySQL
		}
		if err := installQuietly(ctx, []string{"mariadb-server", "mariadb-client"}); err != nil {
			return nil, err
		}
		for _, args := range [][]string{{"enable", "--quiet", "mariadb"}, {"start", "mariadb"}} {
			if out, err := run(ctx, 2*time.Minute, "systemctl", args...); err != nil {
				return nil, fmt.Errorf("systemctl %s: %s", args[0], strings.TrimSpace(string(out)))
			}
		}
		// What mysql_secure_installation does; root keeps unix_socket login only.
		if _, err := mysqlExec(ctx, "DELETE FROM mysql.global_priv WHERE User='';\nDROP DATABASE IF EXISTS test;\nDELETE FROM mysql.db WHERE Db='test' OR Db='test\\_%';\nFLUSH PRIVILEGES;\n"); err != nil {
			return nil, err
		}
		return map[string]any{"steps": []string{"MariaDB installed and running"}}, nil
	case "pgsql":
		if err := installQuietly(ctx, []string{"postgresql"}); err != nil {
			return nil, err
		}
		for _, args := range [][]string{{"enable", "--quiet", "postgresql"}, {"start", "postgresql"}} {
			if out, err := run(ctx, 2*time.Minute, "systemctl", args...); err != nil {
				return nil, fmt.Errorf("systemctl %s: %s", args[0], strings.TrimSpace(string(out)))
			}
		}
		return map[string]any{"steps": []string{"PostgreSQL installed and running"}}, nil
	}
	return nil, errors.New("unknown database engine")
}

// ---------------------------------------------------------------- databases and users

type DBParams struct {
	Engine   string `json:"engine"`
	Name     string `json:"name"`     // database
	User     string `json:"user"`     // database user
	Password string `json:"password"` // set or changed when not empty
}

func (p *DBParams) check(needDB, needUser bool) error {
	if !ValidEngine(p.Engine) {
		return errors.New("unknown database engine")
	}
	if needDB && !ValidDBName(p.Name) {
		return errors.New("invalid database name")
	}
	if needUser && !ValidDBUser(p.User) {
		return errors.New("invalid user name")
	}
	if p.Password != "" && !ValidDBPassword(p.Password) {
		return errors.New("the password must be 10…128 visible characters")
	}
	return nil
}

var (
	ErrDBExists     = errors.New("database already exists")
	ErrDBUserExists = errors.New("database user already exists")
)

func dbExists(ctx context.Context, engine, name string) (bool, error) {
	var out string
	var err error
	if engine == "mysql" {
		out, err = mysqlExec(ctx, fmt.Sprintf("SELECT 1 FROM information_schema.schemata WHERE schema_name = '%s';\n", name))
	} else {
		out, err = pgExec(ctx, fmt.Sprintf("SELECT 1 FROM pg_database WHERE datname = '%s';\n", name))
	}
	return strings.TrimSpace(out) != "", err
}

func dbUserExists(ctx context.Context, engine, name string) (bool, error) {
	var out string
	var err error
	if engine == "mysql" {
		table := "mysql.global_priv"
		if isMySQL() {
			table = "mysql.user"
		}
		out, err = mysqlExec(ctx, fmt.Sprintf("SELECT 1 FROM %s WHERE User = '%s';\n", table, name))
	} else {
		out, err = pgExec(ctx, fmt.Sprintf("SELECT 1 FROM pg_roles WHERE rolname = '%s';\n", name))
	}
	return strings.TrimSpace(out) != "", err
}

// DBExistsResult: whether the engine has a database and a user of the names.
type DBExistsResult struct {
	Database bool `json:"database"`
	User     bool `json:"user"`
}

func handleDBExists(ctx context.Context, params json.RawMessage) (any, error) {
	var p DBParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if !ValidEngine(p.Engine) || !ValidDBName(p.Name) || !ValidDBUser(p.User) {
		return nil, errors.New("invalid database or user")
	}
	var res DBExistsResult
	var err error
	if res.Database, err = dbExists(ctx, p.Engine, p.Name); err != nil {
		return nil, err
	}
	if res.User, err = dbUserExists(ctx, p.Engine, p.User); err != nil {
		return nil, err
	}
	return res, nil
}

// DBCreateParams: create a new database (Owner empty) or add a user to an
// existing one (Owner = the PostgreSQL role that owns it). Neither the
// database nor the user may exist yet: the panel never takes over accounts
// it did not make.
type DBCreateParams struct {
	Engine   string `json:"engine"`
	Name     string `json:"name"`
	User     string `json:"user"`
	Password string `json:"password"`
	AddUser  bool   `json:"add_user"`
	Owner    string `json:"owner"`
	// Hash: the user's existing password hash instead of Password (moving servers).
	Hash *DBAuth `json:"hash,omitempty"`
	// Existing: the user is already here (it has another database): it
	// only gets this one too, its password stays.
	Existing bool `json:"existing,omitempty"`
}

func handleDBCreate(ctx context.Context, params json.RawMessage) (any, error) {
	var p DBCreateParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	chk := DBParams{Engine: p.Engine, Name: p.Name, User: p.User, Password: p.Password}
	if err := chk.check(true, true); err != nil {
		return nil, err
	}
	switch {
	case p.Existing:
		if p.Password != "" || p.Hash != nil {
			return nil, errors.New("an existing user keeps its password")
		}
	case p.Hash != nil:
		if p.Password != "" || !validDBAuth(p.Engine, *p.Hash) {
			return nil, errors.New("invalid password hash")
		}
	case p.Password == "":
		return nil, errors.New("empty password")
	}
	if p.Owner != "" && !ValidDBUser(p.Owner) {
		return nil, errors.New("invalid owner")
	}
	dbHere, err := dbExists(ctx, p.Engine, p.Name)
	if err != nil {
		return nil, err
	}
	if !p.AddUser && dbHere {
		return nil, ErrDBExists
	}
	if p.AddUser && !dbHere {
		return nil, errors.New("database does not exist")
	}
	if ex, err := dbUserExists(ctx, p.Engine, p.User); err != nil {
		return nil, err
	} else if ex != p.Existing {
		if ex {
			return nil, ErrDBUserExists
		}
		return nil, errors.New("the database user does not exist")
	}

	if p.Engine == "mysql" {
		u := fmt.Sprintf("'%s'@'localhost'", p.User)
		sql := fmt.Sprintf("CREATE USER %s IDENTIFIED BY %s;\n", u, myLit(p.Password))
		switch {
		case p.Existing:
			sql = ""
		case p.Hash != nil:
			by, err := identifiedBy(mysqlFlavor(), *p.Hash)
			if err != nil {
				return nil, err
			}
			sql = fmt.Sprintf("CREATE USER %s %s;\n", u, by)
		}
		if !p.AddUser {
			sql += fmt.Sprintf("CREATE DATABASE `%s` CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;\n", p.Name)
		}
		gn, err := grantName(ctx, p.Name)
		if err != nil {
			return nil, err
		}
		sql += fmt.Sprintf("GRANT ALL PRIVILEGES ON `%s`.* TO %s;\n", gn, u)
		_, err = mysqlExec(ctx, sql)
		return nil, err
	}

	var sql strings.Builder
	pass := p.Password
	if p.Hash != nil {
		pass = p.Hash.Hash // PostgreSQL stores a SCRAM or md5 string as it is
	}
	if !p.Existing {
		fmt.Fprintf(&sql, "CREATE ROLE \"%s\" LOGIN PASSWORD %s;\n", p.User, pgLit(pass))
	}
	if !p.AddUser && p.Existing {
		// A role with other databases does not own this one.
		fmt.Fprintf(&sql, "CREATE DATABASE \"%s\" ENCODING 'UTF8' TEMPLATE template0;\n", p.Name)
		fmt.Fprintf(&sql, "REVOKE ALL ON DATABASE \"%s\" FROM PUBLIC;\n", p.Name)
		fmt.Fprintf(&sql, "GRANT ALL PRIVILEGES ON DATABASE \"%s\" TO \"%s\";\n", p.Name, p.User)
		fmt.Fprintf(&sql, "\\c \"%s\"\nALTER SCHEMA public OWNER TO \"%s\";\nREVOKE ALL ON SCHEMA public FROM PUBLIC;\n", p.Name, p.User)
	} else if !p.AddUser {
		fmt.Fprintf(&sql, "CREATE DATABASE \"%s\" OWNER \"%s\" ENCODING 'UTF8' TEMPLATE template0;\n", p.Name, p.User)
		fmt.Fprintf(&sql, "REVOKE ALL ON DATABASE \"%s\" FROM PUBLIC;\n", p.Name)
		fmt.Fprintf(&sql, "GRANT ALL PRIVILEGES ON DATABASE \"%s\" TO \"%s\";\n", p.Name, p.User)
		fmt.Fprintf(&sql, "\\c \"%s\"\nALTER SCHEMA public OWNER TO \"%s\";\nREVOKE ALL ON SCHEMA public FROM PUBLIC;\n", p.Name, p.User)
	} else {
		fmt.Fprintf(&sql, "GRANT ALL PRIVILEGES ON DATABASE \"%s\" TO \"%s\";\n", p.Name, p.User)
		fmt.Fprintf(&sql, "\\c \"%s\"\n", p.Name)
		sql.WriteString(pgUserGrants(p.Owner, p.User))
	}
	// CREATE DATABASE cannot run in a transaction; psql runs statements one by one.
	_, err = pgExec(ctx, sql.String())
	return nil, err
}

// pgUserGrants gives a further user what is in the public schema of the
// current database, and what owner (may be empty) will make there. The owner
// gets the same of what the user makes: it is the owner's database.
func pgUserGrants(owner, user string) string {
	s := fmt.Sprintf("GRANT ALL ON SCHEMA public TO \"%[1]s\";\nGRANT ALL ON ALL TABLES IN SCHEMA public TO \"%[1]s\";\nGRANT ALL ON ALL SEQUENCES IN SCHEMA public TO \"%[1]s\";\nGRANT ALL ON ALL FUNCTIONS IN SCHEMA public TO \"%[1]s\";\n", user)
	if owner != "" {
		s += fmt.Sprintf("ALTER DEFAULT PRIVILEGES FOR ROLE \"%[1]s\" IN SCHEMA public GRANT ALL ON TABLES TO \"%[2]s\";\nALTER DEFAULT PRIVILEGES FOR ROLE \"%[1]s\" IN SCHEMA public GRANT ALL ON SEQUENCES TO \"%[2]s\";\n", owner, user)
	}
	if owner != "" && owner != user {
		s += pgOwnerGrants(owner) + fmt.Sprintf("ALTER DEFAULT PRIVILEGES FOR ROLE \"%[2]s\" IN SCHEMA public GRANT ALL ON TABLES TO \"%[1]s\";\nALTER DEFAULT PRIVILEGES FOR ROLE \"%[2]s\" IN SCHEMA public GRANT ALL ON SEQUENCES TO \"%[1]s\";\nALTER DEFAULT PRIVILEGES FOR ROLE \"%[2]s\" IN SCHEMA public GRANT ALL ON FUNCTIONS TO \"%[1]s\";\n", owner, user)
	}
	return s
}

// pgOwnerGrants gives the owner what others have made in the public schema.
func pgOwnerGrants(owner string) string {
	return fmt.Sprintf("GRANT ALL ON ALL TABLES IN SCHEMA public TO \"%[1]s\";\nGRANT ALL ON ALL SEQUENCES IN SCHEMA public TO \"%[1]s\";\nGRANT ALL ON ALL FUNCTIONS IN SCHEMA public TO \"%[1]s\";\n", owner)
}

type DBGrantsParams struct {
	Name  string   `json:"name"`
	Owner string   `json:"owner"`
	Users []string `json:"users"` // the others
}

// handleDBGrants brings the rights in a PostgreSQL database made before its
// owner got a part in what the other users make.
func handleDBGrants(ctx context.Context, params json.RawMessage) (any, error) {
	var p DBGrantsParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if !ValidDBName(p.Name) || !ValidDBUser(p.Owner) {
		return nil, errors.New("invalid database")
	}
	sql := pgOwnerGrants(p.Owner)
	for _, u := range p.Users {
		if !ValidDBUser(u) {
			return nil, errors.New("invalid user name")
		}
		sql += pgUserGrants(p.Owner, u)
	}
	_, err := pgExecIn(ctx, p.Name, sql)
	return nil, err
}

// pgHandOver gives what the user has in the current database to the database's
// owner (postgres when the user is the owner).
// REASSIGN moves the databases the user owns as well: those never go to the
// owner of another one.
func pgHandOver(user string) string {
	return fmt.Sprintf(`DO $sova$
DECLARE o name;
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_database d JOIN pg_roles r ON r.oid = d.datdba WHERE r.rolname = '%[1]s') THEN
    SELECT r.rolname INTO o FROM pg_roles r WHERE NOT r.rolsuper AND r.rolname <> '%[1]s' AND r.oid IN
      ((SELECT datdba FROM pg_database WHERE datname = current_database()), (SELECT nspowner FROM pg_namespace WHERE nspname = 'public'))
      ORDER BY r.oid = (SELECT datdba FROM pg_database WHERE datname = current_database()) DESC LIMIT 1;
  END IF;
  EXECUTE format('REASSIGN OWNED BY %%I TO %%I', '%[1]s', coalesce(o, 'postgres'));
END $sova$;
`, user)
}

// pgOthers lists who besides the owner was let into the database.
func pgOthers(ctx context.Context, db, owner string) ([]string, error) {
	out, err := pgExec(ctx, fmt.Sprintf("SELECT DISTINCT r.rolname FROM pg_database d, aclexplode(d.datacl) a JOIN pg_roles r ON r.oid = a.grantee WHERE d.datname = %s AND NOT r.rolsuper AND r.rolname <> %s;\n", pgLit(db), pgLit(owner)))
	if err != nil {
		return nil, err
	}
	var list []string
	for _, u := range strings.Fields(out) {
		if ValidDBUser(u) {
			list = append(list, u)
		}
	}
	return list, nil
}

// handleDBUserPassword changes a user's password.
func handleDBUserPassword(ctx context.Context, params json.RawMessage) (any, error) {
	var p DBParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if err := p.check(false, true); err != nil {
		return nil, err
	}
	if p.Password == "" {
		return nil, errors.New("empty password")
	}
	if p.Engine == "mysql" {
		_, err := mysqlExec(ctx, fmt.Sprintf("ALTER USER '%s'@'localhost' IDENTIFIED BY %s;\n", p.User, myLit(p.Password)))
		return nil, err
	}
	_, err := pgExec(ctx, fmt.Sprintf("ALTER ROLE \"%s\" WITH PASSWORD %s;\n", p.User, pgLit(p.Password)))
	return nil, err
}

// handleDBUserDrop removes a user; on PostgreSQL its objects go to the database's owner first.
func handleDBUserDrop(ctx context.Context, params json.RawMessage) (any, error) {
	var p DBParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if err := p.check(false, true); err != nil {
		return nil, err
	}
	if p.Engine == "mysql" {
		_, err := mysqlExec(ctx, fmt.Sprintf("DROP USER IF EXISTS '%s'@'localhost';\n", p.User))
		return nil, err
	}
	exists, err := pgExec(ctx, fmt.Sprintf("SELECT 1 FROM pg_roles WHERE rolname = '%s';\n", p.User))
	if err != nil || strings.TrimSpace(exists) == "" {
		return nil, err
	}
	out, err := pgExec(ctx, "SELECT datname FROM pg_database WHERE NOT datistemplate AND datallowconn;\n")
	if err != nil {
		return nil, err
	}
	var sql strings.Builder
	for _, db := range strings.Fields(out) {
		if !dbNameRe.MatchString(db) && db != "postgres" {
			continue
		}
		fmt.Fprintf(&sql, "\\c \"%s\"\n%sDROP OWNED BY \"%s\";\n", db, pgHandOver(p.User), p.User)
	}
	fmt.Fprintf(&sql, "\\c postgres\nDROP ROLE IF EXISTS \"%s\";\n", p.User)
	_, err = pgExec(ctx, sql.String())
	return nil, err
}

// handleDBDrop removes a database and the given users.
type DBDropParams struct {
	Engine string   `json:"engine"`
	Name   string   `json:"name"`
	Users  []string `json:"users"`
	// Revoke: users that have other databases too: they lose this one only.
	Revoke []string `json:"revoke,omitempty"`
}

func handleDBDrop(ctx context.Context, params json.RawMessage) (any, error) {
	var p DBDropParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if !ValidEngine(p.Engine) || !ValidDBName(p.Name) {
		return nil, errors.New("invalid database")
	}
	for _, u := range append(append([]string{}, p.Users...), p.Revoke...) {
		if !ValidDBUser(u) {
			return nil, errors.New("invalid user name")
		}
	}
	if p.Engine == "mysql" {
		if err := dropRemoteOf(ctx, p.Name); err != nil {
			return nil, err
		}
		sql := ""
		gn, err := grantName(ctx, p.Name)
		if err != nil {
			return nil, err
		}
		for _, u := range p.Revoke {
			sql += revokeSQL(gn, u)
		}
		sql += fmt.Sprintf("DROP DATABASE IF EXISTS `%s`;\n", p.Name)
		for _, u := range p.Users {
			sql += fmt.Sprintf("DROP USER IF EXISTS '%s'@'localhost';\n", u)
		}
		if _, err = mysqlExec(ctx, sql); err == nil {
			forgetClosed(p.Engine, p.Name)
		}
		return nil, err
	}
	if _, err := pgExec(ctx, fmt.Sprintf("DROP DATABASE IF EXISTS \"%s\" WITH (FORCE);\n", p.Name)); err != nil {
		return nil, err
	}
	forgetClosed(p.Engine, p.Name)
	for _, u := range p.Users {
		if _, err := handleDBUserDrop(ctx, mustJSON(DBParams{Engine: "pgsql", User: u})); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

// revokeSQL takes one database's rights from a MySQL user, quietly when
// it has none there. grant is the name from grantName.
func revokeSQL(grant, user string) string {
	return fmt.Sprintf("REVOKE ALL PRIVILEGES ON `%s`.* FROM '%s'@'localhost';\n", grant, user)
}

// handleDBRevoke takes one database from a user that keeps others.
func handleDBRevoke(ctx context.Context, params json.RawMessage) (any, error) {
	var p DBParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if !ValidEngine(p.Engine) || !ValidDBName(p.Name) || !ValidDBUser(p.User) {
		return nil, errors.New("invalid database or user")
	}
	if p.Engine == "mysql" {
		gn, err := grantName(ctx, p.Name)
		if err != nil {
			return nil, err
		}
		_, err = mysqlExec(ctx, revokeSQL(gn, p.User))
		if err != nil && strings.Contains(err.Error(), "There is no such grant") {
			err = nil
		}
		return nil, err
	}
	_, err := pgExec(ctx, fmt.Sprintf("REVOKE ALL PRIVILEGES ON DATABASE \"%s\" FROM \"%s\";\n", p.Name, p.User))
	return nil, err
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// handleDBSizes reports every database's size in bytes.
type DBSizesParams struct {
	Engine string `json:"engine"`
}

func handleDBSizes(ctx context.Context, params json.RawMessage) (any, error) {
	var p DBSizesParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	var out string
	var err error
	switch p.Engine {
	case "mysql":
		fresh := ""
		if isMySQL() {
			fresh = "SET SESSION information_schema_stats_expiry = 0;\n" // else up to a day old
		}
		out, err = mysqlExec(ctx, fresh+"SELECT table_schema, COALESCE(SUM(data_length + index_length), 0) FROM information_schema.tables GROUP BY table_schema;\n")
	case "pgsql":
		out, err = pgExec(ctx, "SELECT datname || '\t' || pg_database_size(datname) FROM pg_database WHERE NOT datistemplate;\n")
	default:
		return nil, errors.New("unknown database engine")
	}
	if err != nil {
		return nil, err
	}
	sizes := map[string]int64{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Split(line, "\t")
		if len(f) == 2 {
			n, _ := strconv.ParseInt(strings.TrimSpace(f[1]), 10, 64)
			sizes[f[0]] = n
		}
	}
	return sizes, nil
}
