package panel

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"sova/internal/agent"
	"sova/internal/sysinfo"
)

// Signing in to Dropbox and Google Drive for backups.
//
// The panel needs no public address for it. Dropbox shows the user a code
// to paste here (PKCE, no redirect); Google shows a page where the user
// types the code the panel gives (the "TV and limited input" flow). The app
// the two ask the user to trust is one the administrator registers once;
// it sees only the files it made itself.

type CloudApps struct {
	DropboxKey   string `json:"dropbox_key"`
	GoogleID     string `json:"google_id"`
	GoogleSecret string `json:"google_secret"`
}

const googleScope = "https://www.googleapis.com/auth/drive.file"

// Variables so tests can stand in for the services.
var (
	dropboxSite    = "https://www.dropbox.com"
	dropboxAPIBase = "https://api.dropboxapi.com"
	googleOAuth    = "https://oauth2.googleapis.com"
	googleAPIBase  = "https://www.googleapis.com"
)

func isCloud(kind string) bool { return kind == "dropbox" || kind == "gdrive" }

func (s *Server) cloudApps() CloudApps {
	var a CloudApps
	s.getSetting("cloud_apps", &a)
	return a
}

func (a CloudApps) has() map[string]bool {
	return map[string]bool{"dropbox": a.DropboxKey != "", "gdrive": a.GoogleID != "" && a.GoogleSecret != ""}
}

func (a CloudApps) public() CloudApps {
	if a.GoogleSecret != "" {
		a.GoogleSecret = secretMask
	}
	return a
}

var (
	dropboxKeyRe = regexp.MustCompile(`^[a-z0-9]{10,40}$`)
	googleIDRe   = regexp.MustCompile(`^[0-9A-Za-z-]{10,120}\.apps\.googleusercontent\.com$`)
	googleKeyRe  = regexp.MustCompile(`^[A-Za-z0-9_-]{10,120}$`)
)

func (s *Server) handleCloudApps(w http.ResponseWriter, r *http.Request) {
	var in CloudApps
	if !readJSON(w, r, &in) {
		return
	}
	in.DropboxKey, in.GoogleID, in.GoogleSecret = strings.TrimSpace(in.DropboxKey), strings.TrimSpace(in.GoogleID), strings.TrimSpace(in.GoogleSecret)
	if in.GoogleSecret == secretMask {
		in.GoogleSecret = s.cloudApps().GoogleSecret
	}
	if in.DropboxKey != "" && !dropboxKeyRe.MatchString(in.DropboxKey) {
		apiError(w, 400, "cloud_app_dropbox")
		return
	}
	if (in.GoogleID != "" || in.GoogleSecret != "") && (!googleIDRe.MatchString(in.GoogleID) || !googleKeyRe.MatchString(in.GoogleSecret)) {
		apiError(w, 400, "cloud_app_google")
		return
	}
	if err := s.setSetting("cloud_apps", in); err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, userFrom(r), "backup.cloud_apps", "", true, "")
	writeJSON(w, 200, in.public())
}

// cloudFlow is one sign-in under way.
type cloudFlow struct {
	user     int64
	kind     string
	storage  int64  // the storage whose account is connected again; 0: a new one
	app      string // the client id it began with
	verifier string // Dropbox
	device   string // Google
	every    time.Duration
	next     time.Time
	expires  time.Time
	busy     bool
}

type cloudPending struct {
	mu    sync.Mutex
	flows map[string]*cloudFlow
}

func (p *cloudPending) add(f *cloudFlow) string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	key := hex.EncodeToString(b)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.flows == nil {
		p.flows = map[string]*cloudFlow{}
	}
	for k, x := range p.flows {
		// One at a time for each user: the last begun.
		if time.Now().After(x.expires) || (x.user == f.user && x.kind == f.kind) {
			delete(p.flows, k)
		}
	}
	p.flows[key] = f
	return key
}

func (p *cloudPending) drop(key string) {
	p.mu.Lock()
	delete(p.flows, key)
	p.mu.Unlock()
}

