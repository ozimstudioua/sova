package panel

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"sova/internal/agent"
	"sova/internal/buildinfo"
)

// The server that is copied. An administrator makes a key here and gives it
// to the backup server's panel, which then connects by itself, sees what there
// is and takes copies. The key gives nothing else: no commands, no changes. To
// put something back the backup server can only ask; an administrator here
// says yes.
//
// Both sides prove they know the key's secret over the very connection they
// speak on (the proof covers the TLS session's own key), so the secret never
// travels, nobody can stand between, and the panel's certificate may be
// renewed as usual.

const (
	backupKeyPrefix = "sova_backup."
	linkProto       = "sova-backup"
	linkLabel       = "EXPORTER-sova-backup-link"
	askTTL          = 24 * time.Hour
)

type backupKey struct {
	Addr   string `json:"a"` // host:port
	ID     int64  `json:"i"`
	Secret string `json:"s"`
}

func (k backupKey) String() string {
	b, _ := json.Marshal(k)
	return backupKeyPrefix + base64.RawURLEncoding.EncodeToString(b)
}

func parseBackupKey(v string) (*backupKey, error) {
	v, ok := strings.CutPrefix(strings.TrimSpace(v), backupKeyPrefix)
	b, err := base64.RawURLEncoding.DecodeString(v)
	var k backupKey
	if !ok || err != nil || json.Unmarshal(b, &k) != nil || k.ID < 1 || len(k.Secret) < 32 || len(k.Secret) > 100 {
		return nil, errors.New("bad key")
	}
	if _, _, err := net.SplitHostPort(k.Addr); err != nil {
		return nil, errors.New("bad key")
	}
	return &k, nil
}

func secretHash(secret string) string {
	h := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(h[:])
}

// linkProof: who ("client" or "server") knows the secret on this connection.
func linkProof(secretHash, who string, id int64, session []byte) string {
	m := hmac.New(sha256.New, []byte(secretHash))
	m.Write([]byte(who + "\n" + strconv.FormatInt(id, 10) + "\n"))
	m.Write(session)
	return hex.EncodeToString(m.Sum(nil))
}

func linkSession(cs *tls.ConnectionState) ([]byte, error) {
	if cs == nil || cs.Version < tls.VersionTLS13 {
		return nil, errors.New("TLS 1.3 is needed")
	}
	return cs.ExportKeyingMaterial(linkLabel, nil, 32)
}

type BackupKeyInfo struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	CreatedAt  int64  `json:"created_at"`
	LastUsedAt int64  `json:"last_used_at"`
	LastCopyAt int64  `json:"last_copy_at"`
	LastIP     string `json:"last_ip"`
	// Paths: folders that may be copied, with all that is in them. Sites,
	// databases and mail always may.
	Paths []string `json:"paths"`
	// Excludes: what is never given, in folders and sites.
	Excludes []string `json:"excludes"`
}

func (s *Server) backupKeys() []BackupKeyInfo {
	list := []BackupKeyInfo{}
	rows, err := s.db.Query(`SELECT id, name, created_at, last_used_at, last_copy_at, last_ip, paths, excludes FROM backup_keys ORDER BY id`)
	_ = eachRow(rows, err, func() error {
		var k BackupKeyInfo
		var paths, excludes string
		err := rows.Scan(&k.ID, &k.Name, &k.CreatedAt, &k.LastUsedAt, &k.LastCopyAt, &k.LastIP, &paths, &excludes)
		k.Paths, k.Excludes = nonNil(lines(paths)), nonNil(lines(excludes))
		list = append(list, k)
		return err
	})
	return list
}

type backupKeyForm struct {
	Name     string   `json:"name"`
	Paths    []string `json:"paths"`
	Excludes []string `json:"excludes"`
}

