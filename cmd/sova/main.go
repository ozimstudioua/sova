// Command sova is the SOVA server panel: one binary for the web panel,
// the root agent and the administrator's command line.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"sova/internal/agent"
	"sova/internal/auth"
	"sova/internal/buildinfo"
	"sova/internal/fsop"
	"sova/internal/panel"
	"sova/internal/store"
	"sova/internal/update"
)

const panelUser = "sova"

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func config() panel.Config {
	return panel.Config{
		Listen:       env("SOVA_LISTEN", ":8888"),
		AppsListen:   os.Getenv("SOVA_APPS_LISTEN"),
		DataDir:      env("SOVA_DATA_DIR", "/var/lib/sova"),
		AgentSocket:  env("SOVA_AGENT_SOCKET", agent.DefaultSocket),
		TLSCert:      os.Getenv("SOVA_TLS_CERT"),
		TLSKey:       os.Getenv("SOVA_TLS_KEY"),
		InsecureHTTP: os.Getenv("SOVA_INSECURE_HTTP") == "1",

		ACMEDirectory: env("SOVA_ACME_DIRECTORY", panel.LetsEncrypt),
		ACMECAFile:    os.Getenv("SOVA_ACME_CA_FILE"),
		DNSResolvers:  strings.Split(env("SOVA_DNS_RESOLVERS", "1.1.1.1:53,8.8.8.8:53"), ","),
	}
}

