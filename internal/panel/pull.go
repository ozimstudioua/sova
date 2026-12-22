package panel

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"sova/internal/agent"
)

// Backup sources: other servers whose folders and databases a plan pulls
// over SSH into this server's storages.

type Source struct {
	ID     int64              `json:"id"`
	Name   string             `json:"name"`
	Config agent.BackupTarget `json:"config"`
	Used   int                `json:"used"`
	// MaxGB: a server that sends its copies itself may not take more; 0 is
	// no limit.
	MaxGB int64 `json:"max_gb"`
	// PublicKey is the public half of a stored private key, to put in the
	// other server's authorized_keys.
	PublicKey string `json:"public_key,omitempty"`
}

func (s *Server) source(id int64) (*Source, error) {
	var src Source
	var cfg string
	err := s.db.QueryRow(`SELECT id, name, config, (SELECT COUNT(*) FROM backup_plans WHERE source_id = backup_sources.id), max_gb FROM backup_sources WHERE id = ?`, id).
		Scan(&src.ID, &src.Name, &cfg, &src.Used, &src.MaxGB)
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(cfg), &src.Config)
	if src.Config.Type != linkSource {
		src.Config.Type = "ssh"
	}
	return &src, nil
}

func publicKeyOf(private string) string {
	if private == "" {
		return ""
	}
	signer, err := ssh.ParsePrivateKey([]byte(private))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
}

func (src Source) public() Source {
	if src.Config.Type == "ssh" {
		src.PublicKey = publicKeyOf(src.Config.Key)
	}
	for _, p := range []*string{&src.Config.Password, &src.Config.Key, &src.Config.DBPassword} {
		if *p != "" {
			*p = secretMask
		}
	}
	return src
}

func (s *Server) sources() []Source {
	rows, err := s.db.Query(`SELECT id FROM backup_sources ORDER BY name`)
	if err != nil {
		return nil
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	list := []Source{}
	for _, id := range ids {
		if src, err := s.source(id); err == nil {
			list = append(list, src.public())
		}
	}
	return list
}

// handleSourceKey makes a key pair for a new source: the private half goes
// back in the form (and is stored with the source), the public half is shown.
func (s *Server) handleSourceKey(w http.ResponseWriter, r *http.Request) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	blk, err := ssh.MarshalPrivateKey(priv, "sova-backup")
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	private := string(pem.EncodeToMemory(blk))
	pub := publicKeyOf(private) + " sova-backup"
	writeJSON(w, 200, map[string]string{"private_key": private, "public_key": pub})
}