func readKeyForm(w http.ResponseWriter, r *http.Request) (in backupKeyForm, ok bool) {
	if !readJSON(w, r, &in) {
		return in, false
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len(in.Name) > 80 {
		apiError(w, 400, "invalid_storage", "name")
		return in, false
	}
	var paths []string
	for _, p := range in.Paths {
		if strings.TrimSpace(p) == "" {
			continue
		}
		dir, err := agent.CleanBackupDir(p)
		if err != nil || len(paths) >= 100 {
			apiError(w, 400, "backup_key_folder", clip(p, 100))
			return in, false
		}
		if !slices.Contains(paths, dir) {
			paths = append(paths, dir)
		}
	}
	in.Paths = paths
	in.Excludes = lines(strings.Join(in.Excludes, "\n"))
	for _, e := range in.Excludes {
		if !agent.ValidPullExclude(e) || len(in.Excludes) > 200 {
			apiError(w, 400, "invalid_pull", fmt.Sprintf("exclusion %q", clip(e, 100)))
			return in, false
		}
	}
	return in, true
}

// keyAllows: the administrator here let the key have this folder.
func (s *Server) keyAllows(key int64, dir string) bool {
	var paths string
	if clean, err := agent.CleanBackupDir(dir); err != nil || clean != dir || s.db.QueryRow(`SELECT paths FROM backup_keys WHERE id = ?`, key).Scan(&paths) != nil {
		return false
	}
	return slices.ContainsFunc(lines(paths), func(p string) bool { return agent.InDir(dir, p) })
}

func (s *Server) handleBackupKeyUpdate(w http.ResponseWriter, r *http.Request) {
	in, ok := readKeyForm(w, r)
	if !ok {
		return
	}
	res, err := s.db.Exec(`UPDATE backup_keys SET name = ?, paths = ?, excludes = ? WHERE id = ?`, in.Name, strings.Join(in.Paths, "\n"), strings.Join(in.Excludes, "\n"), pathID(r, "id"))
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	if n, _ := res.RowsAffected(); n != 1 {
		apiError(w, 404, "not_found")
		return
	}
	s.audit(r, userFrom(r), "backup.key_update", in.Name, true, strings.Join(in.Paths, ", "))
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleBackupKeyCreate(w http.ResponseWriter, r *http.Request) {
	in, ok := readKeyForm(w, r)
	if !ok {
		return
	}
	if s.cfg.InsecureHTTP {
		apiError(w, 409, "migrate_needs_tls")
		return
	}
	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	k := backupKey{Secret: base64.RawURLEncoding.EncodeToString(raw)}
	res, err := s.db.Exec(`INSERT INTO backup_keys (name, secret, paths, excludes) VALUES (?,?,?,?)`, in.Name, secretHash(k.Secret), strings.Join(in.Paths, "\n"), strings.Join(in.Excludes, "\n"))
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	k.ID, _ = res.LastInsertId()
	// Always the panel's own port: a proxy in front would break the proof.
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	k.Addr = net.JoinHostPort(strings.Trim(host, "[]"), strconv.Itoa(s.panelPort()))
	s.audit(r, userFrom(r), "backup.key_create", in.Name, true, strings.Join(in.Paths, ", "))
	writeJSON(w, 201, map[string]any{"id": k.ID, "key": k.String(), "address": k.Addr})
}

func (s *Server) handleBackupKeyDelete(w http.ResponseWriter, r *http.Request) {
	id := pathID(r, "id")
	var name string
	if err := s.db.QueryRow(`DELETE FROM backup_keys WHERE id = ? RETURNING name`, id).Scan(&name); err != nil {
		apiError(w, 404, "not_found")
		return
	}
	s.linked.cut(id)
	s.audit(r, userFrom(r), "backup.key_revoke", name, true, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// linkedConns are the connections open by each key, to cut when it is revoked,
// and whose turn it is: one copy or restore of a key at a time.
type linkedConns struct {
	mu   sync.Mutex
	next int
	open map[int64]map[int]context.CancelFunc
	busy map[int64]bool
}

func (l *linkedConns) add(key int64, cancel context.CancelFunc) (done func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.open == nil {
		l.open, l.busy = map[int64]map[int]context.CancelFunc{}, map[int64]bool{}
	}
	if l.open[key] == nil {
		l.open[key] = map[int]context.CancelFunc{}
	}
	l.next++
	n := l.next
	l.open[key][n] = cancel
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if delete(l.open[key], n); len(l.open[key]) == 0 {
			delete(l.open, key)
		}
		cancel()
	}
}

func (l *linkedConns) count(key int64) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.open[key])
}

func (l *linkedConns) cut(key int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, cancel := range l.open[key] {
		cancel()
	}
}

// turn waits for the key's work before to end: a connection that broke takes
// a moment to be noticed.
func (l *linkedConns) turn(ctx context.Context, key int64) (func(), error) {
	for i := 0; ; i++ {
		l.mu.Lock()
		if !l.busy[key] {
			l.busy[key] = true
			l.mu.Unlock()
			return func() {
				l.mu.Lock()
				delete(l.busy, key)
				l.mu.Unlock()
			}, nil
		}
		l.mu.Unlock()
		if i > 240 {
			return nil, errors.New("another copy is being taken with this key")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

const linkConnsMax = 8

// handleBackupLink lets a backup server in by a key and does the one thing it
// asks for on this connection.
func (s *Server) handleBackupLink(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if blocked, _ := s.exportLimit.Blocked(limitKey(ip)); blocked {
		apiError(w, http.StatusTooManyRequests, "too_many_attempts")
		return
	}
	session, err := linkSession(r.TLS)
	if err != nil || r.Header.Get("Upgrade") != linkProto {
		apiError(w, 400, "backup_link_direct")
		return
	}
	id, _ := strconv.ParseInt(r.Header.Get("X-Sova-Key"), 10, 64)
	var secret, name string
	err = s.db.QueryRow(`SELECT secret, name FROM backup_keys WHERE id = ?`, id).Scan(&secret, &name)
	if err != nil || !hmac.Equal([]byte(r.Header.Get("X-Sova-Proof")), []byte(linkProof(secret, "client", id, session))) {
		s.exportLimit.Fail(limitKey(ip))
		if err == nil {
			s.audit(r, nil, "backup.key_access", name, false, "bad key")
		}
		apiError(w, 401, "unauthorized")
		return
	}
	if s.linked.count(id) >= linkConnsMax {
		apiError(w, http.StatusTooManyRequests, "too_many_attempts")
		return
	}
	_, _ = s.db.Exec(`UPDATE backup_keys SET last_used_at = unixepoch(), last_ip = ? WHERE id = ?`, ip, id)
	conn, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		apiError(w, 400, "backup_link_direct")
		return
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(time.Minute))
	_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + linkProto + "\r\nX-Sova-Proof: " + linkProof(secret, "server", id, session) + "\r\n\r\n")
	if rw.Flush() != nil {
		return
	}
	line, err := readLinkLine(rw.Reader)
	if err != nil {
		return
	}
	var req linkRequest
	if json.Unmarshal(line, &req) != nil {
		return
	}
	_ = conn.SetDeadline(time.Time{})
	parent := s.ctx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 24*time.Hour)
	defer s.linked.add(id, cancel)()
	defer context.AfterFunc(ctx, func() { conn.Close() })()

	if req.Op == "data" {
		s.linkData(ctx, bufConn{conn, rw.Reader}, req.Link)
		return
	}
	// The other side only waits now: its end of the line is the end of this.
	go func() {
		_, _ = rw.Reader.ReadByte()
		cancel()
	}()
	data, err := s.linkDo(ctx, id, name, &req)
	_ = conn.SetWriteDeadline(time.Now().Add(time.Minute))
	writeLinkAnswer(conn, data, err)
}

func writeLinkAnswer(w io.Writer, data any, err error) {
	resp := agent.Response{OK: err == nil}
	if err != nil {
		resp.Error = err.Error()
	} else {
		resp.Data, _ = json.Marshal(data)
	}
	b, _ := json.Marshal(resp)
	_, _ = w.Write(append(b, '\n'))
}

const linkLineMax = 8 << 20

func readLinkLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		part, err := r.ReadSlice('\n')
		if line = append(line, part...); len(line) > linkLineMax {
			return nil, errors.New("the answer is too long")
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return line, err
	}
}

