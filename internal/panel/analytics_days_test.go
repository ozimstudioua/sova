package panel

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAnalyticsDays(t *testing.T) {
	s, f := twoClients(t)
	pub, priv, _ := ed25519.GenerateKey(nil)
	key, dir := supportPublicKey, modulesDir
	supportPublicKey, modulesDir = base64.StdEncoding.EncodeToString(pub), t.TempDir()
	defer func() { supportPublicKey, modulesDir = key, dir }()
	os.Mkdir(filepath.Join(modulesDir, "analytics"), 0o755)
	os.WriteFile(filepath.Join(modulesDir, "analytics", "module.json"), []byte(`{"name":"analytics","version":"0.2.0","clients":true}`), 0o644)
	s.must(t, "UPDATE sites SET status='active',enabled=1,mode='php_fpm'")
	s.must(t, "UPDATE sites SET analytics_meter=1 WHERE id=1")
	if s.countDays(t.Context(), time.Now()) || len(f.all("site.log")) != 0 {
		t.Fatal("counted without a license")
	}
	if err := s.setSetting(licenseKey, signLicense(priv, s.panelID(), map[string]string{"analytics": "2099-01-01"})); err != nil {
		t.Fatal(err)
	}
	var days struct {
		Start int64
		Group int
		Days  []json.RawMessage
	}
	reports := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/days" {
			json.NewDecoder(r.Body).Decode(&days)
		} else {
			reports++
		}
		w.Write([]byte(`{"views":3}`))
	}))
	defer server.Close()
	moduleTransports.Store("analytics", &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", server.Listener.Addr().String())
	}})
	defer moduleTransports.Delete("analytics")

	now := nowLocal()
	if !s.countDays(t.Context(), now) || len(f.all("site.log")) != 20 || reports != 30 {
		t.Fatal(len(f.all("site.log")), reports)
	}
	for s.countDays(t.Context(), now) {
	}
	var n, meters int
	s.db.QueryRow("SELECT COUNT(*),SUM(meter) FROM analytics_days").Scan(&n, &meters)
	if n != 3*analyticsBack || meters != analyticsBack {
		t.Fatal(n, meters)
	}
	asked := len(f.all("site.log"))
	s.countDays(t.Context(), now)
	if len(f.all("site.log")) != asked {
		t.Fatal("counted twice")
	}

	ask := func(u *User, query string, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/?"+query, nil)
		r.SetPathValue("id", "1")
		s.siteReport("analytics")(w, r.WithContext(context.WithValue(r.Context(), ctxUser, u)))
		if w.Code != want {
			t.Fatalf("%s: %d %s", query, w.Code, w.Body)
		}
	}
	ask(tAdmin, "days=5", 400)
	ask(tBohd, "days=91", 403)
	ask(tAdmin, "days=91", 200)
	have := 0
	for _, d := range days.Days {
		if string(d) != "null" {
			have++
		}
	}
	if len(days.Days) != 182 || have != analyticsBack+1 || days.Group != 1 || string(days.Days[181]) == "null" {
		t.Fatal(len(days.Days), have, days.Group)
	}
	s.must(t, "DELETE FROM sites WHERE id=1")
	if s.db.QueryRow("SELECT COUNT(*) FROM analytics_days WHERE site_id=1").Scan(&n); n != 0 {
		t.Fatal("the days of a deleted site stay")
	}
}

func TestWebPRound(t *testing.T) {
	s, f := twoClients(t)
	f.data = map[string]any{"site.webp": map[string]any{"files": 4, "saved": 900, "waiting": 2}}
	s.must(t, "UPDATE sites SET status='active',enabled=1,mode='php_fpm',speed_webp=1 WHERE id=1")
	if !s.webpRound(t.Context()) || len(f.all("site.webp")) != 1 {
		t.Fatal(f.all("site.webp"))
	}
	if w := s.webpState(&Site{ID: 1}); w.Files != 4 || w.Saved != 900 || w.At == 0 || w.Error != "" {
		t.Fatal(w)
	}
	s.must(t, "UPDATE sites SET speed_webp=0")
	s.webpRound(t.Context())
	if w := s.webpState(&Site{ID: 1}); w.At != 0 || s.webpRound(t.Context()) || len(f.all("site.webp")) != 2 {
		t.Fatal(w, f.all("site.webp"))
	}
}
