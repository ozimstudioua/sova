package panel

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"sova/internal/agent"
)

// The file watch: every few minutes the agent lists files that appeared or
// changed in owners' data and could run code. The owner (and administrators)
// hear about them and mark them as theirs, or find what does not belong.

type WatchSettings struct {
	Enabled     bool     `json:"enabled"`
	System      bool     `json:"system"` // also the server's own files
	ExcludeExt  []string `json:"exclude_ext"`
	ExcludePath []string `json:"exclude_path"`
}

var defaultWatch = WatchSettings{
	Enabled: true,
	System:  true,
	ExcludeExt: strings.Fields(`jpg jpeg png gif webp avif ico bmp svg css scss less map js mjs cjs woff woff2 ttf otf eot
		html htm tpl twig txt md json xml csv pdf doc docx xls xlsx odt ods mp3 mp4 webm ogg wav mov avi
		zip gz tgz bz2 xz rar 7z sql log lock yml yaml po mo pot`),
	ExcludePath: []string{"tmp", "logs", ".git", ".svn", "node_modules", "cache", ".cache", "templates_c", ".home", ".ssh",
		"www/*/storage/framework", "www/*/var/cache", "www/*/bootstrap/cache"},
}

const watchEvery = 5 * time.Minute

func (s *Server) watchSettings() WatchSettings {
	st := defaultWatch
	// Copies: decoding into the defaults' own arrays would change them.
	st.ExcludeExt = slices.Clone(defaultWatch.ExcludeExt)
	st.ExcludePath = slices.Clone(defaultWatch.ExcludePath)
	s.getSetting("files_watch", &st)
	return st
}

// fileWatcher scans on a timer; the first scan of an owner only marks the
// moment, so files that were there before are not news.
func (s *Server) fileWatcher(ctx context.Context) {
	s.quietEnded()
	t := time.NewTimer(3 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.wakeWatch:
		}
		s.scanFiles(ctx)
		t.Reset(watchEvery)
	}
}

type watchOwner struct {
	id      int64
	name    string
	since   int64
	user    *int64
	exclude string
	next    string // resume the walk after this path
	pass    int64  // when the resumed pass began
}

func (s *Server) scanFiles(ctx context.Context) {
	s.watchMu.Lock()
	defer s.watchMu.Unlock()
	s.quietPrune(time.Now())
	st := s.watchSettings()
	if !st.Enabled {
		return
	}
	// Versions before 0.3.47 also listed files that cannot run.
	_, _ = s.db.Exec(`UPDATE file_events SET seen = 1, seen_by = 'data', seen_at = unixepoch() WHERE seen = 0 AND kind = 'other'`)
	rows, err := s.db.Query(`SELECT o.id, o.name, o.files_scan_at, o.panel_user_id, COALESCE(u.files_exclude, ''), o.files_scan_next, o.files_scan_pass FROM sysusers o LEFT JOIN users u ON u.id = o.panel_user_id
		WHERE o.files_watch = 1`)
	if err != nil {
		return
	}
	var owners []watchOwner
	for rows.Next() {
		var o watchOwner
		if rows.Scan(&o.id, &o.name, &o.since, &o.user, &o.exclude, &o.next, &o.pass) == nil {
			owners = append(owners, o)
		}
	}
	rows.Close()
	for _, o := range owners {
		s.scanOwner(ctx, st, o)
	}
	if st.System {
		s.scanSystem(ctx)
	}
	_, _ = s.db.Exec(`DELETE FROM file_events WHERE seen = 1 AND found_at < unixepoch() - 90*86400`)
}