// take hands the flow to one request at a time.
func (p *cloudPending) take(key string, user int64) (f *cloudFlow, busy bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	f = p.flows[key]
	if f == nil || f.user != user || time.Now().After(f.expires) {
		return nil, false
	}
	if f.busy {
		return f, true
	}
	f.busy = true
	return f, false
}

func (p *cloudPending) release(f *cloudFlow) {
	p.mu.Lock()
	f.busy = false
	p.mu.Unlock()
}

// mayAddStorage: the code of the refusal, or "".
func (s *Server) mayAddStorage(u *User) string {
	if u.IsAdmin() {
		return ""
	}
	if !s.clientBackups().Own {
		return "backups_own_off"
	}
	var n int
	if s.db.QueryRow(`SELECT COUNT(*) FROM backup_storages WHERE user_id = ?`, u.ID).Scan(&n) != nil {
		return "internal"
	}
	if n >= clientMaxStorages {
		return "backup_too_many_storages"
	}
	return ""
}

var cloudHTTP = &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// cloudForm posts a form; an answer that is not 2xx gives its "error" too.
func cloudForm(ctx context.Context, u string, form url.Values, out any) (code string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return cloudDo(req, out)
}

func cloudDo(req *http.Request, out any) (code string, err error) {
	resp, err := cloudHTTP.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // without the address
		}
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != 200 {
		var e struct {
			Error       json.RawMessage `json:"error"`
			Code        string          `json:"error_code"`
			Description string          `json:"error_description"`
			Summary     string          `json:"error_summary"`
		}
		_ = json.Unmarshal(b, &e)
		var code string
		var g struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(e.Error, &code) != nil {
			_ = json.Unmarshal(e.Error, &g)
		}
		if code == "" {
			code = e.Code
		}
		for _, d := range []string{e.Description, e.Summary, g.Message, code} {
			if d != "" {
				return code, fmt.Errorf("HTTP %d: %s", resp.StatusCode, clip(d, 300))
			}
		}
		return code, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return "", json.Unmarshal(b, out)
}

