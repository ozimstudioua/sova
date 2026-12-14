package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
)

// A kept owner signs in as before the panel: with the keys of their own
// ~/.ssh/authorized_keys and the account's password. The panel shows both and
// changes them in place; the shell, the groups and sshd's settings stay.

type KeptAccess struct {
	Shell    bool     `json:"shell"`    // can sign in at all
	Password bool     `json:"password"` // one is set and not locked
	Keys     []string `json:"keys"`     // lines of authorized_keys, with their options
}

type KeptAccessParams struct {
	Owner    string   `json:"owner"`
	Set      bool     `json:"set"` // false: only read
	Password string   `json:"password,omitempty"`
	Keys     []string `json:"keys,omitempty"`
}

const readKeys = `cd "$1" || exit 1; [ -e .ssh/authorized_keys ] || exit 0; [ -f .ssh/authorized_keys ] || exit 1; exec head -c 262144 .ssh/authorized_keys`

// Everything is done as the owner, whose folder it is; a link there leads
// only where they could write themselves.
const writeKeys = `set -e; umask 077; cd "$1"; mkdir -p .ssh; cat > .ssh/authorized_keys.sova; chmod 600 .ssh/authorized_keys.sova; mv -f .ssh/authorized_keys.sova .ssh/authorized_keys`

func authorizedLines(file string) []string {
	out := []string{}
	for _, l := range strings.Split(file, "\n") {
		if l = strings.TrimSpace(l); l != "" && l[0] != '#' {
			out = append(out, l)
		}
	}
	return out
}

// mergeKeys gives the file with exactly the wanted keys. Lines that stay are
// not touched, options and comments included; new ones are plain keys.
func mergeKeys(file string, want []string) (string, error) {
	var keep, add []string
	have := authorizedLines(file)
	for _, k := range want {
		if k = strings.TrimSpace(k); k == "" {
			continue
		}
		if slices.Contains(have, k) {
			keep = append(keep, k)
		} else {
			add = append(add, k)
		}
	}
	add, err := NormalizeKeys(add)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, l := range strings.Split(strings.TrimRight(file, "\n"), "\n") {
		if x := strings.TrimSpace(l); x == "" || x[0] == '#' || slices.Contains(keep, x) {
			b.WriteString(l + "\n")
		}
	}
	for _, k := range add {
		b.WriteString(k + "\n")
	}
	return strings.TrimLeft(b.String(), "\n"), nil
}

func handleKeptAccess(ctx context.Context, params json.RawMessage) (any, error) {
	var p KeptAccessParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	uid, gid, home, err := ownerAccount(p.Owner)
	if err != nil {
		return nil, err
	}
	if !KeptOwner(p.Owner) {
		return nil, errors.New("not an account from before the panel")
	}
	if p.Password != "" && (len(p.Password) < 10 || len(p.Password) > 128 || strings.ContainsAny(p.Password, ":\n\r\x00")) {
		return nil, errors.New("invalid password")
	}
	su := &sysUser{Name: p.Owner, UID: uid, GID: gid}
	home += "/data"
	raw, err := asUser(ctx, su, nil, "sh", "-c", readKeys, "sh", home)
	if err != nil {
		return nil, fmt.Errorf("read the SSH keys: %s", strings.TrimSpace(string(raw)))
	}
	if len(raw) >= 256<<10 {
		return nil, errors.New("authorized_keys is too large: change it on the server")
	}
	file := string(raw)
	if p.Set {
		merged, err := mergeKeys(file, p.Keys)
		if err != nil {
			return nil, err
		}
		if strings.Join(authorizedLines(merged), "\n") != strings.Join(authorizedLines(file), "\n") {
			if out, err := asUser(ctx, su, []byte(merged), "sh", "-c", writeKeys, "sh", home); err != nil {
				return nil, fmt.Errorf("write the SSH keys: %s", strings.TrimSpace(string(out)))
			}
			file = merged
		}
		if p.Password != "" {
			cmd := exec.CommandContext(ctx, "chpasswd")
			cmd.Stdin = strings.NewReader(p.Owner + ":" + p.Password + "\n")
			if out, err := cmd.CombinedOutput(); err != nil {
				return nil, fmt.Errorf("chpasswd: %s", strings.TrimSpace(string(out)))
			}
		}
	}
	shell := loginShell(p.Owner)
	return KeptAccess{
		Shell:    !strings.HasSuffix(shell, "/nologin") && !strings.HasSuffix(shell, "/false"),
		Password: ValidCryptHash(accountField("/etc/shadow", p.Owner, 1)),
		Keys:     authorizedLines(file),
	}, nil
}
