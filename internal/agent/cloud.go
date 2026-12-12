package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
)

// Dropbox and Google Drive as backup storages. Both are signed in to by the
// panel (see panel/cloud.go); here is only the refresh token, exchanged for
// short-lived access tokens as the work goes on. Both see nothing of the
// account but what SOVA itself put there: an app folder in Dropbox, the
// drive.file scope in Google Drive.
//
// In either, a server has a folder of its own (BackupTarget.Path) and a run
// is a folder inside it.

// Where the services are; tests point them at a server of their own.
var (
	dropboxAPI     = "https://api.dropboxapi.com"
	dropboxContent = "https://content.dropboxapi.com"
	googleToken    = "https://oauth2.googleapis.com/token"
	googleAPI      = "https://www.googleapis.com"
)

var (
	cloudChunk      int64 = 32 << 20 // both services want multiples of 256 KB (Dropbox: 4 MB)
	cloudRetryDelay       = 3 * time.Second
)

const cloudTries = 5

var errCloudRevoked = errors.New("access was withdrawn or has expired: connect the account again")

// cloudClient does requests with an access token made from the refresh token.
type cloudClient struct {
	name     string
	t        BackupTarget
	tokenURL string
	http     *http.Client

	mu      sync.Mutex
	access  string
	expires time.Time
}

