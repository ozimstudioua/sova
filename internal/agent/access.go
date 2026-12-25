package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// Site owners' SSH access.
//
//	none   no login (password locked, no keys)
//	sftp   SFTP only, chrooted to /var/www/<owner> (which is root-owned),
//	       starting in data/www; no shell, no forwarding
//	shell  a normal bash login
//
// Owners with any access are in group sova-users, whose keys live in
// root-owned /etc/sova/ssh-keys/<owner>; sova-sftp members are confined.
const (
	sshDropIn     = "/etc/ssh/sshd_config.d/90-sova.conf"
	sshKeysDir    = "/etc/sova/ssh-keys"
	groupUsers    = "sova-users"
	groupSFTP     = "sova-sftp"
	ownerShell    = "/bin/bash"
	ownerNoLogin  = "/usr/sbin/nologin"
	maxKeysLength = 64 << 10
)

const sshConf = `# Managed by SOVA: SSH and SFTP for site owners.
Match Group ` + groupUsers + `
    AuthorizedKeysFile ` + sshKeysDir + `/%u
    PasswordAuthentication yes
    AllowAgentForwarding no
    X11Forwarding no

Match Group ` + groupSFTP + `
    ChrootDirectory %h
    ForceCommand internal-sftp -d /data/www -u 0022
    AllowTcpForwarding no
    PermitTunnel no
    PermitTTY no
`

type SSHAccessParams struct {
	Owner    string   `json:"owner"`
	Mode     string   `json:"mode"`     // none | sftp | shell
	Password string   `json:"password"` // set when not empty
	Keys     []string `json:"keys"`     // authorized keys (replaces the list)
	// PasswordHash: an existing crypt hash (moving from another server).
	PasswordHash string `json:"password_hash,omitempty"`
	// Unlock: let the password that was locked by "none" work again.
	Unlock bool `json:"unlock,omitempty"`
	// End: what is open may be more than the mode allows; end it.
	End bool `json:"end,omitempty"`
}

var keyCommentRe = regexp.MustCompile(`^[\x20-\x7e]{0,200}$`)

// NormalizeKeys parses public keys, dropping options; it rejects anything else.
func NormalizeKeys(keys []string) ([]string, error) {
	var out []string
	total := 0
	for _, k := range keys {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		pk, comment, opts, _, err := ssh.ParseAuthorizedKey([]byte(k))
		if err != nil || len(opts) > 0 {
			return nil, errors.New("invalid public key")
		}
		if !keyCommentRe.MatchString(comment) {
			comment = ""
		}
		line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pk)))
		if comment != "" {
			line += " " + comment
		}
		total += len(line)
		out = append(out, line)
	}
	if total > maxKeysLength || len(out) > 50 {
		return nil, errors.New("too many keys")
	}
	return out, nil
}

