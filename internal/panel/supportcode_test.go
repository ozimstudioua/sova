package panel

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSupportCode(t *testing.T) {
	s := testServer(t)
	pub, priv, _ := ed25519.GenerateKey(nil)
	oldKey, oldURL := supportPublicKey, supportURL
	defer func() { supportPublicKey, supportURL = oldKey, oldURL }()
	supportPublicKey = base64.StdEncoding.EncodeToString(pub)
	sign := func(key ed25519.PrivateKey, panel string, until time.Time) string {
		b, _ := json.Marshal(supportCode{Panel: panel, Until: until.Format("2006-01-02")})
		head := supportPrefix + base64.RawURLEncoding.EncodeToString(b)
		return head + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(key, []byte(head)))
	}
	now := time.Now().UTC()
	id := s.panelID()
	if len(id) != 19 || s.panelID() != id {
		t.Fatalf("panel id %q is not kept", id)
	}
	_, other, _ := ed25519.GenerateKey(nil)
	good := sign(priv, id, now.AddDate(0, 1, 0))
	for name, c := range map[string]struct{ code, problem string }{
		"good":          {good, ""},
		"late renewal":  {sign(priv, id, now.AddDate(0, 0, -10)), ""},
		"ended":         {sign(priv, id, now.AddDate(0, 0, -20)), "ended"},
		"another panel": {sign(priv, "AAAA-BBBB-CCCC-DDDD", now.AddDate(0, 1, 0)), "panel"},
		"another key":   {sign(other, id, now.AddDate(0, 1, 0)), "format"},
		"changed":       {good[:len(supportPrefix)+4] + "x" + good[len(supportPrefix)+5:], "format"},
		"junk":          {"SOVA1.", "format"},
		"empty":         {"", "format"},
	} {
		if _, p := readSupportCode(c.code, id, now); p != c.problem {
			t.Errorf("%s: problem %q, want %q", name, p, c.problem)
		}
	}

	if s.supported() || s.branding().public().Clean {
		t.Fatal("supported without a code")
	}
	_ = s.setSetting(supportKey, good)
	if !s.supported() || !s.branding().public().Clean {
		t.Fatal("a good code does nothing")
	}

	var answer string
	status := 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("panel") != id {
			t.Errorf("asked for %q", r.URL)
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{"code": answer})
	}))
	supportURL = srv.URL
	stored := func() string {
		var c string
		s.getSetting(supportKey, &c)
		return c
	}
	for _, bad := range []string{"", "junk", sign(other, id, now.AddDate(2, 0, 0)), sign(priv, id, now.AddDate(0, 0, 3))} {
		answer = bad
		if s.refreshSupportCode(context.Background()); stored() != good {
			t.Fatalf("replaced by %q", bad)
		}
	}
	answer = sign(priv, id, now.AddDate(1, 0, 0))
	if s.refreshSupportCode(context.Background()); stored() != answer {
		t.Fatal("a renewed code was not taken")
	}
	// The site is gone: the code stays good.
	srv.Close()
	if s.refreshSupportCode(context.Background()); !s.supported() {
		t.Fatal("the code was lost with the site")
	}
}
