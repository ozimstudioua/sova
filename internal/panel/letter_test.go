package panel

import (
	"bytes"
	"encoding/base64"
	"html/template"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"os"
	"strings"
	"testing"
)

func parts(t *testing.T, ctype string, r io.Reader) map[string][]byte {
	t.Helper()
	kind, p, err := mime.ParseMediaType(ctype)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	if !strings.HasPrefix(kind, "multipart/") {
		t.Fatal(kind)
	}
	mr := multipart.NewReader(r, p["boundary"])
	for {
		x, err := mr.NextRawPart()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		ct := x.Header.Get("Content-Type")
		if strings.HasPrefix(ct, "multipart/") {
			for k, v := range parts(t, ct, x) {
				out[k] = v
			}
			continue
		}
		var body io.Reader = x
		if x.Header.Get("Content-Transfer-Encoding") == "base64" {
			body = base64.NewDecoder(base64.StdEncoding, x)
		} else {
			body = quotedprintable.NewReader(x)
		}
		b, err := io.ReadAll(body)
		if err != nil {
			t.Fatal(err)
		}
		out[strings.Split(ct, ";")[0]] = b
	}
}

func TestLetter(t *testing.T) {
	l := letter{Lang: "uk", Subject: strings.Repeat("Дуже довга тема листа ", 6), Title: "Вхід <з> нової адреси", Hello: "Вітаємо, <b>Олена</b>!",
		Rich: "Адреса: <code>1.2.3.4</code> <script>alert(1)</script><a href=\"javascript:x\">клік</a>\n<pre>a &lt;b&gt;\nc</pre> \"https://example.com/?a=1&amp;b=2\".",
		Rows: []letterRow{{Key: "Пароль", Value: `a<b&"c`, Code: true}}, Button: "Відкрити", URL: "https://panel.example.com/", Foot: "SOVA"}
	raw, err := l.message(Branding{}, "SOVA <noreply@example.com>", &mail.Address{Address: "a@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range bytes.Split(raw, []byte("\n")) {
		if len(line) > 998 || bytes.Contains(line, []byte("\r")) && !bytes.HasSuffix(line, []byte("\r")) {
			t.Fatalf("line of %d bytes", len(line))
		}
	}
	m, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if s, _ := new(mime.WordDecoder).DecodeHeader(m.Header.Get("Subject")); s != l.Subject {
		t.Errorf("subject %q", s)
	}
	p := parts(t, m.Header.Get("Content-Type"), m.Body)
	page, text := string(p["text/html"]), string(p["text/plain"])
	for _, bad := range []string{"<script", "javascript:", "<b>Олена", "ZgotmplZ", `a<b&"c`} {
		if strings.Contains(page, bad) {
			t.Errorf("the page has %q", bad)
		}
	}
	for _, want := range []string{`src="cid:logo@panel"`, "1.2.3.4</code>", `href="https://example.com/?a=1&amp;b=2"`, "a &lt;b&gt;\r\nc</pre>", "background:#3a3f8f", `href="https://panel.example.com/"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the page has no %q", want)
		}
	}
	if !strings.Contains(text, `Пароль: a<b&"c`) || !strings.Contains(text, "Відкрити: https://panel.example.com/") || strings.Contains(text, "<code>") {
		t.Error(text)
	}
	if im, err := png.Decode(bytes.NewReader(p["image/png"])); err != nil || im.Bounds().Dx() != 80 {
		t.Error("owl", err)
	}
	if f := os.Getenv("LETTER_OUT"); f != "" {
		_ = os.WriteFile(f, raw, 0o600)
	}
}

func TestLetterLogo(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 900, 300))
	for i := range img.Pix {
		img.Pix[i] = byte(i * 7)
	}
	img.Set(0, 0, color.Transparent)
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	got := makeLogo(Branding{Logo: base64.StdEncoding.EncodeToString(b.Bytes())})
	if got.size != image.Pt(120, 40) || got.mime != "image/png" {
		t.Error(got.size, got.mime)
	}
	// What cannot be drawn leaves the letter with the name alone.
	raw, err := letter{Title: "x"}.message(Branding{Name: "Хостинг", Logo: base64.StdEncoding.EncodeToString([]byte("RIFF0000WEBPVP8 broken"))}, "", &mail.Address{Address: "a@b.c"})
	if err != nil || bytes.Contains(raw, []byte("cid:")) || bytes.Contains(raw, []byte("multipart/related")) {
		t.Error(err)
	}
	if a, ink, link := letterColors("#f8d62b"); a != "#f8d62b" || ink != "#1b2333" || luminance(hexRGB(link)) > 0.18 {
		t.Error(a, ink, link)
	}
}