func (s *Server) handleSourceSave(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name   string             `json:"name"`
		Config agent.BackupTarget `json:"config"`
		Trust  string             `json:"trust_host_key"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	c := agent.BackupTarget{Type: "ssh", Host: strings.TrimSpace(in.Config.Host), Port: in.Config.Port, User: strings.TrimSpace(in.Config.User),
		Password: in.Config.Password, Key: in.Config.Key, Sudo: in.Config.Sudo,
		DBUser: strings.TrimSpace(in.Config.DBUser), DBPassword: in.Config.DBPassword, DBHost: strings.TrimSpace(in.Config.DBHost), DBPort: in.Config.DBPort}
	if c.DBUser == "" {
		c.DBPassword, c.DBHost, c.DBPort = "", "", 0
	}
	if in.Name == "" || len(in.Name) > 80 || !hostRe.MatchString(c.Host) || c.Port < 0 || c.Port > 65535 || c.User == "" || len(c.User) > 64 {
		apiError(w, 400, "invalid_storage", "host")
		return
	}
	var id int64
	if v := r.PathValue("id"); v != "" {
		id, _ = strconv.ParseInt(v, 10, 64)
		old, err := s.source(id)
		if err != nil || old.Config.Type != "ssh" {
			apiError(w, 404, "not_found")
			return
		}
		for _, p := range []struct{ in, old *string }{{&c.Password, &old.Config.Password}, {&c.Key, &old.Config.Key}, {&c.DBPassword, &old.Config.DBPassword}} {
			if *p.in == secretMask {
				*p.in = *p.old
			}
		}
		if c.Host == old.Config.Host && c.Port == old.Config.Port {
			c.HostKey = old.Config.HostKey
		}
	}
	if in.Trust != "" {
		c.HostKey = in.Trust
	}
	if err := agent.ValidPullDBLogin(c); err != nil {
		apiError(w, 400, "invalid_storage", err.Error())
		return
	}
	var probe agent.PullProbe
	if err := s.agent.CallTimeout(r.Context(), 2*time.Minute, "pull.probe", c, &probe); err != nil {
		if key, ok := strings.CutPrefix(err.Error(), "unknown host key: "); ok {
			apiError(w, 409, "host_key_unknown", key)
			return
		}
		apiError(w, 400, "storage_failed", err.Error())
		return
	}
	b, _ := json.Marshal(c)
	u := userFrom(r)
	if id > 0 {
		_, _ = s.db.Exec(`UPDATE backup_sources SET name = ?, config = ? WHERE id = ?`, in.Name, string(b), id)
		s.audit(r, u, "backup.source_update", in.Name, true, c.User+"@"+c.Host)
	} else {
		res, err := s.db.Exec(`INSERT INTO backup_sources (name, config) VALUES (?,?)`, in.Name, string(b))
		if err != nil {
			apiError(w, 409, "name_taken", in.Name)
			return
		}
		id, _ = res.LastInsertId()
		s.audit(r, u, "backup.source_create", in.Name, true, c.User+"@"+c.Host)
	}
	writeJSON(w, 200, map[string]any{"id": id, "probe": probe})
}

func (s *Server) handleSourceDelete(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	src, err := s.source(id)
	if err != nil {
		apiError(w, 404, "not_found")
		return
	}
	if src.Used > 0 {
		apiError(w, 409, "source_in_use")
		return
	}
	_, _ = s.db.Exec(`DELETE FROM backup_sources WHERE id = ?`, id)
	s.audit(r, userFrom(r), "backup.source_delete", src.Name, true, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// handleSourceProbe lists what the other server has: folders and databases.
func (s *Server) handleSourceProbe(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	src, err := s.source(id)
	if err != nil {
		apiError(w, 404, "not_found")
		return
	}
	if src.Config.Type == linkSource {
		ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
		defer cancel()
		var l LinkList
		if err := linkAskFor(ctx, src.Config, linkRequest{Op: "list"}, &l); err != nil {
			apiError(w, 502, "backup_link_failed", err.Error())
			return
		}
		writeJSON(w, 200, l)
		return
	}
	var probe agent.PullProbe
	if err := s.agent.CallTimeout(r.Context(), 2*time.Minute, "pull.probe", src.Config, &probe); err != nil {
		apiError(w, 502, "storage_failed", err.Error())
		return
	}
	writeJSON(w, 200, probe)
}

// handleSourceSize measures folders on the other server.
func (s *Server) handleSourceSize(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	src, err := s.source(id)
	if err != nil {
		apiError(w, 404, "not_found")
		return
	}
	var in struct {
		Items    []string `json:"items"` // of a server with SOVA, as in a plan
		Paths    []string `json:"paths"`
		Excludes []string `json:"excludes"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	var sizes map[string]int64
	if src.Config.Type == linkSource {
		ctx, cancel := context.WithTimeout(r.Context(), 150*time.Second)
		defer cancel()
		if err := checkLinkPlan(&Plan{RemoteItems: in.Items, RemoteExcludes: in.Excludes}); err != nil {
			apiError(w, 400, "invalid_pull", err.Error())
			return
		}
		if err := linkAskFor(ctx, src.Config, linkRequest{Op: "size", Items: in.Items, Excludes: in.Excludes}, &sizes); err != nil {
			apiError(w, 502, "backup_link_failed", err.Error())
			return
		}
		writeJSON(w, 200, sizes)
		return
	}
	if err := s.agent.CallTimeout(r.Context(), 150*time.Second, "pull.size", agent.PullSizeParams{Target: src.Config, Paths: in.Paths, Excludes: in.Excludes}, &sizes); err != nil {
		apiError(w, 502, "storage_failed", err.Error())
		return
	}
	writeJSON(w, 200, sizes)
}