func ensureGroup(ctx context.Context, name string) error {
	if _, err := user.LookupGroup(name); err == nil {
		return nil
	}
	if out, err := run(ctx, time.Minute, "groupadd", "--system", name); err != nil {
		return fmt.Errorf("groupadd: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

// ensureSSHConfig installs the drop-in and checks sshd accepts it.
func ensureSSHConfig(ctx context.Context) error {
	for _, g := range []string{groupUsers, groupSFTP} {
		if err := ensureGroup(ctx, g); err != nil {
			return err
		}
	}
	// sshd reads authorized keys as the user: traversable, not listable.
	if err := os.MkdirAll(sshKeysDir, 0o711); err != nil {
		return err
	}
	if err := os.Chmod(sshKeysDir, 0o711); err != nil {
		return err
	}
	old, _ := os.ReadFile(sshDropIn)
	changed, err := writeIfChanged(sshDropIn, []byte(sshConf), 0o644)
	if err != nil || !changed {
		return err
	}
	if out, err := run(ctx, time.Minute, "sshd", "-t"); err != nil {
		if old != nil {
			_ = os.WriteFile(sshDropIn, old, 0o644)
			markOwn(sshDropIn)
		} else {
			_ = os.Remove(sshDropIn)
		}
		return fmt.Errorf("sshd rejected the configuration: %s", strings.TrimSpace(string(out)))
	}
	// Ubuntu names the unit ssh, others sshd.
	if _, err := run(ctx, time.Minute, "systemctl", "reload", "ssh"); err != nil {
		if out, err := run(ctx, time.Minute, "systemctl", "reload", "sshd"); err != nil {
			return fmt.Errorf("reload sshd: %s", strings.TrimSpace(string(out)))
		}
	}
	return nil
}

func setGroups(ctx context.Context, owner string, in map[string]bool) error {
	for g, want := range in {
		var out []byte
		var err error
		if want {
			out, err = run(ctx, time.Minute, "gpasswd", "-a", owner, g)
		} else {
			out, err = run(ctx, time.Minute, "gpasswd", "-d", owner, g)
			if err != nil && strings.Contains(string(out), "is not a member") {
				err = nil
			}
		}
		if err != nil {
			return fmt.Errorf("gpasswd: %s", strings.TrimSpace(string(out)))
		}
	}
	return nil
}

func handleSSHAccess(ctx context.Context, params json.RawMessage) (any, error) {
	var p SSHAccessParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if _, _, _, err := ownerAccount(p.Owner); err != nil {
		var none user.UnknownUserError
		if _, e := user.Lookup(p.Owner); p.Mode == "none" && ValidSysUser(p.Owner) && errors.As(e, &none) {
			return nil, nil // nobody to keep out
		}
		return nil, err
	}
	if KeptOwner(p.Owner) {
		return nil, errKeptOwner
	}
	if p.Mode != "none" && p.Mode != "sftp" && p.Mode != "shell" {
		return nil, errors.New("invalid access mode")
	}
	if p.Password != "" && (len(p.Password) < 10 || len(p.Password) > 128 || strings.ContainsAny(p.Password, ":\n\r\x00")) {
		return nil, errors.New("invalid password")
	}
	keys, err := NormalizeKeys(p.Keys)
	if err != nil {
		return nil, err
	}
	keyFile := sshKeysDir + "/" + p.Owner
	if p.Mode == "none" {
		return nil, closeAccess(ctx, p.Owner, keyFile)
	}
	if p.PasswordHash != "" {
		if err := setCryptHash(ctx, p.Owner, p.PasswordHash); err != nil {
			return nil, err
		}
	}
	if err := ensureSSHConfig(ctx); err != nil {
		return nil, err
	}

	// Keys first: root-owned file readable by sshd only.
	if len(keys) > 0 {
		if err := os.WriteFile(keyFile+".tmp", []byte(strings.Join(keys, "\n")+"\n"), 0o644); err != nil {
			return nil, err
		}
		if err := os.Chmod(keyFile+".tmp", 0o644); err != nil {
			return nil, err
		}
		if err := os.Rename(keyFile+".tmp", keyFile); err != nil {
			return nil, err
		}
	} else if err := os.Remove(keyFile); err != nil && !os.IsNotExist(err) {
		// The old keys would still let people in.
		return nil, fmt.Errorf("removing the SSH keys: %w", err)
	}
	if p.Password != "" {
		cmd := exec.CommandContext(ctx, "chpasswd")
		cmd.Stdin = strings.NewReader(p.Owner + ":" + p.Password + "\n")
		if out, err := cmd.CombinedOutput(); err != nil {
			return nil, fmt.Errorf("chpasswd: %s", strings.TrimSpace(string(out)))
		}
	}
	if p.Password != "" || p.PasswordHash != "" || (p.Unlock && hasPassword(p.Owner)) {
		if out, err := run(ctx, time.Minute, "usermod", "--unlock", p.Owner); err != nil {
			return nil, fmt.Errorf("usermod: %s", strings.TrimSpace(string(out)))
		}
	}
	hadShell := loginShell(p.Owner) != ownerNoLogin
	shell := ownerNoLogin
	if p.Mode == "shell" {
		shell = ownerShell
	}
	if out, err := run(ctx, time.Minute, "usermod", "--shell", shell, p.Owner); err != nil {
		return nil, fmt.Errorf("usermod: %s", strings.TrimSpace(string(out)))
	}
	if err := setGroups(ctx, p.Owner, map[string]bool{groupUsers: true, groupSFTP: p.Mode == "sftp"}); err != nil {
		return nil, err
	}
	if p.Mode == "sftp" && (hadShell || p.End) {
		// A command line that is open does not end by itself.
		return nil, endSessions(ctx, p.Owner)
	}
	return nil, nil
}

// closeAccess takes every way in over SSH away. All steps are tried, and an
// error in any of them is reported: the panel must not record as closed what
// may still be open.
func closeAccess(ctx context.Context, owner, keyFile string) error {
	var errs []error
	if out, err := run(ctx, time.Minute, "usermod", "--lock", "--shell", ownerNoLogin, owner); err != nil {
		errs = append(errs, fmt.Errorf("usermod: %s", strings.TrimSpace(string(out))))
	}
	if err := os.Remove(keyFile); err != nil && !os.IsNotExist(err) {
		errs = append(errs, fmt.Errorf("removing the SSH keys: %w", err))
	}
	// A server where nobody had access yet has no such groups.
	in := map[string]bool{}
	for _, g := range []string{groupUsers, groupSFTP} {
		if _, err := user.LookupGroup(g); err == nil {
			in[g] = false
		}
	}
	// The groups go last: in them the account is confined.
	if len(errs) == 0 {
		if err := setGroups(ctx, owner, in); err != nil {
			errs = append(errs, err)
		}
	}
	if err := endSessions(ctx, owner); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// sshdNames: OpenSSH 9.8 gave sessions a program of their own.
const sshdNames = "sshd|sshd-session"

// endSessions ends what the owner has open over SSH: the connections, and
// what was left running from them (a detached screen). PHP and cron jobs of
// the owner run elsewhere and stay.
func endSessions(ctx context.Context, owner string) error {
	// Fails when nobody is signed in, and where there is no logind; what
	// counts is checked below.
	_, _ = run(ctx, 30*time.Second, "loginctl", "terminate-user", owner)
	for try := 0; ; try++ {
		out, err := run(ctx, time.Minute, "pkill", "-KILL", "-u", owner, "-x", sshdNames)
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 {
			return nil // none left
		}
		if err != nil {
			return fmt.Errorf("ending the SSH sessions: %v %s", err, strings.TrimSpace(string(out)))
		}
		if try == 10 {
			return errors.New("the SSH sessions do not end")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// accountField is a field of the account's line in a file like /etc/passwd.
func accountField(file, name string, n int) string {
	raw, err := os.ReadFile(file)
	if err != nil {
		return ""
	}
	for _, l := range strings.Split(string(raw), "\n") {
		if f := strings.Split(l, ":"); f[0] == name && len(f) > n {
			return f[n]
		}
	}
	return ""
}

func loginShell(owner string) string { return accountField("/etc/passwd", owner, 6) }

// hasPassword: one was set, locked or not.
func hasPassword(owner string) bool {
	return ValidCryptHash(strings.TrimLeft(accountField("/etc/shadow", owner, 1), "!"))
}

// ---------------------------------------------------------------- cron

type CronJob struct {
	Schedule string `json:"schedule"`
	Command  string `json:"command"`
	Enabled  bool   `json:"enabled"`
	ID       int64  `json:"id"`
}

type CronParams struct {
	Owner string    `json:"owner"`
	Jobs  []CronJob `json:"jobs"`
}

var (
	cronFieldRe = regexp.MustCompile(`^[0-9A-Za-z*/,\-]{1,64}$`)
	cronSpecial = map[string]bool{"@reboot": true, "@yearly": true, "@annually": true, "@monthly": true, "@weekly": true, "@daily": true, "@midnight": true, "@hourly": true}
)

// cronFields: what the five fields may hold, and the names cron knows.
var cronFields = [5]struct {
	min, max int
	names    string // three letters each, from min on
}{{0, 59, ""}, {0, 23, ""}, {1, 31, ""}, {1, 12, "janfebmaraprmayjunjulaugsepoctnovdec"}, {0, 7, "sunmontuewedthufrisat"}}

// ValidCronSchedule reports whether cron takes the schedule and it can ever
// run: "61 * * * *" makes crontab refuse the owner's whole table.
func ValidCronSchedule(s string) bool {
	if !safeCronSchedule(s) {
		return false
	}
	if cronSpecial[s] {
		return true
	}
	for i, x := range strings.Fields(s) {
		for _, part := range strings.Split(x, ",") {
			if !validCronPart(i, part) {
				return false
			}
		}
	}
	return true
}

func validCronPart(field int, part string) bool {
	f := cronFields[field]
	value := func(v string) (int, bool) {
		if len(v) == 3 && f.names != "" {
			if n := strings.Index(f.names, strings.ToLower(v)); n >= 0 && n%3 == 0 {
				return f.min + n/3, true
			}
		}
		n, err := strconv.ParseUint(v, 10, 16)
		return int(n), err == nil && int(n) >= f.min && int(n) <= f.max
	}
	span, step, stepped := strings.Cut(part, "/")
	if stepped {
		if n, err := strconv.ParseUint(step, 10, 16); err != nil || n == 0 {
			return false
		}
	}
	if span == "*" {
		return true
	}
	from, to, ranged := strings.Cut(span, "-")
	a, ok := value(from)
	if !ranged {
		return ok && !stepped // cron has no "5/10"
	}
	b, ok2 := value(to)
	return ok && ok2 && a <= b
}

// safeCronSchedule: nothing in it can break out of its place in the crontab.
func safeCronSchedule(s string) bool {
	if cronSpecial[s] {
		return true
	}
	f := strings.Fields(s)
	if len(f) != 5 || strings.Join(f, " ") != s {
		return false
	}
	for _, x := range f {
		if !cronFieldRe.MatchString(x) {
			return false
		}
	}
	return true
}

func ValidCronCommand(c string) bool {
	if c == "" || len(c) > 2000 || strings.TrimSpace(c) != c {
		return false
	}
	for _, r := range c {
		if r < 0x20 && r != '\t' || r == 0x7f {
			return false
		}
	}
	return true
}

const crontabMark = "# Managed by SOVA"

// cronCommand is a job's command as the shell gets it. Many write "\%" as
// crontab files want it; it means a plain "%" here too.
func cronCommand(c string) string { return strings.ReplaceAll(c, `\%`, "%") }

// cronEscape spells a command for a crontab: there "%" ends the command,
// and a backslash before "%" or another backslash is taken away.
var cronEscape = strings.NewReplacer(`\`, `\\`, "%", `\%`)

// CronUnescape is the command of a crontab line as the shell gets it.
func CronUnescape(c string) string {
	return strings.NewReplacer(`\\`, `\`, `\%`, "%").Replace(c)
}

// RenderCrontab builds an owner's whole crontab.
func RenderCrontab(owner string, jobs []CronJob) string {
	var b strings.Builder
	b.WriteString(crontabMark + ": edit in the panel, changes here are overwritten.\n")
	b.WriteString("MAILTO=\"\"\nSHELL=/bin/bash\nPATH=/usr/local/bin:/usr/bin:/bin\n")
	fmt.Fprintf(&b, "HOME=%s/%s/data\n", WWWRoot, owner)
	for _, j := range jobs {
		cmd := cronEscape.Replace(cronCommand(j.Command))
		if !j.Enabled {
			fmt.Fprintf(&b, "# [disabled %d] %s %s\n", j.ID, j.Schedule, cmd)
			continue
		}
		fmt.Fprintf(&b, "# job %d\n%s %s\n", j.ID, j.Schedule, cmd)
	}
	return b.String()
}

func handleCronApply(ctx context.Context, params json.RawMessage) (any, error) {
	var p CronParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if _, _, _, err := ownerAccount(p.Owner); err != nil {
		return nil, err
	}
	if len(p.Jobs) > 200 {
		return nil, errors.New("too many jobs")
	}
	for _, j := range p.Jobs {
		// Not stricter: one odd job saved long ago must not block the others.
		if !safeCronSchedule(j.Schedule) || !ValidCronCommand(j.Command) {
			return nil, errors.New("invalid job")
		}
	}
	if KeptOwner(p.Owner) && foreignCrontab(ctx, p.Owner) {
		return nil, errors.New("this account has a crontab of its own, which the panel does not overwrite: move its jobs to the panel first (crontab -e)")
	}
	if len(p.Jobs) == 0 {
		out, err := run(ctx, time.Minute, "crontab", "-u", p.Owner, "-r")
		if err != nil && !strings.Contains(string(out), "no crontab") {
			return nil, fmt.Errorf("crontab: %s", strings.TrimSpace(string(out)))
		}
		return nil, nil
	}
	cmd := exec.CommandContext(ctx, "crontab", "-u", p.Owner, "-")
	cmd.Stdin = strings.NewReader(RenderCrontab(p.Owner, p.Jobs))
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("crontab: %s", strings.TrimSpace(string(out)))
	}
	return nil, nil
}

type CronRunParams struct {
	Owner   string `json:"owner"`
	Command string `json:"command"`
}

// handleCronRun runs a job now, as the owner, for at most a minute.
func handleCronRun(ctx context.Context, params json.RawMessage) (any, error) {
	var p CronRunParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	uid, gid, home, err := ownerAccount(p.Owner)
	if err != nil {
		return nil, err
	}
	if !ValidCronCommand(p.Command) {
		return nil, errors.New("invalid command")
	}
	// In the owner's slice, like the job from cron: under its limits, and
	// everything it starts ends with it.
	env := []string{"PATH=/usr/local/bin:/usr/bin:/bin", "LC_ALL=C.UTF-8", "HOME=" + home + "/data", "SHELL=/bin/bash", "USER=" + p.Owner, "LOGNAME=" + p.Owner}
	start := time.Now()
	out, runErr := ownerRun(ctx, p.Owner, uid, gid, home+"/data", env, time.Minute, "/bin/bash", "-c", cronCommand(p.Command))
	elapsed := time.Since(start)
	code := 0
	if runErr != nil {
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			code = ee.ExitCode()
		} else {
			code = -1
		}
	}
	return map[string]any{"output": string(out), "exit_code": code, "timed_out": runErr != nil && elapsed >= time.Minute, "ms": elapsed.Milliseconds()}, nil
}

type limitedBuffer struct {
	bytes.Buffer
	max       int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.Len(); room < len(p) {
		if room > 0 {
			b.Buffer.Write(p[:room])
		}
		b.truncated = true
		return len(p), nil
	}
	return b.Buffer.Write(p)
}

func (b *limitedBuffer) String() string {
	if b.truncated {
		return b.Buffer.String() + "\n…"
	}
	return b.Buffer.String()
}