func (s *Server) handleCloudStart(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Type      string `json:"type"`
		StorageID int64  `json:"storage_id"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	u := userFrom(r)
	apps := s.cloudApps()
	if !isCloud(in.Type) || !apps.has()[in.Type] {
		apiError(w, 409, "cloud_not_set_up")
		return
	}
	if in.StorageID != 0 {
		if st, err := s.ownStorage(u, in.StorageID); err != nil || st.Type != in.Type {
			apiError(w, 404, "not_found")
			return
		}
	} else if code := s.mayAddStorage(u); code != "" {
		apiError(w, 403, code)
		return
	}
	f := &cloudFlow{user: u.ID, kind: in.Type, storage: in.StorageID, expires: time.Now().Add(15 * time.Minute)}
	if in.Type == "dropbox" {
		b := make([]byte, 48)
		_, _ = rand.Read(b)
		f.app, f.verifier = apps.DropboxKey, base64.RawURLEncoding.EncodeToString(b)
		sum := sha256.Sum256([]byte(f.verifier))
		q := url.Values{"client_id": {f.app}, "response_type": {"code"}, "token_access_type": {"offline"},
			"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}}
		writeJSON(w, 200, map[string]any{"key": s.cloud.add(f), "url": dropboxSite + "/oauth2/authorize?" + q.Encode()})
		return
	}
	f.app = apps.GoogleID
	var d struct {
		Device   string `json:"device_code"`
		User     string `json:"user_code"`
		URL      string `json:"verification_url"`
		Expires  int64  `json:"expires_in"`
		Interval int64  `json:"interval"`
	}
	if code, err := cloudForm(r.Context(), googleOAuth+"/device/code", url.Values{"client_id": {f.app}, "scope": {googleScope}}, &d); err != nil {
		if code == "invalid_client" || code == "unauthorized_client" {
			apiError(w, 502, "cloud_google_client")
			return
		}
		apiError(w, 502, "cloud_failed", err.Error())
		return
	}
	// The page the user is sent to is Google's, whatever the answer says.
	if v, err := url.Parse(d.URL); err != nil || v.Scheme != "https" || (v.Host != "www.google.com" && v.Host != "google.com") || d.Device == "" {
		d.URL = "https://www.google.com/device"
	}
	if d.Device == "" || d.User == "" {
		apiError(w, 502, "cloud_failed", "no code")
		return
	}
	f.device, f.every = d.Device, time.Duration(max(d.Interval, 5))*time.Second
	f.expires, f.next = time.Now().Add(time.Duration(min(max(d.Expires, 60), 3600))*time.Second), time.Now().Add(f.every)
	writeJSON(w, 200, map[string]any{"key": s.cloud.add(f), "url": d.URL, "code": d.User, "interval": int(f.every / time.Second)})
}

type cloudToken struct {
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
	Scope   string `json:"scope"`
}

// handleCloudFinish ends a sign-in: Dropbox with the code the user pasted;
// for Google it is asked again and again until the user has agreed.
func (s *Server) handleCloudFinish(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Key  string `json:"key"`
		Code string `json:"code"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	u := userFrom(r)
	f, busy := s.cloud.take(in.Key, u.ID)
	if f == nil {
		apiError(w, 410, "cloud_expired")
		return
	}
	if busy {
		writeJSON(w, 200, map[string]any{"pending": true})
		return
	}
	defer s.cloud.release(f)
	apps := s.cloudApps()
	var tok cloudToken
	c := agent.BackupTarget{Type: f.kind, ClientID: f.app}
	if f.kind == "dropbox" {
		code := strings.TrimSpace(in.Code)
		if code == "" || len(code) > 500 {
			apiError(w, 400, "cloud_code_wrong")
			return
		}
		if ecode, err := cloudForm(r.Context(), dropboxAPIBase+"/oauth2/token", url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {f.app}, "code_verifier": {f.verifier}}, &tok); err != nil {
			if ecode == "invalid_grant" || ecode == "invalid_request" {
				apiError(w, 400, "cloud_code_wrong")
				return
			}
			apiError(w, 502, "cloud_failed", err.Error())
			return
		}
	} else {
		if time.Now().Before(f.next) {
			writeJSON(w, 200, map[string]any{"pending": true})
			return
		}
		f.next = time.Now().Add(f.every)
		if apps.GoogleID != f.app {
			apiError(w, 410, "cloud_expired")
			return
		}
		c.ClientSecret = apps.GoogleSecret
		ecode, err := cloudForm(r.Context(), googleOAuth+"/token", url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}, "device_code": {f.device},
			"client_id": {f.app}, "client_secret": {c.ClientSecret}}, &tok)
		switch {
		case ecode == "slow_down":
			f.every += 5 * time.Second
			fallthrough
		case ecode == "authorization_pending":
			writeJSON(w, 200, map[string]any{"pending": true})
			return
		case ecode == "access_denied":
			s.cloud.drop(in.Key)
			apiError(w, 400, "cloud_denied")
			return
		case ecode == "expired_token" || ecode == "invalid_grant":
			s.cloud.drop(in.Key)
			apiError(w, 410, "cloud_expired")
			return
		case ecode == "invalid_client":
			apiError(w, 502, "cloud_google_client")
			return
		case err != nil:
			apiError(w, 502, "cloud_failed", err.Error())
			return
		}
		if !strings.Contains(" "+tok.Scope+" ", " "+googleScope+" ") {
			// The box that lets SOVA keep files was left unticked.
			s.cloud.drop(in.Key)
			apiError(w, 400, "cloud_no_access")
			return
		}
	}
	// Either way the code is spent.
	s.cloud.drop(in.Key)
	if tok.Access == "" || tok.Refresh == "" {
		apiError(w, 502, "cloud_failed", "no lasting access was given")
		return
	}
	c.RefreshToken = tok.Refresh
	var err error
	if c.AccountID, c.Account, err = cloudAccount(r.Context(), f.kind, tok.Access); err != nil {
		apiError(w, 502, "cloud_failed", err.Error())
		return
	}
	s.saveCloud(w, r, u, f, c)
}