func TestHowToPay(t *testing.T) {
	got := howToPay(BillingSettings{Message: defaultBillingMessage, Currency: "грн"}, billingClient{Login: "anna", Plan: "Старт"})
	if strings.Contains(got, "{") || strings.Contains(got, "Добрий день") || strings.Contains(got, "оплачено до") || !strings.Contains(got, "вкажіть логін: anna") {
		t.Error(got)
	}
}

// A dark screen gets colours that can be seen, whatever the brand's are.
func TestLetterDark(t *testing.T) {
	card := luminance(hexRGB("#1a1f31"))
	for _, c := range []string{"", "#000000", "#3a3f8f", "#f6d32d", "#ffffff", "#8b0000"} {
		a, ink, link := letterColorsDark(c)
		contrast := func(x, y float64) float64 { return (max(x, y) + 0.05) / (min(x, y) + 0.05) }
		la := luminance(hexRGB(a))
		if contrast(la, card) < 2.4 || contrast(la, luminance(hexRGB(ink))) < 3.3 || contrast(luminance(hexRGB(link)), card) < 5 {
			t.Errorf("%s: %s %s %s", c, a, ink, link)
		}
	}
	if !makeLogo(Branding{}).plate {
		t.Error("the owl's dark head needs a plate")
	}
}

func TestFineText(t *testing.T) {
	got := fineText("uk", Issue{"critical", "site_down", "a.com", "no answer in 20 s"})
	if got != "✅ <b>Сайт a.com знову працює</b>\nБуло: немає відповіді за 20 с" {
		t.Error(got)
	}
	for k := range msgs["en"] {
		if _, ok := msgs["uk"][k]; !ok {
			t.Errorf("no Ukrainian %s", k)
		}
	}
}

// LETTERS_OUT=dir writes letters as pages, to look at.
func TestLetterPages(t *testing.T) {
	dir := os.Getenv("LETTERS_OUT")
	if dir == "" {
		t.Skip()
	}
	for name, b := range map[string]Branding{"yellow": {Color: "#f6d32d"}, "sova": {}} {
		logo := makeLogo(b)
		src := template.URL("data:" + logo.mime + ";base64," + base64.StdEncoding.EncodeToString(logo.data))
		title, rest, _ := strings.Cut(fineText("uk", Issue{"critical", "site_down", "lll.com", "no answer in 20 s"}), "\n")
		for kind, l := range map[string]letter{
			"notice": {Lang: "uk", Title: plainText(title), Hello: "Вітаємо!", Rich: rest, Button: tr("uk", "mail.open"), URL: "https://panel.example.com/", Foot: tr("uk", "mail.footer", "SOVA panel")},
			"rows": {Lang: "uk", Title: tr("uk", "mail.sample_title"), Hello: "Вітаємо, Олено!", Body: tr("uk", "mail.sample_body") + " https://example.com/", Rich: "",
				Rows: []letterRow{{"Логін", "client1", true}, {"План", "Старт", false}}, Note: "Примітка.", Button: tr("uk", "mail.open"), URL: "https://panel.example.com/", Foot: tr("uk", "mail.footer", "SOVA panel")},
		} {
			page, err := l.html(b, src, logo)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dir+"/"+name+"-"+kind+".html", []byte(page), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
}
