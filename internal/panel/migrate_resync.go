package panel

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"sova/internal/agent"
)

// Bringing a move up to date: between the first copy and the switch of the
// domains the old server keeps changing (new mail, orders, uploads). For a
// move over SSH, the moved sites' files and mailboxes are synced again with
// rsync (only what changed) and the databases loaded again from a fresh
// dump. Usually run once right before the switch; mail may be run again
// after it, for letters that still reached the old server.

func (s *Server) handleImportResync(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	m, err := s.migration(id)
	if err != nil {
		apiError(w, 404, "not_found")
		return
	}
	if !m.viaSSH() {
		apiError(w, 400, "resync_ssh_only")
		return
	}
	if _, cr, err := m.sshAddr(); err != nil || cr.Password != "" {
		// rsync signs in with the panel's key, not a password.
		apiError(w, 400, "resync_needs_key")
		return
	}
	var in struct {
		Sites     []string `json:"sites"`
		Databases []string `json:"databases"`
		Mail      []string `json:"mail"`
		MailMode  string   `json:"mail_mode"` // mirror | new
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.MailMode != "mirror" && in.MailMode != "new" {
		apiError(w, 400, "bad_request")
		return
	}
	if m.Status == "running" || s.migrateQueued(id) {
		apiError(w, 409, "migrate_running")
		return
	}
	done := map[string]bool{}
	for _, it := range m.Items {
		if it.Status == "done" {
			done[it.Kind+"|"+it.Key] = true
		}
	}
	var picked []string
	for kind, keys := range map[string][]string{"site": in.Sites, "db": in.Databases, "mail": in.Mail} {
		for _, k := range keys {
			if !done[kind+"|"+k] {
				apiError(w, 400, "bad_request", k) // only what was moved
				return
			}
			picked = append(picked, kind+"|"+k)
		}
	}
	if len(picked) == 0 {
		apiError(w, 400, "bad_request")
		return
	}
	u := userFrom(r)
	if _, err := s.db.Exec(`UPDATE migrations SET status = 'running' WHERE id = ? AND status <> 'running'`, id); err != nil {
		apiError(w, 500, "internal")
		return
	}
	tid, err := s.enqueue("migrate.resync", nil, u, m.Source, map[string]any{"migration_id": id, "items": picked, "mail_mode": in.MailMode})
	if err != nil {
		_, _ = s.db.Exec(`UPDATE migrations SET status = ? WHERE id = ?`, m.Status, id)
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, u, "migrate.resync", m.Source, true, fmt.Sprintf("%d items, mail %s", len(picked), in.MailMode))
	writeJSON(w, 202, map[string]int64{"task_id": tid})
}

func (s *Server) taskMigrateResync(ctx context.Context, params string, logf func(string, ...any)) error {
	var in struct {
		MigrationID int64    `json:"migration_id"`
		Items       []string `json:"items"`
		MailMode    string   `json:"mail_mode"`
	}
	_ = json.Unmarshal([]byte(params), &in)
	m, err := s.migration(in.MigrationID)
	if err != nil {
		return errors.New("the move no longer exists")
	}
	before := "done"
	for _, it := range m.Items {
		if it.Status == "failed" {
			before = "partial"
		}
	}
	g := &migrator{s: s, m: m, logf: logf, run: nowLocal().Format("20060102-150405") + "-resync"}
	_ = json.Unmarshal([]byte(m.manifest), &g.man)
	defer func() {
		if g.src != nil {
			g.src.Close()
		}
		_ = s.agent.CallTimeout(context.Background(), time.Minute, "backup.delete", agent.BackupDeleteParams{Run: g.run, Target: agent.BackupTarget{Type: "local"}}, nil)
		g.save(before)
	}()
	addr, cr, err := m.sshAddr()
	if err != nil {
		return err
	}
	src, _, err := s.dialSource(ctx, addr, cr, m.fp)
	if err != nil {
		return fmt.Errorf("the old server: %w", err)
	}
	g.src = src
	// The ssh client reads ed25519 keys only in its own format.
	var st struct {
		Key string `json:"key"`
	}
	s.getSetting("migrate_ssh_key", &st)
	raw, err := ssh.ParseRawPrivateKey([]byte(st.Key))
	if err != nil {
		return fmt.Errorf("the panel's SSH key: %w", err)
	}
	blk, err := ssh.MarshalPrivateKey(raw, "")
	if err != nil {
		return fmt.Errorf("the panel's SSH key: %w", err)
	}
	host, portS, _ := net.SplitHostPort(addr)
	port, _ := strconv.Atoi(portS)
	base := agent.MigrateRsyncParams{Host: host, Port: port, User: cr.User, Key: string(pem.EncodeToMemory(blk)),
		KnownHost: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(src.hostKey)))}

	failed := 0
	want := map[string]bool{}
	for _, k := range in.Items {
		want[k] = true
	}
	for i := range m.Items {
		it := &m.Items[i]
		if !want[it.Kind+"|"+it.Key] || it.Status != "done" {
			continue
		}
		g.save("running")
		logf("%s %s: bringing up to date", it.Kind, it.Key)
		var err error
		// What the move made for it, and nothing that took its name since.
		if !s.migBound(it, m.FinishedAt) {
			err = errors.New("what was moved for it is not here any more")
		} else {
			switch it.Kind {
			case "site":
				err = g.resyncSite(ctx, base, it.Key, it.TargetGen)
			case "db":
				err = g.resyncDB(ctx, it.Key, it.TargetGen)
			case "mail":
				err = g.resyncMail(ctx, base, it.Key, in.MailMode, it.TargetGen)
			}
		}
		if err != nil {
			it.SyncError = err.Error()
			failed++
			logf("  %v", err)
		} else {
			it.SyncedAt, it.SyncError = time.Now().Unix(), ""
		}
		if ctx.Err() != nil {
			break
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d items could not be brought up to date", failed)
	}
	return nil
}

