package panel

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"sova/internal/agent"
)

type SiteGit struct {
	Repo        string `json:"repo"`
	Branch      string `json:"branch"`
	Dir         string `json:"dir"`
	Commands    string `json:"commands"`
	Auto        bool   `json:"auto"`
	LastCommit  string `json:"last_commit"`
	LastSubject string `json:"last_subject"`
	LastStatus  string `json:"last_status"`
	LastAt      int64  `json:"last_at"`
	secret      string
}

func (s *Server) siteGit(siteID int64) (*SiteGit, error) {
	var g SiteGit
	err := s.db.QueryRow(`SELECT repo, branch, dir, commands, auto, hook_secret, last_commit, last_subject, last_status, last_at FROM site_git WHERE site_id = ?`, siteID).
		Scan(&g.Repo, &g.Branch, &g.Dir, &g.Commands, &g.Auto, &g.secret, &g.LastCommit, &g.LastSubject, &g.LastStatus, &g.LastAt)
	if err != nil {
		return nil, err
	}
	return &g, nil
}

// maskRepo hides a password or token in an https address.
func maskRepo(repo string) string {
	u, err := url.Parse(repo)
	if err != nil || u.User == nil {
		return repo
	}
	if _, ok := u.User.Password(); ok {
		u.User = url.UserPassword(u.User.Username(), "•••")
		return strings.Replace(u.String(), "%E2%80%A2%E2%80%A2%E2%80%A2", "•••", 1)
	}
	return repo
}

func defaultGitDir(x *Site) string {
	first, _, _ := strings.Cut(x.DocRoot, "/")
	return "www/" + first
}

func (s *Server) handleSiteGit(w http.ResponseWriter, r *http.Request) {
	x, ok := s.siteShared(w, r, rightFiles)
	if !ok {
		return
	}
	out := map[string]any{"default_dir": defaultGitDir(x), "config": nil}
	if g, err := s.siteGit(x.ID); err == nil {
		g.Repo = maskRepo(g.Repo)
		out["config"] = g
		if x.Access != nil {
			// What deploys here is the owner's business, when is theirs.
			g.Repo, g.Commands = "", ""
		} else {
			if !userFrom(r).TokenReadOnly { // whoever has it can deploy
				out["hook_path"] = fmt.Sprintf("/hooks/git/%d/%s", x.ID, g.secret)
			}
			var key struct {
				PublicKey string `json:"public_key"`
			}
			if err := s.agent.Call(r.Context(), "git.key", map[string]any{"owner": x.Owner, "site_id": x.ID}, &key); err == nil {
				out["public_key"] = key.PublicKey
			}
		}
	}
	var running int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM tasks WHERE kind = 'deploy.git' AND site_id = ? AND status IN ('queued', 'running')`, x.ID).Scan(&running)
	out["running"] = running > 0
	writeJSON(w, 200, out)
}

func (s *Server) handleSiteGitSave(w http.ResponseWriter, r *http.Request) {
	x, ok := s.siteFor(w, r)
	if !ok {
		return
	}
	var in SiteGit
	if !readJSON(w, r, &in) {
		return
	}
	in.Repo, in.Branch, in.Dir = strings.TrimSpace(in.Repo), strings.TrimSpace(in.Branch), strings.Trim(strings.TrimSpace(in.Dir), "/")
	if in.Branch == "" {
		in.Branch = "main"
	}
	if in.Dir == "" {
		in.Dir = defaultGitDir(x)
	}
	old, _ := s.siteGit(x.ID)
	if old != nil && strings.Contains(in.Repo, "•••") {
		in.Repo = old.Repo // the masked address came back unchanged
	}
	switch {
	case !agent.ValidGitRepo(in.Repo):
		apiError(w, 400, "invalid_git", "repo")
		return
	case !agent.ValidGitBranch(in.Branch):
		apiError(w, 400, "invalid_git", "branch")
		return
	case !agent.ValidDataDir(in.Dir) || strings.HasPrefix(in.Dir, ".ssh") || !strings.HasPrefix(in.Dir, "www/"):
		apiError(w, 400, "invalid_git", "dir")
		return
	case len(in.Commands) > 4000:
		apiError(w, 400, "invalid_git", "commands")
		return
	}
	secret := randomCode(20)
	if old != nil {
		secret = old.secret
	}
	_, err := s.db.Exec(`INSERT INTO site_git (site_id, repo, branch, dir, commands, auto, hook_secret) VALUES (?,?,?,?,?,?,?)
		ON CONFLICT(site_id) DO UPDATE SET repo = excluded.repo, branch = excluded.branch, dir = excluded.dir, commands = excluded.commands, auto = excluded.auto`,
		x.ID, in.Repo, in.Branch, in.Dir, in.Commands, in.Auto, secret)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, userFrom(r), "git.save", x.Domain, true, maskRepo(in.Repo)+" "+in.Branch)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleSiteGitDelete(w http.ResponseWriter, r *http.Request) {
	x, ok := s.siteFor(w, r)
	if !ok {
		return
	}
	_, _ = s.db.Exec(`DELETE FROM site_git WHERE site_id = ?`, x.ID)
	s.audit(r, userFrom(r), "git.remove", x.Domain, true, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleSiteGitKey(w http.ResponseWriter, r *http.Request) {
	x, ok := s.siteFor(w, r)
	if !ok {
		return
	}
	var key struct {
		PublicKey string `json:"public_key"`
	}
	if err := s.agent.Call(r.Context(), "git.key", map[string]any{"owner": x.Owner, "site_id": x.ID, "renew": true}, &key); err != nil {
		apiError(w, 502, "agent_error", err.Error())
		return
	}
	s.audit(r, userFrom(r), "git.key", x.Domain, true, "")
	writeJSON(w, 200, key)
}

// queueDeploy queues a deploy unless one is already waiting.
func (s *Server) queueDeploy(siteID int64, u *User, domain string) bool {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM tasks WHERE kind = 'deploy.git' AND site_id = ? AND status = 'queued'`, siteID).Scan(&n)
	if n > 0 {
		return false
	}
	_, err := s.enqueue("deploy.git", &siteID, u, domain, nil)
	return err == nil
}