func splitLines(s string) []string {
	out := []string{}
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// siteOf names the site a path under data/ belongs to.
func siteOf(path string) string {
	if rest, ok := strings.CutPrefix(path, "www/"); ok {
		d, _, _ := strings.Cut(rest, "/")
		return d
	}
	return ""
}

var kindIcon = map[string]string{"php": "🐘", "binary": "⚙️", "script": "📜", "webconf": "🧩", "phpconf": "🧩", "php_in_image": "🖼", "autostart": "⏰", "other": "📄"}

func (s *Server) notifyFiles(o watchOwner, hits []agent.FileHit, truncated bool) {
	n := notice{Cat: "files", Admins: true}
	if o.user != nil {
		n.Users = []int64{*o.user}
	}
	var maxID int64
	_ = s.db.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM file_events WHERE sysuser_id = ?`, o.id).Scan(&maxID)
	sites := map[string]bool{}
	for _, h := range hits {
		if d := siteOf(h.Path); d != "" {
			sites[d] = true
		}
	}
	n.Text = func(l string) string {
		var b strings.Builder
		where := o.name
		if len(sites) == 1 {
			for d := range sites {
				where = d
			}
		}
		fmt.Fprintf(&b, "🛡 <b>%s</b>\n", esc(tr(l, "watch.title", where, len(hits))))
		fmt.Fprintf(&b, "<i>%s: %s</i>\n\n", esc(tr(l, "watch.owner")), esc(o.name))
		for i, h := range hits {
			if i == 10 {
				fmt.Fprintf(&b, "… %s\n", esc(tr(l, "watch.more", len(hits)-10)))
				break
			}
			mark := ""
			if h.Change == "modified" {
				mark = " ✏️"
			}
			fmt.Fprintf(&b, "%s <code>%s</code>%s · %s\n", kindIcon[h.Kind], esc(clip(h.Path, 120)), mark, sizeText(l, h.Size))
			if h.Kind != "php" && h.Kind != "other" {
				fmt.Fprintf(&b, "    <i>%s</i>\n", esc(tr(l, "watch.kind."+h.Kind)))
			}
		}
		if truncated {
			fmt.Fprintf(&b, "\n%s\n", esc(tr(l, "watch.truncated")))
		}
		fmt.Fprintf(&b, "\n%s", esc(tr(l, "watch.hint")))
		return b.String()
	}
	n.Keyboard = func(l string) *tgKeyboard {
		return &tgKeyboard{Rows: [][]tgButton{{
			{Text: "✅ " + tr(l, "watch.ack"), Data: fmt.Sprintf("a:%d:%d", o.id, maxID)},
			btn("🛡 "+tr(l, "tg.v.files"), "files"),
		}}}
	}
	s.notify(n)
}

// ackFiles marks a user's unseen events of an owner, up to an id, as theirs.
func (s *Server) ackFiles(u *User, ownerID, upTo int64) int64 {
	q := `UPDATE file_events SET seen = 1, seen_by = ?, seen_at = unixepoch() WHERE seen = 0 AND id <= ? AND sysuser_id IS ?`
	args := []any{u.Login, upTo, ownerOrNull(ownerID)}
	if !u.IsAdmin() {
		q += ` AND sysuser_id IN (SELECT id FROM sysusers WHERE panel_user_id = ?)`
		args = append(args, u.ID)
	}
	res, err := s.db.Exec(q, args...)
	if err != nil {
		return 0
	}
	n, _ := res.RowsAffected()
	return n
}

// ---- API ----

type FileEvent struct {
	ID      int64  `json:"id"`
	Owner   string `json:"owner"`
	OwnerID int64  `json:"owner_id"`
	Path    string `json:"path"`
	Site    string `json:"site"`
	Kind    string `json:"kind"`
	Change  string `json:"change"`
	Size    int64  `json:"size"`
	Time    int64  `json:"time"`
	FoundAt int64  `json:"found_at"`
	SeenBy  string `json:"seen_by,omitempty"`
	SeenAt  int64  `json:"seen_at,omitempty"`
}

func (s *Server) fileEvents(u *User, seen bool, limit int) []FileEvent {
	where, args := "e.seen = ?", []any{seen}
	if !u.IsAdmin() {
		where += " AND o.panel_user_id = ?"
		args = append(args, u.ID)
	}
	order := "e.id"
	if seen {
		order = "e.seen_at DESC, e.id DESC"
	}
	rows, err := s.db.Query(`SELECT e.id, COALESCE(o.name, ''), COALESCE(o.id, 0), e.path, e.kind, e.change, e.size, e.ctime, e.found_at, e.seen_by, e.seen_at
		FROM file_events e LEFT JOIN sysusers o ON o.id = e.sysuser_id WHERE `+where+` ORDER BY `+order+` LIMIT `+strconv.Itoa(limit), args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	list := []FileEvent{}
	for rows.Next() {
		var e FileEvent
		var seenAt sql.NullInt64
		if rows.Scan(&e.ID, &e.Owner, &e.OwnerID, &e.Path, &e.Kind, &e.Change, &e.Size, &e.Time, &e.FoundAt, &e.SeenBy, &seenAt) == nil {
			e.Site, e.SeenAt = siteOf(e.Path), seenAt.Int64
			list = append(list, e)
		}
	}
	return list
}

// newFiles counts what waits to be looked at on the New files page.
func (s *Server) newFiles(u *User) int {
	q, args := `SELECT COUNT(*) FROM file_events e LEFT JOIN sysusers o ON o.id = e.sysuser_id WHERE e.seen = 0`, []any{}
	if !u.IsAdmin() {
		q += ` AND o.panel_user_id = ?`
		args = append(args, u.ID)
	}
	var n int
	_ = s.db.QueryRow(q, args...).Scan(&n)
	return n
}

func (s *Server) handleWatch(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	var mine string
	_ = s.db.QueryRow(`SELECT files_exclude FROM users WHERE id = ?`, u.ID).Scan(&mine)
	var last int64
	_ = s.db.QueryRow(`SELECT COALESCE(MAX(files_scan_at), 0) FROM sysusers`).Scan(&last)
	out := map[string]any{
		"events":    s.fileEvents(u, false, 2000),
		"seen":      s.fileEvents(u, true, 100),
		"mine":      splitLines(mine),
		"last_scan": last,
		"every":     int(watchEvery.Seconds()),
	}
	st := s.watchSettings()
	out["enabled"] = st.Enabled
	if u.IsAdmin() {
		out["owners"] = s.watchOwners()
		out["system"] = st.System
	}
	out["settings"] = st
	writeJSON(w, 200, out)
}

func (s *Server) handleWatchAck(w http.ResponseWriter, r *http.Request) {
	var in struct {
		IDs []int64 `json:"ids"`
		All bool    `json:"all"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	u := userFrom(r)
	var n int64
	if in.All {
		for _, e := range s.fileEvents(u, false, 100000) {
			in.IDs = append(in.IDs, e.ID)
		}
	}
	for _, id := range in.IDs {
		var owner sql.NullInt64
		if s.db.QueryRow(`SELECT sysuser_id FROM file_events WHERE id = ?`, id).Scan(&owner) != nil {
			continue
		}
		q := `UPDATE file_events SET seen = 1, seen_by = ?, seen_at = unixepoch() WHERE id = ? AND seen = 0`
		args := []any{u.Login, id}
		if !u.IsAdmin() {
			q += ` AND sysuser_id IN (SELECT id FROM sysusers WHERE panel_user_id = ?)`
			args = append(args, u.ID)
		}
		if res, err := s.db.Exec(q, args...); err == nil {
			k, _ := res.RowsAffected()
			n += k
		}
	}
	if n > 0 {
		s.audit(r, u, "watch.ack", "", true, fmt.Sprintf("%d files", n))
	}
	writeJSON(w, 200, map[string]int64{"acknowledged": n})
}

func validWatchPattern(p string) bool {
	return p != "" && len(p) <= 200 && !strings.Contains(p, "..") && !strings.ContainsAny(p, "\x00\n\r")
}

func (s *Server) handleWatchMine(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ExcludePath []string `json:"exclude_path"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	var keep []string
	for _, p := range in.ExcludePath {
		if p = strings.Trim(strings.TrimSpace(p), "/"); p == "" {
			continue
		}
		if !validWatchPattern(p) || len(keep) >= 100 {
			apiError(w, 400, "invalid_pattern", p)
			return
		}
		keep = append(keep, p)
	}
	u := userFrom(r)
	_, _ = s.db.Exec(`UPDATE users SET files_exclude = ? WHERE id = ?`, strings.Join(keep, "\n"), u.ID)
	s.audit(r, u, "watch.exclude", "", true, strings.Join(keep, ", "))
	writeJSON(w, 200, map[string]any{"mine": keep})
}

func (s *Server) handleWatchSettings(w http.ResponseWriter, r *http.Request) {
	var in WatchSettings
	if !readJSON(w, r, &in) {
		return
	}
	var ext, paths []string
	for _, e := range in.ExcludeExt {
		e = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(e), "."))
		if e == "" {
			continue
		}
		if len(e) > 20 || strings.ContainsAny(e, "/ \x00") {
			apiError(w, 400, "invalid_pattern", e)
			return
		}
		ext = append(ext, e)
	}
	for _, p := range in.ExcludePath {
		if p = strings.Trim(strings.TrimSpace(p), "/"); p == "" {
			continue
		}
		if !validWatchPattern(p) {
			apiError(w, 400, "invalid_pattern", p)
			return
		}
		paths = append(paths, p)
	}
	if len(ext) > 300 || len(paths) > 300 {
		apiError(w, 400, "invalid_pattern", "")
		return
	}
	st := WatchSettings{Enabled: in.Enabled, System: s.watchSettings().System, ExcludeExt: ext, ExcludePath: paths}
	if err := s.setSetting("files_watch", st); err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, userFrom(r), "watch.settings", "", true, map[bool]string{true: "on", false: "off"}[st.Enabled])
	writeJSON(w, 200, st)
}

func (s *Server) handleWatchScan(w http.ResponseWriter, r *http.Request) {
	select {
	case s.wakeWatch <- struct{}{}:
	default:
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// scanOwner scans one owner. Files under quiet (a deploy's folder) are
// recorded as already reviewed, without a notification.
func (s *Server) scanOwner(ctx context.Context, st WatchSettings, o watchOwner) {
	quiet := s.quietFor(o.name)
	whole := false // the walk reached the end and its finds are stored
	start := time.Now().Unix()
	// A whole pass settles what the panel finished writing before the pass
	// began: not before this part of it began. A pass walked in parts
	// passed by some folders before the writing, and the next pass, which
	// looks back to this one's start, finds what was written there.
	defer func() {
		if whole {
			s.quietSettled(o.name, quiet, time.Unix(start, 0))
		}
	}()
	if o.since == 0 {
		_, _ = s.db.Exec(`UPDATE sysusers SET files_scan_at = ?, files_scan_next = '', files_scan_pass = 0 WHERE id = ?`, start, o.id)
		whole = true
		return
	}
	// A pass resumed after a limit keeps the time it began: what changed
	// in the part already walked is caught by the next pass.
	if o.next != "" && o.pass > 0 {
		start = o.pass
	}
	p := agent.FileScanParams{
		Owners:      []agent.FileScanOwner{{Name: o.name, Since: o.since, After: o.next}},
		ExcludeExt:  st.ExcludeExt,
		ExcludePath: append(append([]string{}, st.ExcludePath...), splitLines(o.exclude)...),
	}
	var res map[string]*agent.FileScanResult
	if err := s.agent.CallTimeout(ctx, 20*time.Minute, "files.scan", p, &res); err != nil {
		s.log.Warn("file watch", "owner", o.name, "err", err)
		return
	}
	// With what the panel began to write while the files were being walked.
	quiet = s.quietFor(o.name)
	r := res[o.name]
	if r == nil {
		return // the owner's home is gone: nothing was walked
	}
	// The events first, then the mark: a failed write leaves the mark where
	// it was and the next scan finds the same files again.
	fresh, err := s.recordHits(o.id, r.Hits, quiet)
	if err != nil {
		s.log.Warn("file watch", "owner", o.name, "err", err)
		return
	}
	whole = r.Next == ""
	if !whole {
		_, _ = s.db.Exec(`UPDATE sysusers SET files_scan_next = ?, files_scan_pass = ? WHERE id = ?`, r.Next, start, o.id)
	} else {
		_, _ = s.db.Exec(`UPDATE sysusers SET files_scan_at = ?, files_scan_next = '', files_scan_pass = 0 WHERE id = ?`, start, o.id)
	}
	if len(fresh) > 0 && s.firstWordOfPass(o.id, start) {
		s.notifyFiles(o, fresh, r.Truncated || !whole)
	}
}

// firstWordOfPass: whether the owner hears of this pass yet. The rest of a
// pass is recorded and listed, without a message each time.
func (s *Server) firstWordOfPass(owner, pass int64) bool {
	s.quietMu.Lock()
	defer s.quietMu.Unlock()
	if s.watchTold == nil {
		s.watchTold = map[int64]int64{}
	}
	if s.watchTold[owner] == pass {
		return false
	}
	s.watchTold[owner] = pass
	return true
}

// Files the panel itself writes (a deploy, a CMS install, a test copy, a
// restore, a move, the file manager) are not news: we know who did it and
// how. Whichever scan finds what changed there while the panel wrote records
// it as reviewed, by that action; the path is kept until a whole scan of its
// owner that began after the writing ended. What changed before or after the
// writing is someone else's, and news as ever.
type quietDir struct {
	id    int64
	owner string
	path  string // under the owner's data/: a folder or one file
	by    string // what wrote it, shown as who reviewed the files
	began time.Time
	done  bool
	ended time.Time
}

// covers: whether a file at p, changed at ts, is what the panel wrote. File
// times are whole seconds, of a clock a little behind.
func (q quietDir) covers(p string, ts int64) bool {
	if p != q.path && !strings.HasPrefix(p, q.path+"/") {
		return false
	}
	return ts >= q.began.Unix()-1 && (!q.done || ts <= q.ended.Unix()+1)
}

// panelWriting marks path (under the owner's data/) as written by the panel.
// The mark is in the database: a restart of the panel keeps it.
func (s *Server) panelWriting(owner, path, by string) *quietDir {
	path = strings.Trim(path, "/")
	if owner == "" || path == "" || path == "." {
		return nil
	}
	q := &quietDir{owner: owner, path: path, by: by, began: time.Now()}
	if err := s.db.QueryRow(`INSERT INTO watch_quiet (owner, path, by, began) VALUES (?,?,?,?) RETURNING id`, owner, path, by, q.began.Unix()).Scan(&q.id); err != nil {
		s.log.Warn("file watch", "owner", owner, "err", err)
	}
	return q
}

// panelWrote ends the writing. A failed action brought nothing to trust,
// except where it wrote anyway (ok for a CMS install that failed late):
// then keep says so.
func (s *Server) panelWrote(owner string, q *quietDir, keep bool) {
	if q == nil {
		return
	}
	if keep {
		q.done, q.ended = true, time.Now()
		_, _ = s.db.Exec(`UPDATE watch_quiet SET ended = ? WHERE id = ?`, q.ended.Unix(), q.id)
		return
	}
	s.dropQuiet(owner, q)
}

func (s *Server) dropQuiet(owner string, q *quietDir) {
	_, _ = s.db.Exec(`DELETE FROM watch_quiet WHERE id = ? AND owner = ?`, q.id, owner)
}

// quietKeep is how long a finished writing is remembered when no whole scan
// settles it: the watch is off, for everybody or for this owner.
const quietKeep = 7 * 24 * time.Hour

// quietPrune forgets finished writings older than quietKeep and those of
// owners that are no more, so that every save through the panel does not
// leave a row for good.
func (s *Server) quietPrune(now time.Time) {
	_, _ = s.db.Exec(`DELETE FROM watch_quiet WHERE (ended IS NOT NULL AND ended < ?)
		OR NOT EXISTS (SELECT 1 FROM sysusers WHERE name = watch_quiet.owner)`, now.Add(-quietKeep).Unix())
}

// quietEnded: a writing the panel was doing when it stopped has ended.
func (s *Server) quietEnded() {
	_, _ = s.db.Exec(`UPDATE watch_quiet SET ended = unixepoch() WHERE ended IS NULL`)
}

func (s *Server) deployStarted(owner, dir string) *quietDir { return s.panelWriting(owner, dir, "git") }

// quietFor gives the quiet paths of owner for a scan starting now.
func (s *Server) quietFor(owner string) []*quietDir {
	rows, err := s.db.Query(`SELECT id, path, by, began, ended FROM watch_quiet WHERE owner = ? ORDER BY id`, owner)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var list []*quietDir
	for rows.Next() {
		q := quietDir{owner: owner}
		var began int64
		var ended sql.NullInt64
		if rows.Scan(&q.id, &q.path, &q.by, &began, &ended) != nil {
			continue
		}
		q.began = time.Unix(began, 0)
		if ended.Valid {
			q.done, q.ended = true, time.Unix(ended.Int64, 0)
		}
		list = append(list, &q)
	}
	return list
}

// quietSettled drops what a whole scan begun at start has recorded.
func (s *Server) quietSettled(owner string, list []*quietDir, start time.Time) {
	for _, q := range list {
		if q.done && q.ended.Before(start) {
			s.dropQuiet(owner, q)
		}
	}
}

// scanAfterDeploy scans the owner now, unless a scan is running: then the
// next periodic scan settles the deploy.
func (s *Server) scanAfterDeploy(ctx context.Context, owner, dir string) {
	st := s.watchSettings()
	if !st.Enabled {
		return
	}
	if !s.watchMu.TryLock() {
		return
	}
	defer s.watchMu.Unlock()
	var o watchOwner
	if s.db.QueryRow(`SELECT o.id, o.name, o.files_scan_at, o.panel_user_id, COALESCE(u.files_exclude, ''), o.files_scan_next, o.files_scan_pass FROM sysusers o LEFT JOIN users u ON u.id = o.panel_user_id WHERE o.name = ? AND o.files_watch = 1`, owner).
		Scan(&o.id, &o.name, &o.since, &o.user, &o.exclude, &o.next, &o.pass) != nil {
		return
	}
	s.scanOwner(ctx, st, o)
}

type WatchOwner struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Login string `json:"login"`
	Watch bool   `json:"watch"`
}

func (s *Server) watchOwners() []WatchOwner {
	rows, err := s.db.Query(`SELECT o.id, o.name, COALESCE(u.login, ''), o.files_watch FROM sysusers o LEFT JOIN users u ON u.id = o.panel_user_id WHERE o.trashed = 0 ORDER BY o.name`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	list := []WatchOwner{}
	for rows.Next() {
		var o WatchOwner
		if rows.Scan(&o.ID, &o.Name, &o.Login, &o.Watch) == nil {
			list = append(list, o)
		}
	}
	return list
}

// handleWatchOwner turns the watch on or off for one owner. Turned on again,
// it starts afresh: what appeared while it was off is not reported.
func (s *Server) handleWatchOwner(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var in struct {
		Watch bool `json:"watch"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	var name string
	if s.db.QueryRow(`SELECT name FROM sysusers WHERE id = ?`, id).Scan(&name) != nil {
		apiError(w, 404, "not_found")
		return
	}
	_, _ = s.db.Exec(`UPDATE sysusers SET files_watch = ?, files_scan_at = CASE WHEN ? THEN files_scan_at ELSE 0 END, files_scan_next = '', files_scan_pass = 0 WHERE id = ?`, in.Watch, in.Watch, id)
	s.audit(r, userFrom(r), "watch.owner", name, true, map[bool]string{true: "on", false: "off"}[in.Watch])
	writeJSON(w, 200, map[string]bool{"watch": in.Watch})
}

func ownerOrNull(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

// recordHits stores what a scan found and returns the entries that are news.
// owner 0 is the server itself. Files under quiet are recorded as reviewed.
// recordHits stores a scan's finds in one transaction: all of them or, on
// an error, none, so the caller can keep its mark and look again.
func (s *Server) recordHits(owner int64, hits []agent.FileHit, quiet []*quietDir) ([]agent.FileHit, error) {
	if len(hits) == 0 {
		return nil, nil
	}
	o := ownerOrNull(owner)
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// As they are now: a writing may have ended since the scan began.
	var ours []quietDir
	if len(quiet) > 0 {
		for _, q := range s.quietFor(quiet[0].owner) {
			ours = append(ours, *q)
		}
	}
	var fresh []agent.FileHit
	for _, h := range hits {
		by := ""
		for _, q := range ours {
			if q.covers(h.Path, h.Time) {
				by = q.by
				break
			}
		}
		if by == "" && h.Official != "" {
			by = "official:" + h.Official
		}
		if by == "" && h.Own {
			by = "mine"
		}
		if by != "" {
			// An earlier change of the file nobody looked at stays for them
			// to look at: the panel answers for its own only.
			if _, err := tx.Exec(`INSERT INTO file_events (sysuser_id, path, kind, change, size, ctime, seen, seen_by, seen_at) VALUES (?,?,?,?,?,?,1,?,unixepoch())`,
				o, h.Path, h.Kind, h.Change, h.Size, h.Time, by); err != nil {
				return nil, err
			}
			continue
		}
		// The same file again, before anyone looked: one entry.
		res, err := tx.Exec(`UPDATE file_events SET kind = ?, change = CASE WHEN change = 'new' THEN 'new' ELSE ? END, size = ?, ctime = ?
			WHERE sysuser_id IS ? AND path = ? AND seen = 0`, h.Kind, h.Change, h.Size, h.Time, o, h.Path)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			continue
		}
		if _, err := tx.Exec(`INSERT INTO file_events (sysuser_id, path, kind, change, size, ctime) VALUES (?,?,?,?,?,?)`,
			o, h.Path, h.Kind, h.Change, h.Size, h.Time); err != nil {
			return nil, err
		}
		fresh = append(fresh, h)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return fresh, nil
}

// ---- the server's own files ----

type sysWatchState struct {
	Since    int64              `json:"since"`
	Accounts []agent.SysAccount `json:"accounts"`
	Admins   map[string]string  `json:"admins"`
}

func (s *Server) scanSystem(ctx context.Context) {
	var st sysWatchState
	s.getSetting("system_watch", &st)
	owners := map[string]bool{}
	var names []string
	if rows, err := s.db.Query(`SELECT name FROM sysusers`); err == nil {
		for rows.Next() {
			var n string
			if rows.Scan(&n) == nil {
				owners[n], names = true, append(names, n)
			}
		}
		rows.Close()
	}
	start := time.Now().Unix()
	var res agent.SysScanResult
	if err := s.agent.CallTimeout(ctx, 10*time.Minute, "system.scan", agent.SysScanParams{Since: st.Since, Owners: names}, &res); err != nil {
		s.log.Warn("system watch", "err", err)
		return
	}
	hits := res.Hits
	if st.Since != 0 {
		hits = append(hits, accountChanges(st, &res, owners)...)
	}
	var fresh []agent.FileHit
	if st.Since != 0 {
		var err error
		if fresh, err = s.recordHits(0, hits, nil); err != nil {
			s.log.Warn("system watch", "err", err)
			return // the mark stays: the next scan finds them again
		}
	}
	if err := s.setSetting("system_watch", sysWatchState{Since: start, Accounts: res.Accounts, Admins: res.Admins}); err != nil {
		s.log.Warn("system watch", "err", err)
	}
	if len(fresh) > 0 {
		s.notifySystem(fresh, res.Truncated)
	}
}

func loginShell(sh string) bool {
	if sh == "" {
		return false
	}
	switch filepath.Base(sh) {
	case "nologin", "false", "sync", "halt", "shutdown":
		return false
	}
	return true
}

// accountChanges finds accounts that can get in or become root and were not
// there, or could not, at the last scan. The panel's owners are its own.
func accountChanges(prev sysWatchState, cur *agent.SysScanResult, owners map[string]bool) []agent.FileHit {
	now := time.Now().Unix()
	before := map[string]agent.SysAccount{}
	for _, a := range prev.Accounts {
		before[a.Name] = a
	}
	var out []agent.FileHit
	add := func(path, change string) {
		out = append(out, agent.FileHit{Path: path, Kind: "account", Change: change, Time: now})
	}
	for _, a := range cur.Accounts {
		if owners[a.Name] {
			continue
		}
		b, had := before[a.Name]
		change := map[bool]string{true: "modified", false: "new"}[had]
		switch {
		case a.UID == 0 && a.Name != "root" && (!had || b.UID != 0):
			add(fmt.Sprintf("%s · uid 0", a.Name), change)
		case !had && (loginShell(a.Shell) || (a.UID >= 1000 && a.UID < 60000)):
			add(fmt.Sprintf("%s · uid %d · %s", a.Name, a.UID, a.Shell), change)
		case had && !loginShell(b.Shell) && loginShell(a.Shell):
			add(fmt.Sprintf("%s · %s", a.Name, a.Shell), change)
		}
	}
	for g, members := range cur.Admins {
		was := map[string]bool{}
		for _, m := range strings.Split(prev.Admins[g], ",") {
			was[m] = true
		}
		for _, m := range strings.Split(members, ",") {
			if m != "" && !was[m] {
				add(fmt.Sprintf("%s → %s", m, g), "new")
			}
		}
	}
	return out
}

var sysKindIcon = map[string]string{"autostart": "⏰", "access": "🔑", "preload": "💉", "startup": "🐚", "account": "👤",
	"binary": "⚙️", "script": "📜", "php": "🐘"}

func (s *Server) notifySystem(hits []agent.FileHit, truncated bool) {
	var maxID int64
	_ = s.db.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM file_events WHERE sysuser_id IS NULL`).Scan(&maxID)
	n := notice{Cat: "security", Admins: true}
	n.Text = func(l string) string {
		var b strings.Builder
		fmt.Fprintf(&b, "🚨 <b>%s</b>\n\n", esc(tr(l, "sys.title", len(hits))))
		for i, h := range hits {
			if i == 15 {
				fmt.Fprintf(&b, "… %s\n", esc(tr(l, "watch.more", len(hits)-15)))
				break
			}
			mark := ""
			if h.Change == "modified" {
				mark = " ✏️"
			}
			fmt.Fprintf(&b, "%s <code>%s</code>%s\n    <i>%s</i>\n", sysKindIcon[h.Kind], esc(clip(h.Path, 120)), mark, esc(tr(l, "sys.kind."+h.Kind)))
		}
		if truncated {
			fmt.Fprintf(&b, "\n%s\n", esc(tr(l, "watch.truncated")))
		}
		fmt.Fprintf(&b, "\n%s", esc(tr(l, "sys.hint")))
		return b.String()
	}
	n.Keyboard = func(l string) *tgKeyboard {
		return &tgKeyboard{Rows: [][]tgButton{{
			{Text: "✅ " + tr(l, "sys.ack"), Data: fmt.Sprintf("a:0:%d", maxID)},
			btn("🛡 "+tr(l, "tg.v.files"), "files"),
		}}}
	}
	s.notify(n)
}

// handleWatchSystem turns the watch of the server's files on or off. Turned
// on again, it starts afresh.
func (s *Server) handleWatchSystem(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Watch bool `json:"watch"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	st := s.watchSettings()
	st.System = in.Watch
	if err := s.setSetting("files_watch", st); err != nil {
		apiError(w, 500, "internal")
		return
	}
	if !in.Watch {
		_ = s.setSetting("system_watch", sysWatchState{})
	}
	s.audit(r, userFrom(r), "watch.system", "", true, map[bool]string{true: "on", false: "off"}[in.Watch])
	writeJSON(w, 200, map[string]bool{"watch": in.Watch})
}
