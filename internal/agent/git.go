package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Deploys from Git: the site's folder follows a branch of a repository.
// Everything runs as the site's owner, in the owner's slice (so under its
// CPU and memory limits), never as root: git, and then the owner's own
// commands (composer install, npm run build, migrations).

type GitDeployParams struct {
	SiteID   int64  `json:"site_id"`
	Owner    string `json:"owner"`
	Dir      string `json:"dir"` // under the owner's data/, e.g. www/example.com
	Repo     string `json:"repo"`
	Branch   string `json:"branch"`
	Commands string `json:"commands"`
}

type GitDeployResult struct {
	Commit  string `json:"commit"`
	Subject string `json:"subject"`
	Log     string `json:"log"`
}

var (
	gitRepoRe   = regexp.MustCompile(`^(https://[^\s'"\\]+|ssh://[^\s'"\\]+|[A-Za-z0-9._-]+@[A-Za-z0-9.-]+:[A-Za-z0-9._~/-]+)$`)
	gitBranchRe = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,120}$`)
)

func ValidGitRepo(s string) bool { return len(s) <= 500 && gitRepoRe.MatchString(s) }
func ValidGitBranch(s string) bool {
	return gitBranchRe.MatchString(s) && !strings.HasPrefix(s, "-") && !strings.Contains(s, "..") && !strings.HasSuffix(s, ".lock")
}

// ValidDataDir checks a folder under an owner's data/.
func ValidDataDir(p string) bool {
	if p == "" || len(p) > 300 || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "-") || strings.ContainsAny(p, "\x00\n\r\\") {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func (p *GitDeployParams) Validate() error {
	switch {
	case p.SiteID <= 0 || !ValidSysUser(p.Owner):
		return errors.New("invalid site")
	case !ValidGitRepo(p.Repo):
		return errors.New("invalid repository address")
	case !ValidGitBranch(p.Branch):
		return errors.New("invalid branch")
	case !ValidDataDir(p.Dir):
		return errors.New("invalid folder")
	case len(p.Commands) > 4000:
		return errors.New("commands too long")
	}
	return nil
}

// ownerGitDirs makes the owner's .ssh (deploy keys, known hosts) and .home
// (a home for git, composer and npm) in data/, which only root can write to.
func ownerGitDirs(home string, uid, gid int) error {
	for _, d := range []string{home + "/data/.ssh", home + "/data/.home"} {
		if err := ensureRealDir(d, uid, gid, 0o700); err != nil {
			return err
		}
	}
	return nil
}

func deployKeyPath(home string, siteID int64) string {
	return fmt.Sprintf("%s/data/.ssh/sova-deploy-%d", home, siteID)
}

// ownerRun runs a command as an owner in the owner's slice, with its output.
func ownerRun(ctx context.Context, owner string, uid, gid int, dir string, env []string, timeout time.Duration, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout+time.Minute)
	defer cancel()
	a := []string{"--quiet", "--wait", "--pipe", "--collect", "--service-type=exec",
		"--slice=" + ownerSlice(owner), "--uid=" + strconv.Itoa(uid), "--gid=" + strconv.Itoa(gid),
		"-p", "WorkingDirectory=" + dir, "-p", fmt.Sprintf("RuntimeMaxSec=%d", int(timeout.Seconds())),
		"-p", "NoNewPrivileges=yes"}
	for _, e := range env {
		a = append(a, "--setenv="+e)
	}
	a = append(a, "--", name)
	a = append(a, args...)
	cmd := exec.CommandContext(ctx, "systemd-run", a...)
	cmd.WaitDelay = 10 * time.Second
	// The command's output lands in the agent, outside the owner's limits:
	// keep only its end.
	out := tailBuffer{max: 256 << 10}
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.Bytes(), err
}

// tailBuffer keeps the last max bytes written to it.
type tailBuffer struct {
	buf       []byte
	max       int
	truncated bool
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if len(p) > b.max {
		p = p[len(p)-b.max:]
		b.truncated = true
	}
	if drop := len(b.buf) + len(p) - b.max; drop > 0 {
		b.buf = append(b.buf[:0], b.buf[drop:]...)
		b.truncated = true
	}
	b.buf = append(b.buf, p...)
	return n, nil
}

func (b *tailBuffer) String() string { return strings.TrimSpace(string(b.buf)) }

func (b *tailBuffer) Bytes() []byte {
	if b.truncated {
		return append([]byte("…\n"), b.buf...)
	}
	return b.buf
}

func handleGitKey(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		Owner  string `json:"owner"`
		SiteID int64  `json:"site_id"`
		Renew  bool   `json:"renew"`
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if !ValidSysUser(p.Owner) || p.SiteID <= 0 {
		return nil, errors.New("invalid site")
	}
	uid, gid, home, err := ownerAccount(p.Owner)
	if err != nil {
		return nil, err
	}
	su := &sysUser{Name: p.Owner, UID: uid, GID: gid}
	if err := ownerGitDirs(home, uid, gid); err != nil {
		return nil, err
	}
	key := deployKeyPath(home, p.SiteID)
	gen := func(path string) error {
		if out, err := asUser(ctx, su, nil, "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", fmt.Sprintf("sova-deploy-%d", p.SiteID), "-f", path); err != nil {
			return fmt.Errorf("ssh-keygen: %s", strings.TrimSpace(string(out)))
		}
		return nil
	}
	if p.Renew {
		// The new pair is made beside the old one and takes its place only
		// once it exists: a failed renewal keeps the working key.
		tmp := key + ".new"
		_, _ = asUser(ctx, su, nil, "rm", "-f", "--", tmp, tmp+".pub")
		if err := gen(tmp); err != nil {
			return nil, err
		}
		if out, err := asUser(ctx, su, nil, "mv", "-f", "--", tmp, key); err != nil {
			return nil, fmt.Errorf("renewing the key: %s", strings.TrimSpace(string(out)))
		}
		if out, err := asUser(ctx, su, nil, "mv", "-f", "--", tmp+".pub", key+".pub"); err != nil {
			return nil, fmt.Errorf("renewing the key: %s", strings.TrimSpace(string(out)))
		}
	} else if _, err := os.Lstat(key + ".pub"); err != nil {
		if err := gen(key); err != nil {
			return nil, err
		}
	}
	pub, err := asUser(ctx, su, nil, "cat", "--", key+".pub")
	if err != nil {
		return nil, errors.New("cannot read the deploy key")
	}
	return map[string]string{"public_key": strings.TrimSpace(string(pub))}, nil
}

func handleGitDeploy(ctx context.Context, params json.RawMessage) (any, error) {
	var p GitDeployParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	if _, err := os.Stat("/usr/bin/git"); err != nil {
		return nil, errors.New("Git is not installed: install it on the Add-ons page")
	}
	uid, gid, home, err := ownerAccount(p.Owner)
	if err != nil {
		return nil, err
	}
	su := &sysUser{Name: p.Owner, UID: uid, GID: gid}
	if err := ownerGitDirs(home, uid, gid); err != nil {
		return nil, err
	}
	data := home + "/data"
	dir := data + "/" + p.Dir
	var log strings.Builder
	step := func(f string, a ...any) { fmt.Fprintf(&log, "$ "+f+"\n", a...) }
	out := func(b []byte) {
		if s := strings.TrimRight(string(b), "\n"); s != "" {
			log.WriteString(s + "\n")
		}
	}
	key := deployKeyPath(home, p.SiteID)
	sshCmd := fmt.Sprintf("ssh -i %s -o IdentitiesOnly=yes -o StrictHostKeyChecking=accept-new -o UserKnownHostsFile=%s/data/.ssh/known_hosts -o BatchMode=yes", key, home)
	env := []string{"HOME=" + data + "/.home", "PATH=/usr/local/bin:/usr/bin:/bin", "LC_ALL=C.UTF-8", "GIT_TERMINAL_PROMPT=0", "GIT_SSH_COMMAND=" + sshCmd}
	git := func(args ...string) ([]byte, error) {
		return ownerRun(ctx, p.Owner, uid, gid, dir, env, 15*time.Minute, "git", args...)
	}
	fail := func(what string, b []byte, err error) (any, error) {
		out(b)
		return &GitDeployResult{Log: clipLog(log.String())}, fmt.Errorf("%s failed: %s\n%s", what, err, clipLog(log.String()))
	}

	// The folder, created as the owner: links inside cannot send root elsewhere.
	if b, err := asUser(ctx, su, nil, "mkdir", "-p", "--", dir); err != nil {
		return fail("mkdir", b, err)
	}
	if _, err := os.Lstat(dir + "/.git"); err != nil {
		step("git init")
		if b, err := git("init", "-q"); err != nil {
			return fail("git init", b, err)
		}
		if b, err := git("remote", "add", "origin", p.Repo); err != nil {
			return fail("git remote", b, err)
		}
	} else if b, err := git("remote", "set-url", "origin", p.Repo); err != nil {
		if b2, err2 := git("remote", "add", "origin", p.Repo); err2 != nil {
			out(b)
			return fail("git remote", b2, err2)
		}
	}
	step("git fetch origin %s", p.Branch)
	if b, err := git("fetch", "--prune", "--depth", "50", "origin", p.Branch); err != nil {
		return fail("git fetch", b, err)
	} else {
		out(b)
	}
	// What the site served before: a deploy that fails past this point
	// goes back to it rather than leave a half-built revision live.
	prev := ""
	if b, err := git("rev-parse", "-q", "--verify", "HEAD"); err == nil {
		prev = strings.TrimSpace(string(b))
	}
	submodules := func() ([]byte, error) {
		if _, err := os.Lstat(dir + "/.gitmodules"); err != nil {
			return nil, nil
		}
		return git("submodule", "update", "--init", "--recursive", "--depth", "50")
	}
	rollback := func() {
		if prev == "" {
			return
		}
		step("rolling back to %.12s", prev)
		if b, err := git("reset", "-q", "--hard", prev); err != nil {
			out(b)
			return
		}
		if b, err := submodules(); err != nil {
			out(b)
		}
	}
	step("git reset --hard FETCH_HEAD")
	if b, err := git("reset", "-q", "--hard", "FETCH_HEAD"); err != nil {
		return fail("git reset", b, err)
	}
	if _, err := os.Lstat(dir + "/.gitmodules"); err == nil {
		step("git submodule update --init --recursive")
		if b, err := submodules(); err != nil {
			rollback()
			return fail("git submodule", b, err)
		} else {
			out(b)
		}
	}
	res := &GitDeployResult{}
	if b, err := git("log", "-1", "--format=%h%x00%s"); err == nil {
		h, s, _ := strings.Cut(strings.TrimSpace(string(b)), "\x00")
		res.Commit, res.Subject = h, s
		fmt.Fprintf(&log, "→ %s %s\n", h, s)
	}
	if cmds := strings.TrimSpace(strings.ReplaceAll(p.Commands, "\r", "")); cmds != "" {
		for _, l := range strings.Split(cmds, "\n") {
			if l = strings.TrimSpace(l); l != "" {
				step("%s", l)
			}
		}
		b, err := ownerRun(ctx, p.Owner, uid, gid, dir, env, 30*time.Minute, "bash", "-eo", "pipefail", "-c", cmds)
		out(b)
		if err != nil {
			// The files go back; what the commands did elsewhere (a
			// database migration) is theirs to undo.
			rollback()
			res.Log = clipLog(log.String())
			return res, fmt.Errorf("the commands failed (%s)\n%s", err, res.Log)
		}
	}
	res.Log = clipLog(log.String())
	return res, nil
}

func clipLog(s string) string {
	const max = 60 << 10
	if len(s) > max {
		return "…\n" + s[len(s)-max:]
	}
	return s
}
