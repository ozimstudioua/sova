package panel

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/tls"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"sova/internal/agent"
)

// The backup server's side of copying another server that runs SOVA
// (backup_keys.go is the other one). This panel connects to that one with a
// key made there. restic runs there and finds what is new; the agent here
// takes it, checks it and puts it away (agent/backup_take.go). That server can
// add, but not remove or change what is here.

const linkSource = "sova" // Source.Config.Type

// linkDial opens a connection for one request and proves both ends.
func linkDial(ctx context.Context, c agent.BackupTarget) (net.Conn, *bufio.Reader, error) {
	id, err := strconv.ParseInt(c.User, 10, 64)
	if err != nil {
		return nil, nil, errors.New("bad key")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	addr := net.JoinHostPort(strings.Trim(c.Host, "[]"), strconv.Itoa(c.Port))
	d := tls.Dialer{NetDialer: &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second},
		// Whose certificate it is does not matter: the proof below covers
		// this very connection, and only the right server can give it.
		Config: &tls.Config{MinVersion: tls.VersionTLS13, InsecureSkipVerify: true}}
	raw, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, nil, err
	}
	conn := raw.(*tls.Conn)
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	fail := func(err error) (net.Conn, *bufio.Reader, error) {
		stop()
		conn.Close()
		return nil, nil, err
	}
	cs := conn.ConnectionState()
	session, err := linkSession(&cs)
	if err != nil {
		return fail(err)
	}
	secret := secretHash(c.Key)
	if _, err := fmt.Fprintf(conn, "GET /api/backup-link HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: %s\r\nX-Sova-Key: %d\r\nX-Sova-Proof: %s\r\n\r\n",
		addr, linkProto, id, linkProof(secret, "client", id, session)); err != nil {
		return fail(err)
	}
	br := bufio.NewReaderSize(conn, 256<<10)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		return fail(err)
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return fail(errors.New("the server refused the key: it may be revoked"))
	case resp.StatusCode == http.StatusTooManyRequests:
		return fail(errors.New("the server is busy with too many connections, try later"))
	case resp.StatusCode != http.StatusSwitchingProtocols:
		return fail(errors.New("the answer is not from a SOVA panel that can give copies: check the address and update the panel there"))
	case !hmac.Equal([]byte(resp.Header.Get("X-Sova-Proof")), []byte(linkProof(secret, "server", id, session))):
		return fail(errors.New("the server could not prove it is the one that gave the key"))
	}
	if !stop() {
		return fail(ctx.Err())
	}
	return conn, br, nil
}

