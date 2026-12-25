package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// catalog lists the services the panel knows about. Only units matching one
// of these patterns are ever shown or controlled.
var catalog = []struct {
	re        *regexp.Regexp
	name      func(m []string) string
	protected bool
}{
	{re: regexp.MustCompile(`^nginx$`), name: fixed("Nginx")},
	{re: regexp.MustCompile(`^apache2$`), name: fixed("Apache")},
	{re: regexp.MustCompile(`^php(\d+\.\d+)-fpm$`), name: func(m []string) string { return "PHP " + m[1] + " FPM" }},
	{re: regexp.MustCompile(`^mariadb$`), name: fixed("MariaDB")},
	{re: regexp.MustCompile(`^mysql$`), name: fixed("MySQL")},
	{re: regexp.MustCompile(`^postgresql(@[\w.-]+)?$`), name: fixed("PostgreSQL")},
	{re: regexp.MustCompile(`^redis-server$`), name: fixed("Redis")},
	{re: regexp.MustCompile(`^memcached$`), name: fixed("Memcached")},
	{re: regexp.MustCompile(`^pdns$`), name: fixed("PowerDNS")},
	{re: regexp.MustCompile(`^(named|bind9)$`), name: fixed("BIND")},
	{re: regexp.MustCompile(`^postfix$`), name: fixed("Postfix")},
	{re: regexp.MustCompile(`^dovecot$`), name: fixed("Dovecot")},
	{re: regexp.MustCompile(`^rspamd$`), name: fixed("Rspamd")},
	{re: regexp.MustCompile(`^unbound$`), name: fixed("Unbound")},
	{re: regexp.MustCompile(`^exim4$`), name: fixed("Exim")},
	{re: regexp.MustCompile(`^(proftpd|pure-ftpd|vsftpd)$`), name: func(m []string) string { return "FTP (" + m[1] + ")" }},
	{re: regexp.MustCompile(`^fail2ban$`), name: fixed("Fail2Ban")},
	{re: regexp.MustCompile(`^cron$`), name: fixed("Cron")},
	{re: regexp.MustCompile(`^docker$`), name: fixed("Docker")},
	{re: regexp.MustCompile(`^ssh$`), name: fixed("SSH"), protected: true},
	{re: regexp.MustCompile(`^sova-(agent|panel)$`), name: func(m []string) string { return "SOVA " + m[1] }, protected: true},
}

func fixed(s string) func([]string) string { return func([]string) string { return s } }

var allowedActions = map[string]bool{"start": true, "stop": true, "restart": true, "reload": true, "enable": true, "disable": true}

// protectedActions are what may be done to SSH and SOVA's own units: nothing
// that could lock the administrator out.
var protectedActions = map[string]bool{"restart": true, "reload": true}

func match(unit string) (name string, protected, ok bool) {
	base := strings.TrimSuffix(unit, ".service")
	for _, c := range catalog {
		if m := c.re.FindStringSubmatch(base); m != nil {
			return c.name(m), c.protected, true
		}
	}
	return "", false, false
}

func run(ctx context.Context, timeout time.Duration, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C", "SYSTEMD_PAGER="}
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	return out.Bytes(), err
}

// Unit files: listing them makes systemd read every unit file again,
// seconds of its time on a server with many sites, so the list is kept
// for a while. Loaded units are asked each time: that is quick.
var unitFiles struct {
	sync.Mutex
	out []byte
	at  time.Time
}

const unitFilesFor = 10 * time.Minute

func listUnitFiles(ctx context.Context, fresh bool) ([]byte, error) {
	unitFiles.Lock()
	defer unitFiles.Unlock()
	if !fresh && unitFiles.out != nil && time.Since(unitFiles.at) < unitFilesFor {
		return unitFiles.out, nil
	}
	out, err := run(ctx, 20*time.Second, "systemctl", "list-unit-files", "--type=service", "--no-legend", "--plain", "--no-pager")
	if err != nil {
		return nil, fmt.Errorf("systemctl: %v: %s", err, strings.TrimSpace(string(out)))
	}
	unitFiles.out, unitFiles.at = out, time.Now()
	return out, nil
}

// knownUnits returns the catalog units present on this machine; fresh
// reads the unit files anew.
func knownUnits(ctx context.Context, fresh bool) ([]string, error) {
	seen := map[string]bool{}
	files, err := listUnitFiles(ctx, fresh)
	if err != nil {
		return nil, err
	}
	loaded, err := run(ctx, 20*time.Second, "systemctl", "list-units", "--type=service", "--all", "--no-legend", "--plain", "--no-pager")
	if err != nil {
		return nil, fmt.Errorf("systemctl: %v: %s", err, strings.TrimSpace(string(loaded)))
	}
	for _, out := range [][]byte{files, loaded} {
		sc := bufio.NewScanner(bytes.NewReader(out))
		for sc.Scan() {
			f := strings.Fields(sc.Text())
			if len(f) == 0 || strings.HasSuffix(f[0], "@.service") {
				continue
			}
			if _, _, ok := match(f[0]); ok {
				seen[f[0]] = true
			}
		}
	}
	units := make([]string, 0, len(seen))
	for u := range seen {
		units = append(units, u)
	}
	sort.Strings(units)
	return units, nil
}