type bufConn struct {
	net.Conn
	r *bufio.Reader
}

func (c bufConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// linkRequest is what the backup server asks for.
type linkRequest struct {
	Op string `json:"op"` // list | data | copy | ask | asks | unask | restore
	// data, copy, restore: the connection the files go over
	Link string `json:"link,omitempty"`
	// copy, ask
	Kind   string `json:"kind,omitempty"` // site | db | mail | dir (Name is its path)
	Engine string `json:"engine,omitempty"`
	Name   string `json:"name,omitempty"`
	// copy of a folder or a site, size: what to leave out
	Excludes []string `json:"excludes,omitempty"`
	// copy, restore: the repository and what opens it
	Repo     string `json:"repo,omitempty"`
	Password string `json:"password,omitempty"`
	Snap     string `json:"snap,omitempty"`
	// ask, unask, restore
	Ref    string   `json:"ref,omitempty"`
	Refs   []string `json:"refs,omitempty"`
	MadeAt int64    `json:"made_at,omitempty"`
	Size   int64    `json:"size,omitempty"`
	// ask: the copy was made with exclusions
	Partial bool `json:"partial,omitempty"`
	// size: what to measure, as in a plan
	Items []string `json:"items,omitempty"`
}

// LinkList is what there is to copy on a server.
type LinkList struct {
	Host    string       `json:"host"`
	Version string       `json:"version"`
	Sites   []LinkedItem `json:"sites"`
	DBs     []LinkedItem `json:"dbs"`
	Mail    []LinkedItem `json:"mail"`
	Dirs    []LinkedItem `json:"dirs"` // those the key allows
	// Excludes: what the key never gives. nil: a panel that does not know
	// exclusions, and copies sites whole.
	Excludes []string `json:"excludes"`
}

type LinkedItem struct {
	Name   string `json:"name"`
	Engine string `json:"engine,omitempty"`
	Owner  string `json:"owner,omitempty"`
}

func (s *Server) linkList(key int64) (*LinkList, error) {
	host, _ := os.Hostname()
	l := &LinkList{Host: host, Version: buildinfo.Version, Sites: []LinkedItem{}, DBs: []LinkedItem{}, Mail: []LinkedItem{}, Dirs: []LinkedItem{}}
	var paths, excludes string
	if err := s.db.QueryRow(`SELECT paths, excludes FROM backup_keys WHERE id = ?`, key).Scan(&paths, &excludes); err != nil {
		return nil, err
	}
	l.Excludes = nonNil(lines(excludes))
	for _, p := range lines(paths) {
		l.Dirs = append(l.Dirs, LinkedItem{Name: p})
	}
	for _, x := range []struct {
		to *[]LinkedItem
		q  string
	}{
		{&l.Sites, `SELECT s.domain, '', u.name FROM sites s JOIN sysusers u ON u.id = s.sysuser_id WHERE s.status != 'deleting' ORDER BY s.domain`},
		{&l.DBs, `SELECT name, engine, '' FROM databases WHERE trashed = 0 ORDER BY engine, name`},
		{&l.Mail, `SELECT name, '', '' FROM mail_domains ORDER BY name`},
	} {
		rows, err := s.db.Query(x.q)
		if err := eachRow(rows, err, func() error {
			var it LinkedItem
			err := rows.Scan(&it.Name, &it.Engine, &it.Owner)
			*x.to = append(*x.to, it)
			return err
		}); err != nil {
			return nil, err
		}
	}
	return l, nil
}

// linkData carries bytes between the backup server and the agent here.
func (s *Server) linkData(ctx context.Context, conn net.Conn, id string) {
	local, err := s.agent.Link(ctx, id)
	writeLinkAnswer(conn, nil, err)
	if err != nil {
		return
	}
	pipeBoth(ctx, conn, local)
}

func pipeBoth(ctx context.Context, a, b net.Conn) {
	end := func() { a.Close(); b.Close() }
	defer context.AfterFunc(ctx, end)()
	var wg sync.WaitGroup
	for _, x := range [][2]net.Conn{{a, b}, {b, a}} {
		wg.Go(func() {
			_, _ = io.CopyBuffer(struct{ io.Writer }{x[0]}, struct{ io.Reader }{x[1]}, make([]byte, 256<<10))
			end()
		})
	}
	wg.Wait()
}

var (
	errNotHere    = errors.New("there is no such thing on the server")
	errNotAllowed = errors.New("the key does not allow this folder: add it to the key on that server")
)

func (s *Server) linkDo(ctx context.Context, key int64, keyName string, q *linkRequest) (any, error) {
	link := agent.BackupTarget{Type: "link", Path: q.Link}
	switch q.Op {
	case "list":
		return s.linkList(key)
	case "size":
		return s.linkSizes(ctx, key, q)
	case "copy":
		done, err := s.linked.turn(ctx, key)
		if err != nil {
			return nil, err
		}
		defer done()
		inc := agent.IncRepo{Repo: q.Repo, Target: link, Password: q.Password}
		call, params, err := s.linkCopy(key, q, inc)
		if err != nil {
			return nil, err
		}
		var it agent.BackupItem
		if err := s.agent.CallTimeout(ctx, 24*time.Hour, call, params, &it); err != nil {
			return nil, err
		}
		_, _ = s.db.Exec(`UPDATE backup_keys SET last_copy_at = unixepoch() WHERE id = ?`, key)
		return it, nil
	case "ask":
		return s.linkAsk(key, keyName, q)
	case "asks":
		return s.linkAsks(key, q.Refs)
	case "unask":
		_, err := s.db.Exec(`DELETE FROM restore_asks WHERE ref = ? AND key_id = ? AND status IN ('waiting','approved')`, q.Ref, key)
		return nil, err
	case "restore":
		done, err := s.linked.turn(ctx, key)
		if err != nil {
			return nil, err
		}
		defer done()
		return s.linkRestore(ctx, key, q, link)
	}
	return nil, errors.New("this server's panel does not know how: update it")
}

// linkExcludes: what the backup server leaves out and what the key never gives.
func (s *Server) linkExcludes(key int64, asked []string) ([]string, error) {
	var own string
	if err := s.db.QueryRow(`SELECT excludes FROM backup_keys WHERE id = ?`, key).Scan(&own); err != nil {
		return nil, err
	}
	return append(lines(own), asked...), nil
}

// linkSizes measures sites and folders, by the names they have in a plan.
func (s *Server) linkSizes(ctx context.Context, key int64, q *linkRequest) (map[string]int64, error) {
	l, err := s.linkList(key)
	if err != nil {
		return nil, err
	}
	excludes, err := s.linkExcludes(key, q.Excludes)
	if err != nil {
		return nil, err
	}
	if len(q.Items) > 2000 {
		return nil, errors.New("invalid request")
	}
	names, paths := map[string]string{}, []string{}
	picks, _ := linkPicks(q.Items, l)
	for _, p := range picks {
		dir := p.name
		switch p.kind {
		case "site":
			owner, folder, err := s.siteOwnerFolder(p.name)
			if err != nil {
				return nil, errNotHere
			}
			dir = agent.WWWRoot + "/" + owner + "/data/www/" + folder
		case "dir":
			if !s.keyAllows(key, p.name) {
				return nil, errNotAllowed
			}
		default:
			continue
		}
		names[dir] = p.name
		paths = append(paths, dir)
	}
	if len(paths) == 0 {
		return map[string]int64{}, nil
	}
	var got map[string]int64
	if err := s.agent.CallTimeout(ctx, 2*time.Minute, "backup.dir_sizes", agent.DirSizesParams{Paths: paths, Excludes: excludes}, &got); err != nil {
		return nil, err
	}
	out := map[string]int64{}
	for dir, n := range got {
		out[names[dir]] = n
	}
	return out, nil
}

func (s *Server) linkCopy(key int64, q *linkRequest, inc agent.IncRepo) (call string, params any, err error) {
	excludes, err := s.linkExcludes(key, q.Excludes)
	if err != nil {
		return "", nil, err
	}
	switch q.Kind {
	case "site":
		owner, dir, err := s.siteOwnerFolder(q.Name)
		if err != nil {
			return "", nil, errNotHere
		}
		return "backup.inc_site", agent.IncSiteParams{IncRepo: inc, BackupSiteParams: agent.BackupSiteParams{Owner: owner, Domain: q.Name, Dir: dir}, Excludes: excludes}, nil
	case "db":
		if !s.linkHas(key, q) {
			return "", nil, errNotHere
		}
		return "backup.inc_db", agent.IncDBParams{IncRepo: inc, Engine: q.Engine, Name: q.Name}, nil
	case "mail":
		if !s.linkHas(key, q) {
			return "", nil, errNotHere
		}
		return "backup.inc_mail", agent.IncMailParams{IncRepo: inc, Domain: q.Name}, nil
	case "dir":
		if !s.linkHas(key, q) {
			return "", nil, errNotAllowed
		}
		return "backup.inc_dir", agent.IncDirParams{IncRepo: inc, Path: q.Name, Excludes: excludes}, nil
	}
	return "", nil, errNotHere
}

func (s *Server) linkHas(key int64, q *linkRequest) bool {
	var n int
	switch q.Kind {
	case "dir":
		return s.keyAllows(key, q.Name)
	case "site":
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM sites WHERE domain = ? AND status != 'deleting'`, q.Name).Scan(&n)
	case "db":
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM databases WHERE engine = ? AND name = ? AND trashed = 0`, q.Engine, q.Name).Scan(&n)
	case "mail":
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM mail_domains WHERE name = ?`, q.Name).Scan(&n)
	}
	return n > 0
}

// ---- putting back

// RestoreAsk is what a backup server would put back here.
type RestoreAsk struct {
	ID        int64  `json:"id"`
	From      string `json:"from"` // the key's name
	Kind      string `json:"kind"`
	Engine    string `json:"engine,omitempty"`
	Name      string `json:"name"`
	MadeAt    int64  `json:"made_at"`
	Size      int64  `json:"size"`
	Status    string `json:"status"`
	Error     string `json:"error,omitempty"`
	Placed    string `json:"placed,omitempty"` // where a folder was put, or a site's old one
	Partial   bool   `json:"partial,omitempty"`
	CreatedAt int64  `json:"created_at"`
}

func (s *Server) restoreAsks() []RestoreAsk {
	list := []RestoreAsk{}
	rows, err := s.db.Query(`SELECT a.id, k.name, a.kind, a.engine, a.name, a.made_at, a.size, a.status, a.error, a.placed, a.partial, a.created_at FROM restore_asks a JOIN backup_keys k ON k.id = a.key_id
		WHERE a.status = 'running' OR a.created_at > unixepoch() - ? ORDER BY a.id DESC LIMIT 100`, int64(askTTL/time.Second))
	_ = eachRow(rows, err, func() error {
		var a RestoreAsk
		err := rows.Scan(&a.ID, &a.From, &a.Kind, &a.Engine, &a.Name, &a.MadeAt, &a.Size, &a.Status, &a.Error, &a.Placed, &a.Partial, &a.CreatedAt)
		list = append(list, a)
		return err
	})
	return list
}

func validRef(v string) bool {
	b, err := hex.DecodeString(v)
	return err == nil && len(b) == 16
}

func (s *Server) linkAsk(key int64, from string, q *linkRequest) (any, error) {
	if !validRef(q.Ref) || q.MadeAt < 0 || q.Size < 0 {
		return nil, errors.New("invalid request")
	}
	if !s.linkHas(key, q) {
		if q.Kind == "dir" {
			return nil, errNotAllowed
		}
		return nil, errNotHere
	}
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM restore_asks WHERE key_id = ? AND status = 'waiting' AND created_at > unixepoch() - ?`, key, int64(askTTL/time.Second)).Scan(&n)
	if n >= 50 {
		return nil, errors.New("too many offers wait for an answer")
	}
	engine := q.Engine
	if q.Kind != "db" {
		engine = ""
	}
	if _, err := s.db.Exec(`INSERT INTO restore_asks (ref, key_id, kind, engine, name, made_at, size, partial) VALUES (?,?,?,?,?,?,?,?)`, q.Ref, key, q.Kind, engine, q.Name, q.MadeAt, q.Size, q.Partial); err != nil {
		return nil, errors.New("the offer could not be recorded")
	}
	if n == 0 { // a row of them is told of once
		s.notify(notice{Cat: "backups", Admins: true, Text: func(l string) string {
			return "🟡 <b>" + esc(tr(l, "backup.ask", q.Name)) + "</b>\n" + esc(tr(l, "backup.ask_text", from))
		}})
	}
	return nil, nil
}

