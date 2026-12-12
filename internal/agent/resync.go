package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// MigrateRsyncParams brings a moved site's files or a moved mail domain's
// mailboxes up to date from the old server, over SSH with the key the panel
// signs in there with. Paths here are made by the agent from names; the
// old server's path is checked to be a plain absolute path.
type MigrateRsyncParams struct {
	Host      string `json:"host"`
	Port      int    `json:"port"`
	User      string `json:"user"`
	Key       string `json:"key"`        // the panel's private key (PEM)
	KnownHost string `json:"known_host"` // the old server's host key, as in authorized_keys
	Kind      string `json:"kind"`       // site | mail
	// site: the folder under /var/www/<owner>/data/www
	Owner  string `json:"owner,omitempty"`
	Folder string `json:"folder,omitempty"`
	// mail: the domain under MailRoot
	Domain string `json:"domain,omitempty"`
	Src    string `json:"src"` // site folder / the domain's mail folder on the old server
	// mail: "mirror" makes each mailbox the same as there (before the
	// switch, while nobody reads mail here); "new" only adds letters not
	// here yet (after it, for mail that still reached the old server).
	MailMode string `json:"mail_mode,omitempty"`
}

var (
	rsyncSrcRe  = regexp.MustCompile(`^/[A-Za-z0-9._/@+-]+$`)
	sshUserRe   = regexp.MustCompile(`^[a-z_][a-z0-9_.-]{0,31}$`)
	knownHostRe = regexp.MustCompile(`^(ssh-ed25519|ssh-rsa|ecdsa-sha2-nistp(256|384|521)) [A-Za-z0-9+/=]+$`)
)

func (p *MigrateRsyncParams) validate() error {
	host := p.Host
	if net.ParseIP(host) == nil && !ValidDomain(host) {
		return errors.New("invalid host")
	}
	if p.Port < 1 || p.Port > 65535 || !sshUserRe.MatchString(p.User) {
		return errors.New("invalid SSH port or user")
	}
	if !knownHostRe.MatchString(p.KnownHost) || !strings.Contains(p.Key, "PRIVATE KEY") {
		return errors.New("invalid key")
	}
	if !rsyncSrcRe.MatchString(p.Src) || strings.Contains(p.Src, "..") || filepath.Clean(p.Src) != p.Src {
		return errors.New("invalid source path")
	}
	switch p.Kind {
	case "site":
		if !ValidSysUser(p.Owner) || p.Folder == "" || strings.ContainsAny(p.Folder, "/\x00") || p.Folder == "." || p.Folder == ".." {
			return errors.New("invalid site folder")
		}
	case "mail":
		if !ValidDomain(p.Domain) || (p.MailMode != "mirror" && p.MailMode != "new") {
			return errors.New("invalid mail domain or mode")
		}
	default:
		return errors.New("invalid kind")
	}
	return nil
}

func handleMigrateRsync(ctx context.Context, params json.RawMessage) (any, error) {
	var p MigrateRsyncParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if err := p.validate(); err != nil {
		return nil, err
	}
	if _, err := os.Stat("/usr/bin/rsync"); err != nil {
		if err := installQuietly(ctx, []string{"rsync"}); err != nil {
			return nil, fmt.Errorf("install rsync: %w", err)
		}
	}
	dir, err := os.MkdirTemp("", "sova-rsync-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	keyFile, khFile := dir+"/key", dir+"/known_hosts"
	if err := os.WriteFile(keyFile, []byte(strings.TrimSpace(p.Key)+"\n"), 0o600); err != nil {
		return nil, err
	}
	hostName := p.Host
	if p.Port != 22 || strings.Contains(p.Host, ":") {
		hostName = "[" + p.Host + "]:" + strconv.Itoa(p.Port)
	}
	if err := os.WriteFile(khFile, []byte(hostName+" "+p.KnownHost+"\n"), 0o600); err != nil {
		return nil, err
	}
	rsh := fmt.Sprintf("ssh -i %s -p %d -o IdentitiesOnly=yes -o BatchMode=yes -o StrictHostKeyChecking=yes -o UserKnownHostsFile=%s -o GlobalKnownHostsFile=/dev/null -o ConnectTimeout=20 -o ServerAliveInterval=30",
		keyFile, p.Port, khFile)
	remote := p.User + "@" + p.Host
	if strings.Contains(p.Host, ":") {
		remote = p.User + "@[" + p.Host + "]"
	}
	// --protect-args: the remote path is not split or expanded by its shell.
	base := []string{"--archive", "--hard-links", "--protect-args", "--no-owner", "--no-group", "--numeric-ids", "--stats", "-e", rsh}

	var log []string
	sync := func(args []string, src, dst string) error {
		all := append(append(append([]string{}, base...), args...), remote+":"+src, dst)
		out, err := run(ctx, 6*time.Hour, "rsync", all...)
		log = append(log, rsyncSummary(string(out)))
		if err != nil {
			// 24: files vanished while copying (a live site): not a failure.
			if strings.Contains(err.Error(), "exit status 24") {
				return nil
			}
			return fmt.Errorf("rsync: %s", lastLines(string(out), 3))
		}
		return nil
	}

	switch p.Kind {
	case "site":
		u, err := user.Lookup(p.Owner)
		if err != nil {
			return nil, errors.New("the site's owner is not on this server")
		}
		if uid, _ := strconv.Atoi(u.Uid); uid < 1000 {
			return nil, errors.New("not a site owner account")
		}
		dst := filepath.Join("/var/www", p.Owner, "data", "www", p.Folder)
		if fi, err := os.Lstat(dst); err != nil || !fi.IsDir() {
			return nil, errors.New("the site's folder is not here: move the site first")
		}
		// The same as there: changed files replaced, removed ones removed.
		if err := sync([]string{"--delete", "--chown=" + p.Owner + ":" + p.Owner}, p.Src+"/", dst+"/"); err != nil {
			return nil, err
		}
	case "mail":
		root := filepath.Join(MailRoot, p.Domain)
		boxes, err := os.ReadDir(root)
		if err != nil {
			return nil, errors.New("the mail domain is not here: move it first")
		}
		for _, b := range boxes {
			if !b.IsDir() || !mailLocalRe.MatchString(b.Name()) {
				continue
			}
			dst := filepath.Join(root, b.Name(), "Maildir")
			if _, err := os.Stat(dst); err != nil {
				continue
			}
			// Dovecot's own index files stay as they are here.
			args := []string{"--chown=" + mailUser + ":" + mailUser, "--exclude=dovecot*", "--exclude=maildirsize"}
			if p.MailMode == "mirror" {
				args = append(args, "--delete")
			} else {
				// Only letters not delivered here yet: new/ of every folder.
				args = append(args, "--ignore-existing", "--prune-empty-dirs", "--include=*/", "--include=new/**", "--include=**/new/**", "--exclude=*")
			}
			if err := sync(args, p.Src+"/"+b.Name()+"/.maildir/", dst+"/"); err != nil {
				return nil, fmt.Errorf("%s: %w", b.Name(), err)
			}
		}
	}
	return map[string]any{"log": strings.Join(log, "\n")}, nil
}

// rsyncSummary keeps the counts from rsync's statistics.
func rsyncSummary(out string) string {
	var keep []string
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "Number of regular files transferred") || strings.HasPrefix(l, "Number of deleted files") ||
			strings.HasPrefix(l, "Total transferred file size") {
			keep = append(keep, strings.TrimSpace(l))
		}
	}
	return strings.Join(keep, "; ")
}
