package panel

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMonthlyReport(t *testing.T) {
	s, f := twoClients(t)
	pub, priv, _ := ed25519.GenerateKey(nil)
	key, dir := supportPublicKey, modulesDir
	supportPublicKey, modulesDir = base64.StdEncoding.EncodeToString(pub), t.TempDir()
	defer func() { supportPublicKey, modulesDir = key, dir }()
	os.Mkdir(filepath.Join(modulesDir, "analytics"), 0o755)
	os.WriteFile(filepath.Join(modulesDir, "analytics", "module.json"), []byte(`{"name":"analytics","version":"0.2.0","clients":true}`), 0o644)
	if err := s.setSetting(licenseKey, signLicense(priv, s.panelID(), map[string]string{"analytics": "2099-01-01"})); err != nil {
		t.Fatal(err)
	}
	s.must(t, "UPDATE sites SET status='active',enabled=1,mode='php_fpm'")
	s.must(t, "UPDATE users SET analytics='on',email='anna@client.test',lang='uk' WHERE id=7")

	var asked struct {
		Domain, First, Last, Lang string
		Start                     int64
		Before                    int
		Whole, Meter              bool
		Days                      []json.RawMessage
		Brand                     struct{ Name, Accent, Logo, Made string }
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/pdf" {
			t.Error(r.URL.Path)
		}
		asked.Days = nil
		json.NewDecoder(r.Body).Decode(&asked)
		w.Write([]byte("%PDF-1.3 report"))
	}))
	defer server.Close()
	moduleTransports.Store("analytics", &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", server.Listener.Addr().String())
	}})
	defer moduleTransports.Delete("analytics")

	day := func(d time.Time, meter, signals int) {
		var b bytes.Buffer
		gz := gzip.NewWriter(&b)
		fmt.Fprintf(gz, `{"views":3,"Signals":%d}`, signals)
		gz.Close()
		if _, err := s.db.Exec("INSERT INTO analytics_days(site_id,day,meter,report) VALUES(1,?,?,?)", d.Format("2006-01-02"), meter, b.Bytes()); err != nil {
			t.Fatal(err)
		}
	}
	at := func(m time.Month, d, h int) time.Time { return time.Date(2026, m, d, h, 0, 0, 0, localZone()) }
	for d := at(1, 20, 0); d.Before(at(3, 11, 0)); d = d.AddDate(0, 0, 1) {
		day(d, 0, 0)
	}
	x, err := scanSite(s.db.QueryRow("SELECT " + siteCols + siteFrom + "WHERE s.id=1"))
	if err != nil {
		t.Fatal(err)
	}
	// A whole month after a longer one, and one that lasts, after a shorter one.
	if _, err := s.monthPDF(t.Context(), nil, x, "2026-02", "uk", false, at(3, 11, 9)); err != nil || asked.Before != 31 || len(asked.Days) != 59 || !asked.Whole || asked.First != "2026-02-01" || asked.Last != "2026-02-28" ||
		asked.Brand.Name != "SOVA" || asked.Brand.Logo == "" || string(asked.Days[0]) != "null" || string(asked.Days[19]) == "null" {
		t.Fatalf("%v %+v", err, asked)
	}
	if _, err := s.monthPDF(t.Context(), nil, x, "2026-03", "uk", false, at(3, 11, 9)); err != nil || asked.Before != 10 || len(asked.Days) != 20 || asked.Whole || asked.Last != "2026-03-10" {
		t.Fatalf("%v %+v", err, asked)
	}
	if _, err := s.monthPDF(t.Context(), nil, x, "2026-03", "uk", false, at(3, 31, 9)); err != nil || asked.Before != 28 || len(asked.Days) != 58 {
		t.Fatalf("%v %d %d", err, asked.Before, len(asked.Days))
	}
	for _, m := range []string{"2025-11", "2026-05", "../x", ""} {
		if _, err := s.monthPDF(t.Context(), nil, x, m, "uk", false, at(3, 11, 9)); err != errNoMonth {
			t.Fatal(m, err)
		}
	}

	ask := func(h http.HandlerFunc, u *User, method, site, month, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, "/", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.SetPathValue("id", site)
		r.SetPathValue("month", month)
		h(w, r.WithContext(context.WithValue(r.Context(), ctxUser, u)))
		if w.Code != want {
			t.Fatalf("%s %s %s: %d %s", u.Login, month, body, w.Code, w.Body)
		}
		return w
	}
	anna := s.siteClient(x)
	if w := ask(s.handleMonthPDF, anna, "GET", "1", "2026-02", "", 200); w.Header().Get("Content-Type") != "application/pdf" || !strings.Contains(w.Header().Get("Content-Disposition"), "anna.com-2026-02.pdf") {
		t.Fatal(w.Header())
	}
	ask(s.handleMonthPDF, anna, "GET", "2", "2026-02", "", 404)
	ask(s.handleMonthPDF, tBohd, "GET", "1", "2026-02", "", 403)
	ask(s.handleReportMail, anna, "PUT", "1", "", `{"to":"someone@else.test"}`, 400)
	ask(s.handleReportMail, tAdmin, "PUT", "1", "", `{"to":"Name <a@b.test>"}`, 400)
	ask(s.handleReportMail, tAdmin, "PUT", "2", "", `{"to":"owner"}`, 400) // no address
	ask(s.handleReportMail, anna, "PUT", "1", "", `{"to":"owner"}`, 200)
	if w := ask(s.handleMonths, anna, "GET", "1", "", "", 200); !strings.Contains(w.Body.String(), `"to":"owner","email":"anna@client.test","client":true,"admin":false`) || strings.Count(w.Body.String(), `"month"`) != 3 {
		t.Fatal(w.Body)
	}

	// Letters.
	s.must(t, "UPDATE sites SET analytics_reported='2026-01' WHERE id=1")
	if done, err := s.mailMonth(t.Context(), x, "owner", "2026-03", at(4, 1, 9)); done || err != nil {
		t.Fatal("sent before the last day is counted", err)
	}
	done, err := s.mailMonth(t.Context(), x, "owner", "2026-02", at(3, 1, 9))
	sent := f.all("mail.send")
	if !done || err != nil || len(sent) != 1 {
		t.Fatal(done, err, len(sent))
	}
	var m struct {
		To      string
		Message []byte
	}
	json.Unmarshal([]byte(sent[0]), &m)
	if m.To != "anna@client.test" || !bytes.Contains(m.Message, []byte("multipart/mixed")) || !bytes.Contains(m.Message, []byte("filename=anna.com-2026-02.pdf")) || !bytes.Contains(m.Message, []byte(base64.StdEncoding.EncodeToString([]byte("%PDF-1.3 report")))) {
		t.Fatalf("%s\n%s", m.To, m.Message)
	}
	if asked.Lang != "uk" || asked.Meter {
		t.Fatalf("%+v", asked)
	}
	// Taken away from the client: no letter, and it is not tried again.
	s.must(t, "UPDATE users SET analytics='off' WHERE id=7")
	if done, err := s.mailMonth(t.Context(), x, "owner", "2026-02", at(3, 1, 9)); !done || err != nil || len(f.all("mail.send")) != 1 {
		t.Fatal(done, err)
	}

	// The counter is the source only when it worked from the month's start.
	x.AnalyticsMeter = true
	for d := at(2, 1, 0); d.Before(at(3, 1, 0)); d = d.AddDate(0, 0, 1) {
		day(d, 1, map[bool]int{true: 4}[d.Day() > 9])
	}
	if s.meterCovers(x, "2026-02") {
		t.Fatal("the counter came later")
	}
	s.must(t, "DELETE FROM analytics_days WHERE meter=1 AND day='2026-02-01'")
	day(at(2, 1, 0), 1, 2)
	if !s.meterCovers(x, "2026-02") || s.meterCovers(x, "2026-03") {
		t.Fatal("covers")
	}
}
