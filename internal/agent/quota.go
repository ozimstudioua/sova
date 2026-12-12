package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Disk use for hosting plans: measured with du; enforced by the panel, and
// by filesystem quotas too when the filesystem has them turned on.

type DiskUsageParams struct {
	Owners      []string `json:"owners"`
	MailDomains []string `json:"mail_domains"`
}

type DiskUsage struct {
	Owners      map[string]int64 `json:"owners"`
	MailDomains map[string]int64 `json:"mail_domains"`
}

func duBytes(ctx context.Context, path string) (int64, bool) {
	if _, err := os.Lstat(path); err != nil {
		return 0, false
	}
	out, err := run(ctx, 20*time.Minute, "du", "-s", "-B1", "--one-file-system", "--", path)
	if err != nil && len(out) == 0 {
		return 0, false
	}
	// du still prints a total when some files vanish while it runs.
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if f := strings.Fields(l); len(f) >= 2 && strings.HasSuffix(l, path) {
			n, err := strconv.ParseInt(f[0], 10, 64)
			return n, err == nil
		}
	}
	return 0, false
}

func handleDiskUsage(ctx context.Context, params json.RawMessage) (any, error) {
	var p DiskUsageParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	out := DiskUsage{Owners: map[string]int64{}, MailDomains: map[string]int64{}}
	for _, o := range p.Owners {
		if _, _, home, err := ownerAccount(o); err == nil {
			if n, ok := duBytes(ctx, home); ok {
				out.Owners[o] = n
			}
		}
	}
	for _, d := range p.MailDomains {
		if ValidDomain(d) {
			if n, ok := duBytes(ctx, MailRoot+"/"+d); ok {
				out.MailDomains[d] = n
			}
		}
	}
	return out, nil
}

type QuotaStatus struct {
	Tools   bool   `json:"tools"`   // the quota package is installed
	Enabled bool   `json:"enabled"` // user quotas are on for the sites' filesystem
	Mount   string `json:"mount"`
}

// sitesMount is the mount point of the filesystem holding /var/www.
func sitesMount(ctx context.Context) string {
	out, err := run(ctx, 10*time.Second, "findmnt", "-n", "-o", "TARGET", "--target", WWWRoot)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func quotaStatus(ctx context.Context) QuotaStatus {
	var st QuotaStatus
	if _, err := os.Stat("/usr/sbin/setquota"); err != nil {
		return st
	}
	st.Tools = true
	st.Mount = sitesMount(ctx)
	if st.Mount == "" {
		return st
	}
	out, _ := run(ctx, 10*time.Second, "quotaon", "-p", "-u", st.Mount)
	st.Enabled = strings.Contains(string(out), " is on")
	return st
}

func handleQuotaStatus(ctx context.Context, _ json.RawMessage) (any, error) {
	return quotaStatus(ctx), nil
}

type QuotaSetParams struct {
	Owner string `json:"owner"`
	MB    int    `json:"mb"` // 0: no limit
}

func handleQuotaSet(ctx context.Context, params json.RawMessage) (any, error) {
	var p QuotaSetParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if _, _, _, err := ownerAccount(p.Owner); err != nil {
		return nil, err
	}
	if p.MB < 0 || p.MB > 100<<20 {
		return nil, errors.New("invalid quota")
	}
	st := quotaStatus(ctx)
	if !st.Enabled {
		return nil, errors.New("filesystem quotas are off")
	}
	kb := strconv.Itoa(p.MB * 1024)
	// Soft limit 0: one hard limit, as the plan says.
	if out, err := run(ctx, 30*time.Second, "setquota", "-u", p.Owner, "0", kb, "0", "0", st.Mount); err != nil {
		return nil, fmt.Errorf("setquota: %s", strings.TrimSpace(string(out)))
	}
	return nil, nil
}
