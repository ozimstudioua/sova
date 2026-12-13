package panel

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base32"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Support codes. Someone who pays for support gets a code for their panel;
// with it the footer no longer says "runs on SOVA". Nothing else depends on
// it: everything in the panel itself is free (modules.go is about additions).
//
// A code is signed by the product site and checked here with the public key
// below, so it works without a connection and whatever happens to that site.
// It names one panel and the day it is paid until. While a code is in use the
// panel asks the site once a day for a newer one, so that a renewal needs no
// typing; when the site does not answer, the code it has stays good.

const (
	supportKey     = "support_code"
	supportIDKey   = "panel_id"
	supportPrefix  = "SOVA1."
	supportGrace   = 14 * 24 * time.Hour // after the paid day, for a late renewal
	supportCodeMax = 600
)

var (
	supportPublicKey = "x0Az1XUCMKyCBVU0G1f+VydhNpJayKOrVO6G2SxSJSU="
	supportURL       = "https://sovacp.pp.ua/api/code"
	supportClient    = &http.Client{Timeout: 15 * time.Second}
	panelIDMu        sync.Mutex
)

type supportCode struct {
	Panel string `json:"p"`
	Until string `json:"u"` // YYYY-MM-DD, the last paid day
}

func (c supportCode) ends() time.Time {
	t, _ := time.Parse("2006-01-02", c.Until)
	return t.Add(24*time.Hour + supportGrace)
}

// panelID names this panel in a support order: random, it says nothing of
// the server. It moves with the panel's own backup.
func (s *Server) panelID() string {
	panelIDMu.Lock()
	defer panelIDMu.Unlock()
	var id string
	if s.getSetting(supportIDKey, &id) && id != "" {
		return id
	}
	b := make([]byte, 10)
	_, _ = rand.Read(b)
	raw := base32.StdEncoding.EncodeToString(b) // 16 characters
	id = raw[:4] + "-" + raw[4:8] + "-" + raw[8:12] + "-" + raw[12:]
	_ = s.setSetting(supportIDKey, id)
	return id
}

// readSupportCode checks a code for this panel; the error is a message key.
func readSupportCode(code, panel string, now time.Time) (supportCode, string) {
	var c supportCode
	body, ok := strings.CutPrefix(code, supportPrefix)
	payload, sig, ok2 := strings.Cut(body, ".")
	if !ok || !ok2 || len(code) > supportCodeMax {
		return c, "format"
	}
	key, _ := base64.StdEncoding.DecodeString(supportPublicKey)
	rawSig, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil || len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, []byte(supportPrefix+payload), rawSig) {
		return c, "format"
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil || json.Unmarshal(raw, &c) != nil {
		return supportCode{}, "format"
	}
	if _, err := time.Parse("2006-01-02", c.Until); err != nil {
		return supportCode{}, "format"
	}
	if c.Panel != panel {
		return c, "panel"
	}
	if !now.Before(c.ends()) {
		return c, "ended"
	}
	return c, ""
}

// supported reports whether a valid code is in place.
func (s *Server) supported() bool {
	var code string
	if !s.getSetting(supportKey, &code) || code == "" {
		return false
	}
	_, problem := readSupportCode(code, s.panelID(), time.Now())
	return problem == ""
}

func (s *Server) handleSupportCode(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"panel": s.panelID(), "active": false}
	var code string
	if s.getSetting(supportKey, &code) && code != "" {
		c, problem := readSupportCode(code, s.panelID(), time.Now())
		out["active"], out["until"], out["problem"] = problem == "", c.Until, problem
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleSupportCodeSave(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Code string `json:"code"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	// Copied from a letter, a code can come with line breaks in it.
	code := strings.Join(strings.Fields(in.Code), "")
	if code != "" {
		if _, problem := readSupportCode(code, s.panelID(), time.Now()); problem != "" {
			apiError(w, 400, "support_code", problem)
			return
		}
	}
	if err := s.setSetting(supportKey, code); err != nil {
		apiError(w, 500, "internal")
		return
	}
	action := "support.code"
	if code == "" {
		action = "support.code_remove"
	}
	s.audit(r, userFrom(r), action, "", true, "")
	s.handleSupportCode(w, r)
}

// refreshSupportCode takes a newer code from the site, if there is one.
func (s *Server) refreshSupportCode(ctx context.Context) {
	var code string
	if !s.getSetting(supportKey, &code) || code == "" {
		return
	}
	id := s.panelID()
	req, err := http.NewRequestWithContext(ctx, "GET", supportURL+"?panel="+url.QueryEscape(id), nil)
	if err != nil {
		return
	}
	req.Header.Set("User-Agent", "sova-panel")
	resp, err := supportClient.Do(req)
	if err != nil {
		return // offline: the code in place goes on
	}
	defer resp.Body.Close()
	var out struct {
		Code string `json:"code"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&out) != nil {
		return
	}
	next, problem := readSupportCode(out.Code, id, time.Now())
	if problem != "" {
		return
	}
	if cur, p := readSupportCode(code, id, time.Now()); p == "" && next.Until <= cur.Until {
		return
	}
	// Only over the code that was read: it may have been removed meanwhile.
	was, _ := json.Marshal(code)
	now, _ := json.Marshal(out.Code)
	res, err := s.db.ExecContext(ctx, `UPDATE settings SET value = ? WHERE key = ? AND value = ?`, string(now), supportKey, string(was))
	if err != nil {
		return
	}
	if n, _ := res.RowsAffected(); n == 1 {
		slog.Info("support code renewed", "until", next.Until)
	}
}

func (s *Server) supportCodeLoop(ctx context.Context) {
	t := time.NewTimer(5 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.refreshSupportCode(ctx)
			t.Reset(24 * time.Hour)
		}
	}
}