// linkAskFor sends one request and waits for its answer.
func linkAskFor(ctx context.Context, c agent.BackupTarget, q linkRequest, out any) error {
	conn, br, err := linkDial(ctx, c)
	if err != nil {
		return err
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { conn.Close() })()
	err = linkSend(conn, br, q, out)
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func linkSend(conn net.Conn, br *bufio.Reader, q linkRequest, out any) error {
	b, _ := json.Marshal(q)
	if _, err := conn.Write(append(b, '\n')); err != nil {
		return err
	}
	line, err := readLinkLine(br)
	if err != nil {
		return errors.New("the connection to the server broke")
	}
	var resp agent.Response
	if err := json.Unmarshal(line, &resp); err != nil {
		return errors.New("the answer cannot be read")
	}
	if !resp.OK {
		return errors.New(clip(resp.Error, 1000))
	}
	if out != nil {
		return json.Unmarshal(resp.Data, out)
	}
	return nil
}

func randomRef() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// linkWork makes the other server do q while the agent here serves it the
// repository. The agent's word on what came counts before that server's.
func (s *Server) linkWork(ctx context.Context, c agent.BackupTarget, q linkRequest, serve agent.IncServeParams, out any) (agent.IncServeResult, error) {
	var res agent.IncServeResult
	q.Link, serve.Link = randomRef(), randomRef()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	far, br, err := linkDial(ctx, c)
	if err != nil {
		return res, err
	}
	defer far.Close()
	if err := linkSend(far, br, linkRequest{Op: "data", Link: q.Link}, nil); err != nil {
		return res, err
	}
	near, err := s.agent.Link(ctx, serve.Link)
	if err != nil {
		return res, err
	}
	served := make(chan error, 1)
	go func() {
		// Not stopped with the task: the link closes then, and the agent
		// puts away what came and answers.
		served <- s.agent.CallTimeout(context.WithoutCancel(ctx), 25*time.Hour, "backup.inc_serve", serve, &res)
	}()
	go pipeBoth(ctx, bufConn{far, br}, near)
	err = linkAskFor(ctx, c, q, out)
	if err != nil {
		cancel()
	}
	if serr := <-served; serr != nil {
		return res, serr
	}
	if res.Error != "" {
		return res, errors.New(res.Error)
	}
	return res, err
}

// ---- sources

func (s *Server) handleLinkSourceSave(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name    string `json:"name"`
		Key     string `json:"key"`
		Address string `json:"address"`
		MaxGB   int64  `json:"max_gb"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len(in.Name) > 80 || in.MaxGB < 0 || in.MaxGB > 1<<20 {
		apiError(w, 400, "invalid_storage", "name")
		return
	}
	c := agent.BackupTarget{Type: linkSource}
	id := pathID(r, "id")
	own := ""
	if r.PathValue("id") != "" {
		old, err := s.source(id)
		if err != nil || old.Config.Type != linkSource {
			apiError(w, 404, "not_found")
			return
		}
		c = old.Config
		own = net.JoinHostPort(strings.Trim(c.Host, "[]"), strconv.Itoa(c.Port))
	}
	if in.Key != "" || own == "" {
		k, err := parseBackupKey(in.Key)
		if err != nil {
			apiError(w, 400, "backup_link_key")
			return
		}
		c.User, c.Key, own = strconv.FormatInt(k.ID, 10), k.Secret, k.Addr
	}
	var ok bool
	if c.Host, c.Port, ok = linkAddress(in.Address, own); !ok {
		apiError(w, 400, "invalid_storage", "address")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	var list LinkList
	if err := linkAskFor(ctx, c, linkRequest{Op: "list"}, &list); err != nil {
		apiError(w, 400, "backup_link_failed", err.Error())
		return
	}
	b, _ := json.Marshal(c)
	u := userFrom(r)
	addr := net.JoinHostPort(strings.Trim(c.Host, "[]"), strconv.Itoa(c.Port))
	if id > 0 {
		if _, err := s.db.Exec(`UPDATE backup_sources SET name = ?, config = ?, max_gb = ? WHERE id = ?`, in.Name, string(b), in.MaxGB, id); err != nil {
			apiError(w, 409, "name_taken", in.Name)
			return
		}
		s.audit(r, u, "backup.source_update", in.Name, true, addr)
	} else {
		res, err := s.db.Exec(`INSERT INTO backup_sources (name, config, max_gb) VALUES (?,?,?)`, in.Name, string(b), in.MaxGB)
		if err != nil {
			apiError(w, 409, "name_taken", in.Name)
			return
		}
		id, _ = res.LastInsertId()
		s.audit(r, u, "backup.source_create", in.Name, true, addr)
	}
	writeJSON(w, 200, map[string]any{"id": id, "list": list})
}

// ---- what a plan takes

// linkKind is an item's kind in a run: other names than this server's own, so
// that nothing here takes another server's site for one of its own.
var linkKind = map[string]string{"site": "ssite", "db": "sdb", "mail": "smail", "dir": "sdir"}

func linkedKind(kind string) (string, bool) {
	for k, v := range linkKind {
		if v == kind {
			return k, true
		}
	}
	return "", false
}

type linkPick struct{ kind, engine, name string } // name "*": all of the kind

func parseLinkPick(v string) (p linkPick, ok bool) {
	kind, rest, _ := strings.Cut(v, ":")
	p = linkPick{kind: kind, name: rest}
	if rest == "*" {
		return p, linkKind[kind] != ""
	}
	if kind == "db" {
		p.engine, p.name, _ = strings.Cut(rest, ":")
	}
	return p, p.valid()
}

func (p linkPick) valid() bool {
	switch p.kind {
	case "site", "mail":
		return agent.ValidDomain(p.name)
	case "db":
		return agent.ValidEngine(p.engine) && agent.ValidDBName(p.name)
	case "dir":
		clean, err := agent.CleanBackupDir(p.name)
		return err == nil && clean == p.name
	}
	return false
}

func checkLinkPlan(p *Plan) error {
	if len(p.RemoteItems) == 0 {
		return errors.New("nothing")
	}
	if len(p.RemoteItems) > 2000 || len(p.RemoteExcludes) > 200 {
		return errors.New("too many")
	}
	for _, v := range p.RemoteItems {
		if _, ok := parseLinkPick(v); !ok {
			return fmt.Errorf("%q", v)
		}
	}
	for _, e := range p.RemoteExcludes {
		if !agent.ValidPullExclude(e) {
			return fmt.Errorf("exclusion %q", e)
		}
	}
	return nil
}

// linkPicks is what a plan takes now, by the list the other server gave.
func linkPicks(items []string, l *LinkList) (out []linkPick, bad int) {
	for _, v := range items {
		p, ok := parseLinkPick(v)
		if !ok {
			bad++
			continue
		}
		if p.name != "*" {
			out = append(out, p)
			continue
		}
		for _, x := range map[string][]LinkedItem{"site": l.Sites, "db": l.DBs, "mail": l.Mail, "dir": l.Dirs}[p.kind] {
			q := linkPick{kind: p.kind, engine: x.Engine, name: x.Name}
			if p.kind != "db" {
				q.engine = ""
			}
			if !q.valid() { // that server's word is not taken for it
				bad++
				continue
			}
			out = append(out, q)
		}
	}
	seen := map[linkPick]bool{}
	return slices.DeleteFunc(out, func(p linkPick) bool {
		was := seen[p]
		seen[p] = true
		return was
	}), bad
}

// linkRoom is how much more the source may add, in bytes; 0 is no limit.
func (s *Server) linkRoom(src *Source) (int64, error) {
	if src.MaxGB <= 0 {
		return 0, nil
	}
	var used int64
	if err := s.db.QueryRow(`SELECT COALESCE(SUM(b.size), 0) FROM backups b JOIN backup_plans p ON p.id = b.plan_id WHERE p.source_id = ?`, src.ID).Scan(&used); err != nil {
		return 0, err
	}
	// A copy's size is what it added; when the first ones are deleted, what
	// the rest still need of them stays. So the measured size counts too.
	var repos, running int64
	if err := s.db.QueryRow(`SELECT COALESCE((SELECT SUM(size) FROM backup_repos WHERE repo IN (SELECT b.repo FROM backups b JOIN backup_plans p ON p.id = b.plan_id WHERE p.source_id = ?1)), 0),
		COALESCE((SELECT SUM(b.size) FROM backups b JOIN backup_plans p ON p.id = b.plan_id WHERE p.source_id = ?1 AND b.status = 'running'), 0)`, src.ID).Scan(&repos, &running); err != nil {
		return 0, err
	}
	used = max(used, repos+running)
	left := src.MaxGB<<30 - used
	if left <= 0 {
		return 0, fmt.Errorf("%s: the copies of this server take %s of %d GB", agent.TakeLimitError, humanSize(used), src.MaxGB)
	}
	return left, nil
}

// linkRun makes one run of copies of another server with SOVA.
func (s *Server) linkRun(ctx context.Context, p *Plan, src *Source, inc agent.IncRepo, add func(BackupItem, error, agent.BackupItem), logf func(string, ...any)) error {
	logf("copying %s (%s) by its key", src.Name, src.Config.Host)
	var l LinkList
	lctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	err := linkAskFor(lctx, src.Config, linkRequest{Op: "list"}, &l)
	cancel()
	if err != nil {
		return err
	}
	picks, bad := linkPicks(p.RemoteItems, &l)
	if bad > 0 {
		add(BackupItem{Kind: "ssite", Domain: "?"}, fmt.Errorf("%d names on that server cannot be used", bad), agent.BackupItem{})
	}
	if l.Excludes == nil && len(p.RemoteExcludes) > 0 {
		logf("the panel there is older: sites are copied whole, without the exclusions")
	}
	for _, x := range picks {
		item := BackupItem{Kind: linkKind[x.kind], Engine: x.engine, Domain: x.name}
		if x.kind == "db" {
			item.Domain, item.DB = "", x.name
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		logf("%s %s", map[string]string{"site": "site", "db": "database", "mail": "mail", "dir": "folder"}[x.kind], x.name)
		it, err := s.linkCopyOne(ctx, src, x, p.RemoteExcludes, inc)
		add(item, err, it)
		for _, q := range it.Quiet[:min(len(it.Quiet), 50)] {
			logf("  database files copied at a standstill, the containers were paused: %s", linkSaid(q))
		}
		for _, q := range it.Live[:min(len(it.Live), 50)] {
			logf("  warning: database files copied while in use, they may not start: %s", linkSaid(q))
		}
	}
	return nil
}

// linkSaid is a line of another server, fit for a journal.
func linkSaid(v string) string {
	return clip(strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, v), 300)
}

func (s *Server) linkCopyOne(ctx context.Context, src *Source, x linkPick, excludes []string, inc agent.IncRepo) (agent.BackupItem, error) {
	var it agent.BackupItem
	limit, err := s.linkRoom(src)
	if err != nil {
		return it, err
	}
	if x.kind != "dir" && x.kind != "site" {
		excludes = nil
	}
	res, err := s.linkWork(ctx, src.Config, linkRequest{Op: "copy", Excludes: excludes, Kind: x.kind, Engine: x.engine, Name: x.name, Repo: inc.Repo, Password: inc.Password},
		agent.IncServeParams{IncRepo: inc, Limit: limit}, &it)
	if err == nil && (res.Snap == "" || it.Snap != res.Snap) {
		err = errors.New("the server did not finish the copy")
	}
	if err != nil {
		if res.Snap != "" { // it came, but that server says it is not whole
			bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Hour)
			defer cancel()
			if ferr := s.agent.CallTimeout(bg, time.Hour, "backup.inc_forget", agent.IncForgetParams{IncRepo: inc, Snaps: []string{res.Snap}}, nil); ferr != nil {
				s.log.Warn("removing an unfinished copy", "repo", inc.Repo, "err", ferr)
			}
		}
		// What came before it broke is kept and takes space all the same.
		return agent.BackupItem{Size: res.Added}, err
	}
	// What was counted here is taken from here.
	return agent.BackupItem{File: linkFile(x.kind, x.engine, x.name), Snap: res.Snap, Size: res.Added, Full: max(0, it.Full), Files: max(0, it.Files), Excluded: it.Excluded, Quiet: it.Quiet, Live: it.Live}, nil
}

// ---- putting back

// RestoreOffer is a copy offered back to a server.
type RestoreOffer struct {
	ID        int64  `json:"id"`
	Server    string `json:"server"`
	Name      string `json:"name"`
	Status    string `json:"status"`
	Error     string `json:"error,omitempty"`
	CreatedAt int64  `json:"created_at"`

	ref, gen, file     string
	sourceID, backupID int64
}

func (s *Server) restoreOffers(where string, args ...any) ([]RestoreOffer, error) {
	list := []RestoreOffer{}
	rows, err := s.db.Query(`SELECT o.id, b.name, o.name, o.status, o.error, o.created_at, o.ref, o.backup_gen, o.file, o.source_id, o.backup_id
		FROM restore_offers o JOIN backup_sources b ON b.id = o.source_id `+where, args...)
	err = eachRow(rows, err, func() error {
		var o RestoreOffer
		err := rows.Scan(&o.ID, &o.Server, &o.Name, &o.Status, &o.Error, &o.CreatedAt, &o.ref, &o.gen, &o.file, &o.sourceID, &o.backupID)
		list = append(list, o)
		return err
	})
	return list, err
}

func (s *Server) handleBackupOffer(w http.ResponseWriter, r *http.Request) {
	b, it, _, ok := s.backupItem(w, r)
	if !ok {
		return
	}
	var in struct {
		SourceID int64 `json:"source_id"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	kind, linked := linkedKind(it.Kind)
	src, err := s.source(in.SourceID)
	if err != nil || !linked || it.Snap == "" || src.Config.Type != linkSource {
		apiError(w, 404, "not_found")
		return
	}
	name := it.Domain
	if kind == "db" {
		name = it.DB
	}
	ref := randomRef()
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	if err := linkAskFor(ctx, src.Config, linkRequest{Op: "ask", Ref: ref, Kind: kind, Engine: it.Engine, Name: name, MadeAt: b.CreatedAt, Size: it.Full, Partial: it.Excluded}, nil); err != nil {
		if err.Error() == errNotAllowed.Error() {
			apiError(w, 409, "backup_offer_folder", name)
			return
		}
		if err.Error() == errNotHere.Error() {
			apiError(w, 409, "backup_offer_missing", name)
			return
		}
		apiError(w, 502, "backup_link_failed", err.Error())
		return
	}
	if _, err := s.db.Exec(`INSERT INTO restore_offers (ref, source_id, backup_id, backup_gen, file, name) VALUES (?,?,?,?,?,?)`, ref, src.ID, b.ID, b.gen, it.File, name); err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, userFrom(r), "backup.offer", name, true, src.Name+", "+b.Run)
	writeJSON(w, 201, map[string]bool{"ok": true})
}