func cloudAccount(ctx context.Context, kind, access string) (id, label string, err error) {
	var req *http.Request
	if kind == "dropbox" {
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, dropboxAPIBase+"/2/users/get_current_account", strings.NewReader("null"))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
		}
	} else {
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, googleAPIBase+"/drive/v3/about?fields=user(permissionId,emailAddress)", nil)
	}
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Authorization", "Bearer "+access)
	var a struct {
		ID    string `json:"account_id"`
		Email string `json:"email"`
		User  struct {
			ID    string `json:"permissionId"`
			Email string `json:"emailAddress"`
		} `json:"user"`
	}
	if _, err := cloudDo(req, &a); err != nil {
		return "", "", err
	}
	if kind != "dropbox" {
		a.ID, a.Email = a.User.ID, a.User.Email
	}
	if a.ID == "" {
		return "", "", errors.New("the account did not say who it is")
	}
	return a.ID, a.Email, nil
}

var notFolder = regexp.MustCompile(`[^a-z0-9.-]+`)

// cloudFolder is this server's folder in an account several servers may share.
func cloudFolder() string {
	h := sysinfo.Hostname()
	h = strings.Trim(notFolder.ReplaceAllString(strings.ToLower(h), "-"), "-.")
	for strings.Contains(h, "..") {
		h = strings.ReplaceAll(h, "..", ".")
	}
	if h == "" {
		h = "server"
	}
	return h[:min(len(h), 80)]
}

func (s *Server) saveCloud(w http.ResponseWriter, r *http.Request, u *User, f *cloudFlow, c agent.BackupTarget) {
	c.Path = cloudFolder()
	name := map[string]string{"dropbox": "Dropbox", "gdrive": "Google Drive"}[f.kind]
	id, ugen, gen := f.storage, s.userGenOf(u.ID), ""
	if id != 0 {
		old, err := s.ownStorage(u, id)
		if err != nil || old.Type != f.kind {
			apiError(w, 404, "not_found")
			return
		}
		var copies int
		if s.db.QueryRow(`SELECT COUNT(*) FROM backups WHERE storage_id = ?`, id).Scan(&copies) != nil {
			apiError(w, 500, "internal")
			return
		}
		if old.Config.AccountID != c.AccountID && copies > 0 {
			// The copies made so far lie in the other one.
			apiError(w, 409, "cloud_other_account", old.Config.Account)
			return
		}
		c.Path, name, gen = old.Config.Path, old.Name, old.gen
	}
	// Prove it works before saving.
	if err := s.agent.CallTimeout(r.Context(), 90*time.Second, "backup.test", c, nil); err != nil {
		apiError(w, 400, "storage_failed", err.Error())
		return
	}
	c.ClientSecret = ""
	cfg, _ := json.Marshal(c)
	var err error
	action := "backup.storage_update"
	if id != 0 {
		// The check took its time: this very storage, still theirs, and no
		// copy has gone to the other account meanwhile.
		var res sql.Result
		res, err = s.db.Exec(`UPDATE backup_storages SET config = ? WHERE id = ? AND gen = ? AND type = ? AND user_id IS ?
			AND (json_extract(config, '$.account_id') = ? OR NOT EXISTS (SELECT 1 FROM backups WHERE storage_id = backup_storages.id))`,
			string(cfg), id, gen, f.kind, ownerOf(u), c.AccountID)
		if err == nil {
			if n, _ := res.RowsAffected(); n != 1 {
				apiError(w, 409, "storage_changed")
				return
			}
		}
	} else {
		action = "backup.storage_create"
		if code := s.mayAddStorage(u); code != "" {
			apiError(w, 403, code)
			return
		}
		id, err = s.addStorage(u, ugen, name, f.kind, string(cfg))
	}
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, u, action, name, true, f.kind)
	writeJSON(w, 200, map[string]any{"id": id, "account": c.Account})
}