func (g *migrator) resyncSite(ctx context.Context, base agent.MigrateRsyncParams, domain, gen string) error {
	var x *MigSite
	for i := range g.man.Sites {
		if g.man.Sites[i].Domain == domain {
			x = &g.man.Sites[i]
		}
	}
	if x == nil {
		return errors.New("not on the old server")
	}
	// Here: the site as it is now (its owner and folder may differ).
	owner, docRoot := "", ""
	if err := g.s.db.QueryRow(`SELECT su.name, s.doc_root FROM sites s JOIN sysusers su ON su.id = s.sysuser_id WHERE s.gen = ? AND s.domain = ?`, gen, domain).Scan(&owner, &docRoot); err != nil {
		return errors.New("the site is not here any more")
	}
	p := base
	p.Kind, p.Owner, p.Folder = "site", owner, siteFolderOf(docRoot, domain)
	p.Src = "/var/www/" + x.Owner + "/data/www/" + siteFolderOf(x.DocRoot, x.Domain)
	var res struct{ Log string }
	quiet := g.s.panelWriting(owner, "www/"+p.Folder, "move")
	err := g.s.agent.CallTimeout(ctx, 6*time.Hour, "migrate.rsync", p, &res)
	g.s.panelWrote(owner, quiet, true)
	if err != nil {
		return err
	}
	g.logf("  %s", res.Log)
	// The copy brought the old .htaccess back: its PHP lines go to
	// .user.ini again, or Apache answers 500 to them.
	var mode, extra string
	_ = g.s.db.QueryRow(`SELECT mode, COALESCE(php_extra, '') FROM sites WHERE gen = ? AND domain = ?`, gen, domain).Scan(&mode, &extra)
	if mode == "php_fpm" || mode == "apache" {
		var php agent.PHPExtra
		_ = json.Unmarshal([]byte(extra), &php)
		var hr agent.HtaccessPHPResult
		if err := g.s.agent.CallTimeout(ctx, 30*time.Minute, "site.htaccess_php", agent.HtaccessPHPParams{Owner: owner, DocRoot: docRoot, Legacy: php.Legacy}, &hr); err != nil {
			return fmt.Errorf(".htaccess: %w", err)
		}
		if len(hr.Moved) > 0 {
			g.logf("  PHP settings moved from .htaccess to .user.ini: %s", strings.Join(hr.Moved, ", "))
		}
		if len(hr.Left) > 0 {
			g.logf("  .htaccess with PHP settings left as they were: %s", strings.Join(hr.Left, ", "))
		}
	}
	return nil
}

func (g *migrator) resyncDB(ctx context.Context, key, gen string) error {
	engine, name, _ := strings.Cut(key, ":")
	if engine != "mysql" {
		return errors.New("only MySQL databases come over SSH")
	}
	var n int
	if g.s.db.QueryRow(`SELECT COUNT(*) FROM databases WHERE gen = ? AND engine = ? AND name = ?`, gen, engine, name).Scan(&n); n != 1 {
		return errors.New("the database is not here any more")
	}
	file, err := g.fetch(ctx, "/api/migrate/source/db?engine=mysql&name="+url.QueryEscape(name))
	if err != nil {
		return err
	}
	return g.s.agent.CallTimeout(ctx, 6*time.Hour, "backup.restore_db", agent.BackupRestoreDBParams{
		BackupFileParams: agent.BackupFileParams{Run: g.run, File: file, Target: agent.BackupTarget{Type: "local"}}, Engine: engine, Name: name}, nil)
}

func (g *migrator) resyncMail(ctx context.Context, base agent.MigrateRsyncParams, domain, mode, gen string) error {
	var n int
	if g.s.db.QueryRow(`SELECT COUNT(*) FROM mail_domains WHERE gen = ? AND name = ?`, gen, domain).Scan(&n); n != 1 {
		return errors.New("the mail domain is not here any more")
	}
	out, _ := g.src.output(ctx, "ls -d /var/www/*/data/email/"+shq(domain)+" 2>/dev/null | head -1")
	dir := strings.TrimSpace(string(out))
	if dir == "" {
		return errors.New("no mail for it on the old server")
	}
	p := base
	p.Kind, p.Domain, p.Src, p.MailMode = "mail", domain, dir, mode
	var res struct{ Log string }
	if err := g.s.agent.CallTimeout(ctx, 6*time.Hour, "migrate.rsync", p, &res); err != nil {
		return err
	}
	g.logf("  %s", res.Log)
	return nil
}