func (s *Server) handleOfferDelete(w http.ResponseWriter, r *http.Request) {
	list, err := s.restoreOffers(`WHERE o.id = ?`, pathID(r, "id"))
	if err != nil || len(list) != 1 {
		apiError(w, 404, "not_found")
		return
	}
	o := list[0]
	res, err := s.db.Exec(`DELETE FROM restore_offers WHERE id = ? AND status NOT IN ('approved','running')`, o.ID)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	if n, _ := res.RowsAffected(); n != 1 {
		apiError(w, 409, "backup_running")
		return
	}
	if src, err := s.source(o.sourceID); err == nil && o.Status == "waiting" {
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		_ = linkAskFor(ctx, src.Config, linkRequest{Op: "unask", Ref: o.ref}, nil) // no longer honoured anyway: nobody comes with it
	}
	s.audit(r, userFrom(r), "backup.offer_cancel", o.Name, true, o.Server)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// offersLoop asks the other servers what their administrators answered.
func (s *Server) offersLoop(ctx context.Context) {
	t := time.NewTicker(20 * time.Second)
	defer t.Stop()
	for {
		s.askOffers(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *Server) askOffers(ctx context.Context) {
	_, _ = s.db.Exec(`UPDATE restore_offers SET status = 'expired' WHERE status = 'waiting' AND created_at < unixepoch() - ?`, int64(askTTL/time.Second))
	_, _ = s.db.Exec(`DELETE FROM restore_offers WHERE created_at < unixepoch() - 30*86400`)
	_, _ = s.db.Exec(`DELETE FROM restore_asks WHERE created_at < unixepoch() - 30*86400`)
	list, err := s.restoreOffers(`WHERE o.status = 'waiting' ORDER BY o.id`)
	if err != nil {
		return
	}
	by := map[int64][]RestoreOffer{}
	for _, o := range list {
		by[o.sourceID] = append(by[o.sourceID], o)
	}
	for id, list := range by {
		src, err := s.source(id)
		if err != nil {
			continue
		}
		q := linkRequest{Op: "asks"}
		for _, o := range list {
			q.Refs = append(q.Refs, o.ref)
		}
		var got map[string]askState
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err = linkAskFor(cctx, src.Config, q, &got)
		cancel()
		if err != nil {
			continue // the server may be away for a while
		}
		for _, o := range list {
			switch got[o.ref].Status {
			case "declined":
				_, _ = s.db.Exec(`UPDATE restore_offers SET status = 'declined' WHERE id = ? AND status = 'waiting'`, o.ID)
			case "approved":
				s.startOffer(o)
			}
		}
	}
}

func (s *Server) startOffer(o RestoreOffer) {
	err := s.inTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE restore_offers SET status = 'approved' WHERE id = ? AND status = 'waiting'`, o.ID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return sql.ErrNoRows
		}
		_, err = enqueueTx(tx, "backup.offer", nil, nil, o.Name, map[string]int64{"offer_id": o.ID})
		return err
	})
	if err == nil {
		s.wakeFor("backup.offer")
	}
}

func (s *Server) taskBackupOffer(ctx context.Context, params string, logf func(string, ...any)) error {
	var in struct {
		OfferID int64 `json:"offer_id"`
	}
	if err := json.Unmarshal([]byte(params), &in); err != nil {
		return err
	}
	list, err := s.restoreOffers(`WHERE o.id = ?`, in.OfferID)
	if err != nil || len(list) != 1 {
		return errors.New("the offer no longer exists")
	}
	o := list[0]
	err = func() error {
		b, err := s.visibleBackup(&User{Role: "admin"}, o.backupID)
		if err != nil || b.gen != o.gen {
			return errBackupGone
		}
		i := slices.IndexFunc(b.Items, func(x BackupItem) bool { return x.File != "" && x.File == o.file })
		if i < 0 || b.Items[i].Snap == "" {
			return errBackupGone
		}
		st, err := s.backupStorage(b)
		if err != nil {
			return err
		}
		src, err := s.source(o.sourceID)
		if err != nil {
			return errors.New("the server no longer exists")
		}
		_, _ = s.db.Exec(`UPDATE restore_offers SET status = 'running' WHERE id = ?`, o.ID)
		logf("%s: giving %s of %s back", src.Name, o.Name, time.Unix(b.CreatedAt, 0).In(localZone()).Format("2006-01-02 15:04"))
		inc := b.incRepo(st.Config)
		var placed agent.RestoredDir
		_, err = s.linkWork(ctx, src.Config, linkRequest{Op: "restore", Ref: o.ref, Repo: inc.Repo, Password: inc.Password, Snap: b.Items[i].Snap},
			agent.IncServeParams{IncRepo: inc, Read: true}, &placed)
		if err == nil && placed.Path != "" {
			logf("put into %s there", clip(placed.Path, 500))
		}
		return err
	}()
	status, msg := "done", ""
	if err != nil {
		status, msg = "failed", clip(err.Error(), 1000)
	}
	_, _ = s.db.Exec(`UPDATE restore_offers SET status = ?, error = ? WHERE id = ?`, status, msg, o.ID)
	if err == nil {
		logf("done")
	}
	return err
}