func (s *Server) handleSiteGitDeploy(w http.ResponseWriter, r *http.Request) {
	x, ok := s.siteShared(w, r, rightFiles)
	if !ok {
		return
	}
	if _, err := s.siteGit(x.ID); err != nil {
		apiError(w, 404, "not_found")
		return
	}
	s.queueDeploy(x.ID, userFrom(r), x.Domain)
	s.audit(r, userFrom(r), "git.deploy", x.Domain, true, "")
	writeJSON(w, 202, map[string]bool{"queued": true})
}

// handleGitHook takes push webhooks from GitHub, GitLab, Gitea and the like:
// the secret is in the address, so every one of them works the same way.
func (s *Server) handleGitHook(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	g, err := s.siteGit(id)
	if err != nil || subtle.ConstantTimeCompare([]byte(g.secret), []byte(r.PathValue("secret"))) != 1 {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if r.Header.Get("X-GitHub-Event") == "ping" || r.Header.Get("X-Gitea-Event") == "ping" {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "pong\n")
		return
	}
	if !g.Auto {
		http.Error(w, "automatic deploys are off for this site", http.StatusConflict)
		return
	}
	var push struct {
		Ref string `json:"ref"`
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if json.Unmarshal(body, &push) == nil && push.Ref != "" && push.Ref != "refs/heads/"+g.Branch {
		_, _ = io.WriteString(w, "another branch: ignored\n")
		return
	}
	var domain string
	var trashed bool
	_ = s.db.QueryRow(`SELECT domain, trashed FROM sites WHERE id = ?`, id).Scan(&domain, &trashed)
	if trashed {
		_, _ = io.WriteString(w, "the site is in the trash: ignored\n")
		return
	}
	s.queueDeploy(id, nil, domain)
	_, _ = s.db.Exec(`INSERT INTO audit (login, ip, action, target, details) VALUES ('webhook', ?, 'git.deploy', ?, 'push')`, clientIP(r), domain)
	w.WriteHeader(http.StatusAccepted)
	_, _ = io.WriteString(w, "deploy queued\n")
}

func (s *Server) taskGitDeploy(ctx context.Context, siteID int64, logf func(string, ...any)) error {
	x, err := scanSite(s.db.QueryRow(`SELECT `+siteCols+siteFrom+`WHERE s.id = ?`, siteID))
	if errors.Is(err, sql.ErrNoRows) {
		logf("site no longer exists")
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading the site: %w", err) // the deploy is not skipped quietly
	}
	g, err := s.siteGit(siteID)
	if err != nil {
		return errors.New("Git is not set up for this site")
	}
	logf("deploying %s (%s) into %s", maskRepo(g.Repo), g.Branch, g.Dir)
	var res agent.GitDeployResult
	quiet := s.deployStarted(x.Owner, g.Dir)
	err = s.agent.CallTimeout(ctx, 50*time.Minute, "git.deploy", agent.GitDeployParams{SiteID: siteID, Owner: x.Owner, Dir: g.Dir, Repo: g.Repo, Branch: g.Branch, Commands: g.Commands}, &res)
	status := "done"
	if err != nil {
		status = "failed"
	} else {
		logf("%s", strings.TrimRight(res.Log, "\n"))
	}
	_, _ = s.db.Exec(`UPDATE site_git SET last_status = ?, last_at = unixepoch(), last_commit = CASE WHEN ? <> '' THEN ? ELSE last_commit END,
		last_subject = CASE WHEN ? <> '' THEN ? ELSE last_subject END WHERE site_id = ?`, status, res.Commit, res.Commit, res.Commit, res.Subject, siteID)
	s.panelWrote(x.Owner, quiet, err == nil)
	if err == nil {
		s.scanAfterDeploy(ctx, x.Owner, g.Dir)
	}
	var owner *int64
	_ = s.db.QueryRow(`SELECT panel_user_id FROM sysusers WHERE name = ?`, x.Owner).Scan(&owner)
	n := notice{Cat: "deploy", Admins: owner == nil, Silent: err == nil}
	if owner != nil {
		n.Users = []int64{*owner}
	}
	errText := ""
	if err != nil {
		errText = err.Error()
	}
	n.Text = func(l string) string {
		if errText != "" {
			return "🔴 <b>" + esc(tr(l, "deploy.failed", x.Domain)) + "</b>\n<pre>" + esc(clip(lastLines(errText, 12), 1500)) + "</pre>"
		}
		return "🚀 " + esc(tr(l, "deploy.done", x.Domain)) + "\n<code>" + esc(res.Commit) + "</code> " + esc(clip(res.Subject, 200))
	}
	s.notify(n)
	return err
}

func lastLines(s string, n int) string {
	l := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(l) > n {
		l = l[len(l)-n:]
	}
	return strings.Join(l, "\n")
}
