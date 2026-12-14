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
	os.WriteFile(filepath.Join(modulesDir, "analytics", "module.json"), []byte(`{"name":"analytics","version":"0.1.2","clients":true}`), 0o644)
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
	reports, answer := 0, `{"requests":5,"views":3}`
	type curve struct {
		Hours bool
		Days  []curveDay
	}
	var got curve
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/days":
			json.NewDecoder(r.Body).Decode(&days)
		case "/curve":
			got = curve{}
			json.NewDecoder(r.Body).Decode(&got)
		default:
			reports++
		}
		w.Write([]byte(answer))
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

	// The curve: a week with today, then one that is partly kept.
	date := func(ago int) string { return midnight(now).AddDate(0, 0, -ago).Format("2006-01-02") }
	ask(tBohd, "curve="+date(6)+"&days=7", 403)
	for _, bad := range []string{"curve=x&days=7", "curve=" + date(6) + "&days=0", "curve=" + date(30) + "&days=30&hours=1", "curve=" + date(-5) + "&days=1", "curve=1999-01-01&days=7"} {
		ask(tAdmin, bad, 400)
	}
	ask(tAdmin, "curve="+date(6)+"&days=7&hours=1", 200)
	if !got.Hours || len(got.Days) != 7 || got.Days[6].Until < 1 || got.Days[5].Until != 0 || string(got.Days[0].Report) == "null" || string(got.Days[6].Report) == "null" {
		t.Fatal(got)
	}
	ask(tAdmin, "curve="+date(57)+"&days=7", 200)
	if got.Hours || string(got.Days[1].Report) != "null" || string(got.Days[2].Report) == "null" {
		t.Fatal(got)
	}

	// A module that counts by the hour goes over the kept days once, and a log
	// that has lost a part of a day does not spoil it.
	os.WriteFile(filepath.Join(modulesDir, "analytics", "module.json"), []byte(`{"name":"analytics","version":"0.1.3","clients":true}`), 0o644)
	answer = `{"requests":5,"views":4}`
	s.countDays(t.Context(), now)
	answer = `{"requests":2,"views":1}`
	for s.countDays(t.Context(), now) {
	}
	views := map[string]int{}
	for day, r := range s.storedDays(1, true, now.AddDate(0, 0, -60), now) {
		var v struct{ Views int }
		json.Unmarshal(r, &v)
		views[day] = v.Views
	}
	s.db.QueryRow("SELECT COUNT(*),SUM(hours) FROM analytics_days").Scan(&n, &meters)
	if n != 3*analyticsBack || meters != n || len(views) != analyticsBack || views[date(1)] != 4 || views[date(40)] != 3 {
		t.Fatal(n, meters, views)
	}
	asked = len(f.all("site.log"))
	if s.countDays(t.Context(), now) || len(f.all("site.log")) != asked {
		t.Fatal("counted again")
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