func newCloudClient(name, tokenURL string, t BackupTarget) *cloudClient {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = 5 * time.Minute
	return &cloudClient{name: name, t: t, tokenURL: tokenURL, http: &http.Client{Transport: tr,
		// Nothing here redirects, and a token is not carried elsewhere.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (c *cloudClient) token(ctx context.Context, fresh bool) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !fresh && c.access != "" && time.Now().Before(c.expires) {
		return c.access, nil
	}
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {c.t.RefreshToken}, "client_id": {c.t.ClientID}}
	if c.t.ClientSecret != "" {
		form.Set("client_secret", c.t.ClientSecret)
	}
	var last error
	for try := 0; try < 3; try++ {
		if err := cloudWait(ctx, try, 0); err != nil {
			return "", err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.tokenURL, strings.NewReader(form.Encode()))
		if err != nil {
			return "", err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := c.http.Do(req)
		if err != nil {
			last = err
			continue
		}
		var out struct {
			AccessToken string `json:"access_token"`
			ExpiresIn   int64  `json:"expires_in"`
			Error       string `json:"error"`
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		_ = json.Unmarshal(b, &out)
		if out.Error == "invalid_grant" {
			return "", fmt.Errorf("%s: %w", c.name, errCloudRevoked)
		}
		if resp.StatusCode != 200 || out.AccessToken == "" {
			last = fmt.Errorf("%s sign-in: HTTP %d %s", c.name, resp.StatusCode, out.Error)
			if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != 429 {
				return "", last
			}
			continue
		}
		c.access = out.AccessToken
		c.expires = time.Now().Add(time.Duration(max(out.ExpiresIn-300, 30)) * time.Second)
		return c.access, nil
	}
	return "", last
}

// cloudError is an answer other than success.
type cloudError struct {
	name   string
	status int
	body   []byte
	retry  time.Duration
}

func (e *cloudError) Error() string {
	// Dropbox says error_summary, Google error.message.
	var d struct {
		Summary string          `json:"error_summary"`
		Error   json.RawMessage `json:"error"`
	}
	msg := ""
	if json.Unmarshal(e.body, &d) == nil {
		msg = d.Summary
		var g struct {
			Message string `json:"message"`
		}
		if msg == "" && json.Unmarshal(d.Error, &g) == nil {
			msg = g.Message
		}
	}
	if msg == "" && len(e.body) > 0 && len(e.body) < 300 && e.body[0] != '<' {
		msg = strings.TrimSpace(string(e.body))
	}
	return strings.TrimSpace(fmt.Sprintf("%s: HTTP %d %s", e.name, e.status, msg))
}

// temporary: worth asking again.
func (e *cloudError) temporary() bool {
	if e.status == 429 || e.status >= 500 {
		return true
	}
	return e.status == 403 && (bytes.Contains(e.body, []byte("ateLimitExceeded")) || bytes.Contains(e.body, []byte("backendError")))
}

func cloudWait(ctx context.Context, try int, after time.Duration) error {
	if try == 0 {
		return ctx.Err()
	}
	d := max(time.Duration(try*try)*cloudRetryDelay, min(after, 5*time.Minute))
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// once sends one request. A status accepted by ok is returned, any other is
// a cloudError.
func (c *cloudClient) once(ctx context.Context, fresh bool, method, u string, hdr map[string]string, body io.Reader, size int64, ok func(int) bool) (*http.Response, error) {
	tok, err := c.token(ctx, fresh)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.ContentLength = size
		if size == 0 {
			req.Body = http.NoBody
		}
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if ok(resp.StatusCode) {
		return resp, nil
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	e := &cloudError{name: c.name, status: resp.StatusCode, body: b}
	if n, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && n > 0 {
		e.retry = time.Duration(n) * time.Second
	}
	return nil, e
}

func ok2xx(code int) bool { return code >= 200 && code < 300 }

// call sends a request whose body can be sent again, and retries what may
// pass: a lost connection, a busy service, an access token gone stale.
func (c *cloudClient) call(ctx context.Context, method, u string, hdr map[string]string, body []byte) (*http.Response, error) {
	var last error
	var after time.Duration
	fresh := false
	for try := 0; try < cloudTries; try++ {
		if err := cloudWait(ctx, try, after); err != nil {
			return nil, err
		}
		var r io.Reader
		if body != nil {
			r = bytes.NewReader(body)
		}
		resp, err := c.once(ctx, fresh, method, u, hdr, r, int64(len(body)), ok2xx)
		if err == nil {
			return resp, nil
		}
		last, after = err, 0
		var ce *cloudError
		if errors.As(err, &ce) {
			if ce.status == 401 && !fresh {
				fresh = true
				continue
			}
			if !ce.temporary() {
				return nil, err
			}
			after = ce.retry
		}
		if errors.Is(err, errCloudRevoked) {
			return nil, err
		}
	}
	return nil, last
}

func (c *cloudClient) json(ctx context.Context, method, u string, in, out any) error {
	var body []byte
	hdr := map[string]string{}
	if in != nil {
		body, _ = json.Marshal(in)
		hdr["Content-Type"] = "application/json"
	}
	resp, err := c.call(ctx, method, u, hdr, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(out)
}

// readerAt: uploads read their pieces again after a failure, so they need a
// file, or something small enough to keep.
func readerAt(r io.Reader, size int64) (io.ReaderAt, error) {
	if ra, ok := r.(io.ReaderAt); ok {
		return ra, nil
	}
	if size > 16<<20 {
		return nil, errors.New("only a file can be uploaded")
	}
	b, err := io.ReadAll(io.LimitReader(r, size))
	return bytes.NewReader(b), err
}

func cloudTarget(t BackupTarget) error {
	if t.ClientID == "" || t.RefreshToken == "" || t.Path == "" || !remotePathRe.MatchString(t.Path) || strings.Contains(t.Path, "..") || strings.Contains(t.Path, "/") {
		return errors.New("the account is not connected")
	}
	return nil
}

// ---------------------------------------------------------------- Dropbox

type dropbox struct {
	*cloudClient
	root string
}

func openDropbox(t BackupTarget) (*dropbox, error) {
	if err := cloudTarget(t); err != nil {
		return nil, err
	}
	return &dropbox{newCloudClient("Dropbox", dropboxAPI+"/oauth2/token", t), "/" + t.Path + "/"}, nil
}

// headerJSON is JSON that may stand in an HTTP header: ASCII only.
func headerJSON(v any) string {
	b, _ := json.Marshal(v)
	var sb strings.Builder
	for _, r := range string(b) {
		switch {
		case r < 0x7f:
			sb.WriteRune(r)
		case r > 0xffff:
			hi, lo := utf16.EncodeRune(r)
			fmt.Fprintf(&sb, `\u%04x\u%04x`, hi, lo)
		default:
			fmt.Fprintf(&sb, `\u%04x`, r)
		}
	}
	return sb.String()
}

func (d *dropbox) content(ctx context.Context, op string, arg any, body []byte) (*http.Response, error) {
	h := map[string]string{"Dropbox-API-Arg": headerJSON(arg)}
	if body != nil {
		h["Content-Type"] = "application/octet-stream"
	}
	return d.call(ctx, http.MethodPost, dropboxContent+"/2/files/"+op, h, body)
}

func (d *dropbox) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	src, err := readerAt(r, size)
	if err != nil {
		return err
	}
	resp, err := d.content(ctx, "upload_session/start", map[string]any{"close": false}, []byte{})
	if err != nil {
		return err
	}
	var ses struct {
		ID string `json:"session_id"`
	}
	err = json.NewDecoder(resp.Body).Decode(&ses)
	resp.Body.Close()
	if err != nil || ses.ID == "" {
		return errors.New("Dropbox: the upload did not start")
	}
	buf := make([]byte, min(cloudChunk, max(size, 1)))
	for off := int64(0); off < size; {
		n := min(int64(len(buf)), size-off)
		if _, err := src.ReadAt(buf[:n], off); err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		resp, err := d.content(ctx, "upload_session/append_v2",
			map[string]any{"cursor": map[string]any{"session_id": ses.ID, "offset": off}, "close": false}, buf[:n])
		var ce *cloudError
		if errors.As(err, &ce) {
			// A piece that did arrive although its answer was lost: go on
			// from where Dropbox is.
			var w struct {
				Error struct {
					Tag     string `json:".tag"`
					Correct int64  `json:"correct_offset"`
				} `json:"error"`
			}
			if json.Unmarshal(ce.body, &w) == nil && w.Error.Tag == "incorrect_offset" && w.Error.Correct > off && w.Error.Correct <= size {
				off = w.Error.Correct
				continue
			}
		}
		if err != nil {
			return err
		}
		resp.Body.Close()
		off += n
	}
	resp, err = d.content(ctx, "upload_session/finish", map[string]any{
		"cursor": map[string]any{"session_id": ses.ID, "offset": size},
		"commit": map[string]any{"path": d.root + key, "mode": "overwrite", "mute": true},
	}, []byte{})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var meta struct {
		Size int64 `json:"size"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&meta); err != nil {
		return err
	}
	if meta.Size != size {
		return fmt.Errorf("Dropbox kept %d bytes of %d", meta.Size, size)
	}
	return nil
}

func (d *dropbox) Get(ctx context.Context, key string, w io.Writer) error {
	resp, err := d.content(ctx, "download", map[string]any{"path": d.root + key}, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, err = io.Copy(w, resp.Body)
	return err
}

func (d *dropbox) DeleteRun(ctx context.Context, run string) error {
	err := d.json(ctx, http.MethodPost, dropboxAPI+"/2/files/delete_v2", map[string]string{"path": d.root + run}, nil)
	var ce *cloudError
	if errors.As(err, &ce) && ce.status == 409 && bytes.Contains(ce.body, []byte("not_found")) {
		return nil
	}
	return err
}

func (d *dropbox) Close() error { d.http.CloseIdleConnections(); return nil }

// ---------------------------------------------------------------- Google Drive

// gdrive finds its folders by a mark of its own (appProperties), not by
// name: the account's owner may rename or move them.
type gdrive struct {
	*cloudClient
	server string
	made   map[string]string // what this client made itself: listings may lag behind
}

const gFolder = "application/vnd.google-apps.folder"

func openGDrive(t BackupTarget) (*gdrive, error) {
	if err := cloudTarget(t); err != nil {
		return nil, err
	}
	return &gdrive{newCloudClient("Google Drive", googleToken, t), t.Path, map[string]string{}}, nil
}

type gFile struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Size string `json:"size"`
}

func gQuote(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

func (g *gdrive) find(ctx context.Context, q string) ([]gFile, error) {
	var all []gFile
	page := ""
	for i := 0; i < 100; i++ {
		v := url.Values{"q": {q + " and trashed = false"}, "fields": {"nextPageToken,files(id,name,size)"}, "pageSize": {"100"}, "orderBy": {"createdTime desc"}}
		if page != "" {
			v.Set("pageToken", page)
		}
		var out struct {
			Next  string  `json:"nextPageToken"`
			Files []gFile `json:"files"`
		}
		if err := g.json(ctx, http.MethodGet, googleAPI+"/drive/v3/files?"+v.Encode(), nil, &out); err != nil {
			return nil, err
		}
		all = append(all, out.Files...)
		if page = out.Next; page == "" {
			return all, nil
		}
	}
	return nil, errors.New("Google Drive: the listing does not end")
}

// marked is the query for this server's folder, or for a run's when run is set.
func (g *gdrive) marked(run string) string {
	prop := func(k, v string) string {
		return "appProperties has { key=" + gQuote(k) + " and value=" + gQuote(v) + " }"
	}
	kind := "server"
	if run != "" {
		kind = "run"
	}
	q := prop("sovaServer", g.server) + " and " + prop("sovaKind", kind)
	if run != "" {
		q += " and " + prop("sovaRun", run)
	}
	return q
}

func (g *gdrive) folder(ctx context.Context, name, run, parent string) (string, error) {
	if id := g.made[run]; id != "" {
		return id, nil
	}
	have, err := g.find(ctx, g.marked(run))
	if err != nil {
		return "", err
	}
	if len(have) > 0 {
		g.made[run] = have[0].ID
		return have[0].ID, nil
	}
	props := map[string]string{"sovaServer": g.server, "sovaKind": "server"}
	if run != "" {
		props["sovaKind"], props["sovaRun"] = "run", run
	}
	meta := map[string]any{"name": name, "mimeType": gFolder, "appProperties": props}
	if parent != "" {
		meta["parents"] = []string{parent}
	}
	var f gFile
	if err := g.json(ctx, http.MethodPost, googleAPI+"/drive/v3/files?fields=id", meta, &f); err != nil {
		return "", err
	}
	if f.ID == "" {
		return "", errors.New("Google Drive: the folder was not made")
	}
	g.made[run] = f.ID
	return f.ID, nil
}

func (g *gdrive) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	run, file, _ := strings.Cut(key, "/")
	src, err := readerAt(r, size)
	if err != nil {
		return err
	}
	root, err := g.folder(ctx, "SOVA backups: "+g.server, "", "")
	if err != nil {
		return err
	}
	dir, err := g.folder(ctx, run, run, root)
	if err != nil {
		return err
	}
	meta, _ := json.Marshal(map[string]any{"name": file, "parents": []string{dir}})
	resp, err := g.call(ctx, http.MethodPost, googleAPI+"/upload/drive/v3/files?uploadType=resumable&fields=id,size",
		map[string]string{"Content-Type": "application/json; charset=UTF-8", "X-Upload-Content-Type": "application/octet-stream", "X-Upload-Content-Length": strconv.FormatInt(size, 10)}, meta)
	if err != nil {
		return err
	}
	resp.Body.Close()
	session := resp.Header.Get("Location")
	if session == "" {
		return errors.New("Google Drive: the upload did not start")
	}
	buf := make([]byte, min(cloudChunk, max(size, 1)))
	accept := func(c int) bool { return ok2xx(c) || c == 308 }
	// next reads where the upload stands from a 308: "Range: bytes=0-N".
	next := func(resp *http.Response) int64 {
		_, v, ok := strings.Cut(resp.Header.Get("Range"), "-")
		n, err := strconv.ParseInt(v, 10, 64)
		if !ok || err != nil {
			return 0
		}
		return n + 1
	}
	send := func(off int64, ask, fresh bool) (*http.Response, error) {
		if ask { // what has arrived so far?
			return g.once(ctx, fresh, http.MethodPut, session, map[string]string{"Content-Range": fmt.Sprintf("bytes */%d", size)}, http.NoBody, 0, accept)
		}
		n := min(int64(len(buf)), size-off)
		if _, err := src.ReadAt(buf[:n], off); err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("%w: %w", errReadArchive, err)
		}
		rng := fmt.Sprintf("bytes %d-%d/%d", off, off+n-1, size)
		if size == 0 {
			rng = "bytes */0"
		}
		return g.once(ctx, fresh, http.MethodPut, session, map[string]string{"Content-Range": rng}, bytes.NewReader(buf[:n]), n, accept)
	}
	var off int64
	var after time.Duration
	fails := 0 // in a row, without the upload moving on
	ask, fresh := false, false
	for {
		if err := cloudWait(ctx, fails, after); err != nil {
			return err
		}
		resp, err := send(off, ask, fresh)
		fresh, after = false, 0
		if err != nil {
			var ce *cloudError
			if errors.As(err, &ce) {
				if ce.status != 401 && !ce.temporary() {
					return err
				}
				fresh, after = ce.status == 401, ce.retry
			}
			if fails++; fails >= cloudTries || errors.Is(err, errCloudRevoked) || errors.Is(err, errReadArchive) {
				return err
			}
			ask = true
			continue
		}
		if resp.StatusCode == 308 {
			at := next(resp)
			resp.Body.Close()
			switch {
			case at > size || (at == size && size > 0 && fails >= cloudTries):
				return errors.New("Google Drive: the upload lost its place")
			case at > off:
				fails = 0
			case !ask:
				if fails++; fails >= cloudTries {
					return errors.New("Google Drive: the upload does not move on")
				}
			}
			// All of it there and still not finished: ask again.
			off, ask = at, at == size && size > 0
			if ask {
				fails++
			}
			continue
		}
		var f gFile
		err = json.NewDecoder(resp.Body).Decode(&f)
		resp.Body.Close()
		if err != nil {
			return err
		}
		if f.Size != strconv.FormatInt(size, 10) {
			return fmt.Errorf("Google Drive kept %s bytes of %d", f.Size, size)
		}
		g.made[key] = f.ID
		return nil
	}
}

var errReadArchive = errors.New("reading the archive")

func (g *gdrive) Get(ctx context.Context, key string, w io.Writer) error {
	id := g.made[key]
	if id == "" {
		run, file, _ := strings.Cut(key, "/")
		dirs, err := g.find(ctx, g.marked(run))
		if err != nil {
			return err
		}
		for _, d := range dirs {
			files, err := g.find(ctx, gQuote(d.ID)+" in parents and name = "+gQuote(file))
			if err != nil {
				return err
			}
			if len(files) > 0 {
				id = files[0].ID
				break
			}
		}
	}
	if id == "" {
		return errors.New("Google Drive: the file is not there (deleted or in the trash)")
	}
	resp, err := g.call(ctx, http.MethodGet, googleAPI+"/drive/v3/files/"+url.PathEscape(id)+"?alt=media", nil, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, err = io.Copy(w, resp.Body)
	return err
}

func (g *gdrive) DeleteRun(ctx context.Context, run string) error {
	dirs, err := g.find(ctx, g.marked(run))
	if err != nil {
		return err
	}
	if id := g.made[run]; id != "" {
		dirs = append(dirs, gFile{ID: id})
		delete(g.made, run)
	}
	for _, d := range dirs {
		// Past the trash, which takes the account's space too.
		err := g.json(ctx, http.MethodDelete, googleAPI+"/drive/v3/files/"+url.PathEscape(d.ID), nil, nil)
		var ce *cloudError
		if err != nil && !(errors.As(err, &ce) && ce.status == 404) {
			return err
		}
	}
	return nil
}

func (g *gdrive) Close() error { g.http.CloseIdleConnections(); return nil }