type askState struct {
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}

func (s *Server) linkAsks(key int64, refs []string) (map[string]askState, error) {
	out := map[string]askState{}
	if len(refs) > 500 {
		return nil, errors.New("invalid request")
	}
	for _, ref := range refs {
		var a askState
		if s.db.QueryRow(`SELECT status, error FROM restore_asks WHERE ref = ? AND key_id = ?`, ref, key).Scan(&a.Status, &a.Error) == nil {
			out[ref] = a
		}
	}
	return out, nil
}

// handleAskAnswer: the administrator here lets a copy be put back, or not.
func (s *Server) handleAskAnswer(w http.ResponseWriter, r *http.Request) {
	to, action := "approved", "backup.ask_approve"
	switch r.PathValue("answer") {
	case "approve":
	case "decline":
		to, action = "declined", "backup.ask_decline"
	default:
		apiError(w, 404, "not_found")
		return
	}
	var name string
	if err := s.db.QueryRow(`UPDATE restore_asks SET status = ? WHERE id = ? AND status = 'waiting' AND created_at > unixepoch() - ? RETURNING name`,
		to, pathID(r, "id"), int64(askTTL/time.Second)).Scan(&name); err != nil {
		apiError(w, 409, "backup_ask_gone")
		return
	}
	s.audit(r, userFrom(r), action, name, true, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// linkRestore puts back what the administrator allowed, and that alone.
func (s *Server) linkRestore(ctx context.Context, key int64, q *linkRequest, link agent.BackupTarget) (*agent.RestoredDir, error) {
	var id, size int64
	var kind, engine, name string
	var partial bool
	if err := s.db.QueryRow(`UPDATE restore_asks SET status = 'running' WHERE ref = ? AND key_id = ? AND status = 'approved' AND created_at > unixepoch() - ? RETURNING id, kind, engine, name, size, partial`,
		q.Ref, key, int64(2*askTTL/time.Second)).Scan(&id, &kind, &engine, &name, &size, &partial); err != nil {
		return nil, errors.New("the restore is not allowed on that server")
	}
	fp := agent.BackupFileParams{File: linkFile(kind, engine, name), Target: link, Password: q.Password, Repo: q.Repo, Snap: q.Snap}
	var placed agent.RestoredDir
	err := func() error {
		if !agent.ValidIncRepo(q.Repo) {
			return errors.New("invalid repository")
		}
		switch kind {
		case "site":
			owner, dir, err := s.siteOwnerFolder(name)
			if err != nil {
				return errNotHere
			}
			quiet := s.panelWriting(owner, "www/"+dir, "restore")
			err = s.agent.CallTimeout(ctx, 12*time.Hour, "backup.restore_site", agent.BackupRestoreSiteParams{BackupFileParams: fp, Owner: owner, Domain: name, Dir: dir, KeepOld: partial}, &placed)
			s.panelWrote(owner, quiet, true)
			return err
		case "db":
			if !s.linkHas(key, &linkRequest{Kind: kind, Engine: engine, Name: name}) {
				return errNotHere
			}
			return s.agent.CallTimeout(ctx, 12*time.Hour, "backup.restore_db", agent.BackupRestoreDBParams{BackupFileParams: fp, Engine: engine, Name: name}, nil)
		case "mail":
			if !s.linkHas(key, &linkRequest{Kind: kind, Name: name}) {
				return errNotHere
			}
			return s.agent.CallTimeout(ctx, 12*time.Hour, "backup.restore_mail", agent.BackupRestoreMailParams{BackupFileParams: fp, Domain: name}, nil)
		case "dir":
			if !s.linkHas(key, &linkRequest{Kind: kind, Name: name}) {
				return errNotAllowed
			}
			return s.agent.CallTimeout(ctx, 12*time.Hour, "backup.restore_dir", agent.BackupRestoreDirParams{BackupFileParams: fp, Path: name, Need: size}, &placed)
		}
		return errNotHere
	}()
	status, msg := "done", ""
	if err != nil {
		status, msg = "failed", clip(err.Error(), 1000)
	}
	_, _ = s.db.Exec(`UPDATE restore_asks SET status = ?, error = ?, placed = ? WHERE id = ?`, status, msg, placed.Path, id)
	_, _ = s.db.Exec(`INSERT INTO audit (action, target, ok, details) VALUES ('backup.ask_done', ?, ?, ?)`, name, err == nil, clip(msg+placed.Path, 1000))
	return &placed, err
}

// linkFile is a copy's name, the same as of this server's own.
func linkFile(kind, engine, name string) string {
	switch {
	case kind == "site":
		return "site-" + name + ".tar.gz"
	case kind == "mail":
		return "mail-" + name + ".tar.gz"
	case kind == "dir":
		return agent.DirFile(name)
	case engine == "mysql":
		return "mysql-" + name + ".sql.gz"
	}
	return "pgsql-" + name + ".dump"
}

// linkAddress: the address typed by hand, or the key's own.
func linkAddress(typed, own string) (host string, port int, ok bool) {
	h, p, err := net.SplitHostPort(own)
	if err != nil {
		return "", 0, false
	}
	if typed = strings.TrimSpace(typed); typed != "" {
		if u, err := url.Parse(typed); err == nil && u.Host != "" {
			typed = u.Host
		}
		if h2, p2, err := net.SplitHostPort(typed); err == nil {
			h, p = h2, p2
		} else {
			h = strings.Trim(typed, "[]")
		}
	}
	port, err = strconv.Atoi(p)
	return h, port, err == nil && port > 0 && port < 65536 && hostRe.MatchString(h)
}