// ---- plans with a source

func lines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// checkRemotePlan validates what a plan pulls; it returns the cleaned lists.
func checkRemotePlan(p *Plan) error {
	if len(p.RemotePaths) == 0 && len(p.RemoteDBs) == 0 {
		return errors.New("nothing")
	}
	if len(p.RemotePaths) > 50 || len(p.RemoteExcludes) > 200 || len(p.RemoteDBs) > 500 {
		return errors.New("too many")
	}
	for i, d := range p.RemotePaths {
		d = strings.TrimSpace(d)
		if len(d) > 1 {
			d = strings.TrimRight(d, "/")
		}
		if !agent.ValidPullPath(d) {
			return fmt.Errorf("folder %q", d)
		}
		p.RemotePaths[i] = d
	}
	for _, e := range p.RemoteExcludes {
		if !agent.ValidPullExclude(e) {
			return fmt.Errorf("exclusion %q", e)
		}
	}
	for _, d := range p.RemoteDBs {
		if d == "all" {
			continue
		}
		eng, name, ok := strings.Cut(d, ":")
		if !ok || (eng != "mysql" && eng != "pgsql") || !agent.ValidPullDB(name) {
			return fmt.Errorf("database %q", d)
		}
	}
	return nil
}

// pullRun makes one run from the plan's source, item by item.
func (s *Server) pullRun(ctx context.Context, p *Plan, run string, inc agent.IncRepo, add func(BackupItem, error, agent.BackupItem), logf func(string, ...any)) error {
	src, err := s.source(*p.SourceID)
	if err != nil {
		return errors.New("the source server no longer exists")
	}
	if src.Config.Type == linkSource {
		return s.linkRun(ctx, p, src, inc, add, logf)
	}
	logf("pulling from %s (%s@%s)", src.Name, src.Config.User, src.Config.Host)
	for _, d := range p.RemotePaths {
		logf("folder %s", d)
		var it agent.BackupItem
		var err error
		if p.Incremental {
			err = s.agent.CallTimeout(ctx, 24*time.Hour, "backup.inc_pull_path", agent.IncPullParams{IncRepo: inc, Source: src.Config, Path: d, Excludes: p.RemoteExcludes}, &it)
		} else {
			err = s.agent.CallTimeout(ctx, 24*time.Hour, "pull.path", agent.PullPathParams{Run: run, Target: src.Config, Path: d, Excludes: p.RemoteExcludes}, &it)
		}
		add(BackupItem{Kind: "rdir", Domain: d}, err, it)
	}
	dbs := p.RemoteDBs
	if len(dbs) == 1 && dbs[0] == "all" {
		var probe agent.PullProbe
		if err := s.agent.CallTimeout(ctx, 2*time.Minute, "pull.probe", src.Config, &probe); err != nil {
			add(BackupItem{Kind: "rdb", DB: "*"}, err, agent.BackupItem{})
			dbs = nil
		} else {
			dbs = nil
			for _, x := range probe.DBs {
				dbs = append(dbs, x.Engine+":"+x.Name)
			}
		}
	}
	for _, d := range dbs {
		eng, name, _ := strings.Cut(d, ":")
		logf("database %s", name)
		var it agent.BackupItem
		var err error
		if p.Incremental {
			err = s.agent.CallTimeout(ctx, 12*time.Hour, "backup.inc_pull_db", agent.IncPullParams{IncRepo: inc, Source: src.Config, Engine: eng, Name: name}, &it)
		} else {
			err = s.agent.CallTimeout(ctx, 12*time.Hour, "pull.db", agent.PullDBParams{Run: run, Target: src.Config, Engine: eng, Name: name}, &it)
		}
		add(BackupItem{Kind: "rdb", Engine: eng, DB: name}, err, it)
	}
	return nil
}