// ServiceListParams: Fresh reads the unit files anew (a service installed
// a moment ago shows at once).
type ServiceListParams struct {
	Fresh bool `json:"fresh,omitempty"`
}

func handleServiceList(ctx context.Context, params json.RawMessage) (any, error) {
	var p ServiceListParams
	if len(params) > 0 && string(params) != "null" {
		if err := decode(params, &p); err != nil {
			return nil, err
		}
	}
	units, err := knownUnits(ctx, p.Fresh)
	if err != nil {
		return nil, err
	}
	if len(units) == 0 {
		return []Service{}, nil
	}
	args := append([]string{"show", "--no-pager",
		"-p", "Id,Description,LoadState,ActiveState,SubState,UnitFileState,MainPID,MemoryCurrent,ActiveEnterTimestamp", "--"}, units...)
	out, err := run(ctx, 20*time.Second, "systemctl", args...)
	if err != nil {
		return nil, fmt.Errorf("systemctl show: %v", err)
	}
	var list []Service
	ids := map[string]bool{} // aliases (bind9 -> named) show the same unit twice
	for _, block := range strings.Split(strings.TrimSpace(string(out)), "\n\n") {
		kv := map[string]string{}
		for _, line := range strings.Split(block, "\n") {
			if k, v, ok := strings.Cut(line, "="); ok {
				kv[k] = v
			}
		}
		if kv["LoadState"] == "not-found" || kv["Id"] == "" || ids[kv["Id"]] {
			continue
		}
		ids[kv["Id"]] = true
		name, protected, ok := match(kv["Id"])
		if !ok {
			continue
		}
		s := Service{
			Unit: kv["Id"], Name: name, Description: kv["Description"],
			Active: kv["ActiveState"], Sub: kv["SubState"], Enabled: kv["UnitFileState"],
			Since: kv["ActiveEnterTimestamp"], Protected: protected,
		}
		s.MainPID, _ = strconv.Atoi(kv["MainPID"])
		if m, err := strconv.ParseUint(kv["MemoryCurrent"], 10, 64); err == nil && m < 1<<62 {
			s.MemoryBytes = m
		}
		list = append(list, s)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return list, nil
}

// Check tells why the panel does not do this to the service.
func (p ServiceActionParams) Check() error {
	_, err := p.check()
	return err
}

func (p ServiceActionParams) check() (unit string, err error) {
	if !allowedActions[p.Action] {
		return "", errors.New("action not allowed")
	}
	unit = p.Unit
	if !strings.HasSuffix(unit, ".service") {
		unit += ".service"
	}
	_, protected, ok := match(unit)
	if !ok {
		return "", errors.New("unknown service")
	}
	if protected && !protectedActions[p.Action] {
		return "", errors.New("this service can only be restarted or reloaded")
	}
	return unit, nil
}

func handleServiceAction(ctx context.Context, params json.RawMessage) (any, error) {
	var p ServiceActionParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	unit, err := p.check()
	if err != nil {
		return nil, err
	}
	units, err := knownUnits(ctx, true)
	if err != nil {
		return nil, err
	}
	found := false
	for _, u := range units {
		found = found || u == unit
	}
	if !found {
		return nil, errors.New("service is not installed")
	}
	if strings.HasPrefix(unit, "sova-") && p.Action == "restart" {
		// Restarting ourselves (or the panel that is waiting on us) must not
		// cut the answer off: do it a moment later, detached from this call.
		go func() {
			time.Sleep(500 * time.Millisecond)
			_, _ = run(context.Background(), 60*time.Second, "systemctl", "restart", "--no-block", "--", unit)
		}()
		return map[string]string{"status": "scheduled"}, nil
	}
	out, err := run(ctx, 90*time.Second, "systemctl", p.Action, "--", unit)
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return nil, errors.New(msg)
	}
	return map[string]string{"status": "done"}, nil
}

// RebootParams deliberately accepts no command, unit or delay from the caller.
type RebootParams struct {
	Confirm bool `json:"confirm"`
}

func handleSystemReboot(ctx context.Context, params json.RawMessage) (any, error) {
	var in RebootParams
	if err := decode(params, &in); err != nil {
		return nil, err
	}
	if !in.Confirm {
		return nil, errors.New("reboot requires confirmation")
	}
	if updateRunning(ctx) {
		return nil, errors.New("SOVA update in progress")
	}
	// Leave time for the panel to log and acknowledge the request. The fixed
	// unit name prevents scheduling a second reboot while the timer is armed.
	out, err := run(ctx, 10*time.Second, "systemd-run", "--quiet", "--collect", "--unit=sova-reboot",
		"--on-active=5s", "--timer-property=AccuracySec=100ms", "/usr/bin/systemctl", "reboot")
	if err != nil {
		return nil, fmt.Errorf("scheduling reboot: %w %s", err, strings.TrimSpace(string(out)))
	}
	return nil, nil
}