func usage() {
	fmt.Fprintf(os.Stderr, `%[1]s %[2]s — server control panel

Usage:
  %[1]s serve                      run the web panel (as user %[3]s)
  %[1]s agent                      run the privileged agent (as root)
  %[1]s setup-stack                install and configure nginx, Apache and PHP-FPM (as root)
  %[1]s admin list                 list panel users
  %[1]s admin create LOGIN [--role admin|user] [--password PW]
  %[1]s admin passwd LOGIN [--password PW]
  %[1]s admin reset-2fa LOGIN
  %[1]s adopt plan|run|back [--check URL]...
                                 take over, in place, the sites of another panel on this server (as root)
  %[1]s mine PATH...               these files under /var/www are yours: no notice about them
                                 until they change again (as root; "-" reads the list from stdin)
  %[1]s update [VERSION] [--check]  install the latest (or the given) release (as root)
  %[1]s backup-decrypt FILE.age [OUT]  decrypt a backup archive (password: prompt or SOVA_BACKUP_PASSWORD)
  %[1]s version
`, buildinfo.Command, buildinfo.Version, panelUser)
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var err error
	switch os.Args[1] {
	case "serve":
		if os.Geteuid() == 0 && os.Getenv("SOVA_ALLOW_ROOT") != "1" {
			err = errors.New("refusing to run the panel as root; run it as user " + panelUser)
			break
		}
		var srv *panel.Server
		if srv, err = panel.New(config(), log); err == nil {
			err = srv.Run(ctx)
			srv.Close()
		}
	case "agent":
		err = agent.NewServer(config().AgentSocket, env("SOVA_PANEL_GROUP", panelUser), log).ListenAndServe(ctx)
	case "admin":
		err = adminCmd(os.Args[2:])
	case "setup-stack":
		if os.Geteuid() != 0 {
			err = errors.New("setup-stack must run as root")
			break
		}
		err = agent.SetupStack(ctx, func(f string, a ...any) { fmt.Printf("  - "+f+"\n", a...) })
	case "call":
		// Debugging aid: sova call ACTION [JSON]
		if len(os.Args) < 3 {
			err = errors.New("usage: sova call ACTION [JSON]")
			break
		}
		var params any
		if len(os.Args) > 3 {
			params = json.RawMessage(os.Args[3])
		}
		var out json.RawMessage
		c := &agent.Client{Socket: config().AgentSocket}
		if err = c.CallTimeout(ctx, 45*time.Minute, os.Args[2], params, &out); err == nil {
			fmt.Println(string(out))
		}
	case "fsop":
		// Internal: one file manager operation, run by the agent as a site owner.
		syscall.Umask(0o022)
		os.Exit(fsop.Main(os.Args[2:]))
	case "mail-forward":
		if len(os.Args) == 4 {
			err = agent.ForwardMail(ctx, os.Args[2], os.Args[3], os.Stdin)
		} else {
			err = errors.New("invalid mail forward delivery arguments")
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(75) // EX_TEMPFAIL: Postfix retries an unqueued copy.
		}
	case "adopt":
		err = adoptCmd(ctx, os.Args[2:], log)
	case "mine":
		err = mineCmd(ctx, os.Args[2:])
	case "module":
		err = moduleCmd(ctx, os.Args[2:])
	case "update":
		err = updateCmd(ctx, os.Args[2:])
	case "backup-decrypt":
		err = backupDecryptCmd(os.Args[2:])
	case "version", "--version", "-v":
		fmt.Println(buildinfo.Name, buildinfo.Version)
	case "help", "--help", "-h":
		usage()
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// mineCmd is for release scripts: what they have just put on the server is
// not news for the watch of new files.
func mineCmd(ctx context.Context, args []string) error {
	var paths []string
	for _, a := range args {
		if a != "-" {
			abs, err := filepath.Abs(a)
			if err != nil {
				return err
			}
			paths = append(paths, abs)
			continue
		}
		sc := bufio.NewScanner(os.Stdin)
		for sc.Scan() {
			if l := sc.Text(); l != "" {
				abs, err := filepath.Abs(l)
				if err != nil {
					return err
				}
				paths = append(paths, abs)
			}
		}
		if err := sc.Err(); err != nil {
			return err
		}
	}
	if len(paths) == 0 {
		return errors.New("usage: sova mine PATH...")
	}
	var out struct {
		Files int `json:"files"`
	}
	c := &agent.Client{Socket: config().AgentSocket}
	if err := c.CallTimeout(ctx, 5*time.Minute, "files.own", agent.OwnFilesParams{Paths: paths}, &out); err != nil {
		return err
	}
	fmt.Printf("%d files are marked as yours\n", out.Files)
	return nil
}

// dropToPanelUser makes root-run admin commands act as the panel user, so
// that SQLite never creates root-owned files the panel cannot write.
func dropToPanelUser() error {
	if os.Geteuid() != 0 {
		return nil
	}
	u, err := user.Lookup(panelUser)
	if err != nil {
		return nil // development machine without the service user
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	if err := syscall.Setgroups([]int{gid}); err != nil {
		return err
	}
	if err := syscall.Setgid(gid); err != nil {
		return err
	}
	return syscall.Setuid(uid)
}

func adminCmd(args []string) error {
	if len(args) == 0 {
		usage()
		return errors.New("missing admin command")
	}
	if err := dropToPanelUser(); err != nil {
		return err
	}
	cfg := config()
	db, err := store.Open(filepath.Join(cfg.DataDir, "panel.db"))
	if err != nil {
		return err
	}
	defer db.Close()

	sub := args[0]
	fs := flag.NewFlagSet(sub, flag.ExitOnError)
	role := fs.String("role", "admin", "admin or user")
	password := fs.String("password", "", "password (generated when empty)")
	var login string
	rest := args[1:]
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		login, rest = strings.ToLower(rest[0]), rest[1:]
	}
	_ = fs.Parse(rest)
	if login == "" && fs.NArg() > 0 {
		login = strings.ToLower(fs.Arg(0))
	}

	pw := func() (string, bool, error) {
		if *password != "" {
			return *password, false, auth.ValidatePassword(*password)
		}
		return auth.RandomPassword(16), true, nil
	}

	switch sub {
	case "list":
		rows, err := db.Query(`SELECT id, login, role, status, totp_enabled, COALESCE(last_login_at, 0) FROM users ORDER BY id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tLOGIN\tROLE\tSTATUS\t2FA\tLAST LOGIN")
		for rows.Next() {
			var id, last int64
			var l, r, st string
			var totp bool
			_ = rows.Scan(&id, &l, &r, &st, &totp, &last)
			ll := "never"
			if last > 0 {
				ll = time.Unix(last, 0).Format("2006-01-02 15:04")
			}
			fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%v\t%s\n", id, l, r, st, totp, ll)
		}
		return tw.Flush()
	case "create":
		if login == "" {
			return errors.New("usage: admin create LOGIN")
		}
		if !panel.ValidLogin(login) {
			return errors.New("login must be 2-32 chars: a-z, 0-9, _ or -, starting with a letter")
		}
		p, gen, err := pw()
		if err != nil {
			return err
		}
		if *role != "admin" && *role != "user" {
			return errors.New("role must be admin or user")
		}
		if _, err := panel.CreateUser(db.DB, login, p, *role, ""); err != nil {
			return err
		}
		fmt.Printf("created %s (%s)\n", login, *role)
		if gen {
			fmt.Printf("password: %s\n", p)
		}
	case "passwd":
		p, gen, err := pw()
		if err != nil {
			return err
		}
		h, _ := auth.HashPassword(p)
		res, err := db.Exec(`UPDATE users SET password_hash = ?, password_changed_at = unixepoch(), status = 'active' WHERE login = ?`, h, login)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fmt.Errorf("no such user: %s", login)
		}
		_, _ = db.Exec(`DELETE FROM sessions WHERE user_id = (SELECT id FROM users WHERE login = ?)`, login)
		fmt.Println("password changed for", login)
		if gen {
			fmt.Printf("password: %s\n", p)
		}
	case "reset-2fa":
		res, err := db.Exec(`UPDATE users SET totp_enabled = 0, totp_secret = '', totp_pending = '' WHERE login = ?`, login)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fmt.Errorf("no such user: %s", login)
		}
		fmt.Println("two-factor authentication disabled for", login)
	default:
		return fmt.Errorf("unknown admin command %q", sub)
	}
	_, _ = db.Exec(`INSERT INTO audit (login, action, target, details) VALUES ('cli', ?, ?, '')`, "cli."+sub, login)
	return nil
}

func adoptCmd(ctx context.Context, args []string, log *slog.Logger) error {
	use := fmt.Errorf("usage: %s adopt plan|run|back [--check URL]", buildinfo.Command)
	if len(args) == 0 {
		return use
	}
	if os.Geteuid() != 0 {
		return errors.New("adopt must run as root")
	}
	o := panel.AdoptOptions{Logf: func(f string, a ...any) { fmt.Printf(f+"\n", a...) }}
	for i := 1; i < len(args); i += 2 {
		if args[i] != "--check" || i+1 >= len(args) {
			return use
		}
		o.Check = append(o.Check, args[i+1])
	}
	cfg := config()
	// The installed panel's own settings, as its service has them.
	srv, err := panel.New(cfg, log)
	if err != nil {
		return err
	}
	defer panel.GiveDBTo(cfg.DataDir, panelUser)
	defer srv.Close()
	switch args[0] {
	case "plan":
		return srv.AdoptPlan(ctx, o)
	case "run":
		return srv.Adopt(ctx, o)
	case "back":
		return srv.AdoptBack(ctx, o)
	}
	return use
}

func updateCmd(ctx context.Context, args []string) error {
	check, version := false, ""
	for _, a := range args {
		switch {
		case a == "--check":
			check = true
		case update.ValidVersion(a) && version == "":
			version = a
		default:
			return fmt.Errorf("usage: %s update [VERSION] [--check]", buildinfo.Command)
		}
	}
	repo := env("SOVA_REPO", buildinfo.Repo)
	say := func(f string, a ...any) { fmt.Printf("==> "+f+"\n", a...) }
	if version == "" {
		latest, err := update.Latest(ctx, repo)
		if err != nil {
			return fmt.Errorf("cannot check for updates: %w", err)
		}
		say("Installed %s, latest release %s", buildinfo.Version, latest)
		if !update.Newer(latest, buildinfo.Version) {
			say("Up to date")
			return nil
		}
		version = latest
	}
	if check {
		return nil
	}
	if os.Geteuid() != 0 {
		return errors.New("update must run as root")
	}
	if err := update.Install(ctx, repo, version, say); err != nil {
		fmt.Println("UPDATE FAILED:", err)
		return err
	}
	fmt.Println("UPDATE OK", version)
	return nil
}
