package panel

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/base64"
	"fmt"
	"html"
	"html/template"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/http"
	"net/mail"
	"net/textproto"
	"regexp"
	"strings"
	"sync"
	"time"

	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/vector"
	_ "golang.org/x/image/webp"

	"sova/internal/agent"
)

// Letters: every e-mail of the panel is one letter, sent both as a page
// with the panel's logo and colour and as plain text. The logo travels
// inside the message, so nothing is loaded from the server when it is read.

type letterRow struct {
	Key, Value string
	Code       bool // a login or a password: told apart letter by letter
}

type letter struct {
	Lang    string
	Subject string
	Title   string // the heading
	Hello   string // "": the body greets by itself
	Body    string // plain text
	Rich    string // or the simple markup Telegram notices use
	Rows    []letterRow
	Note    string // plain text after the rows
	Button  string
	URL     string // "": no button
	Foot    string
	File    string // name of the PDF that goes along
	PDF     []byte
}

//go:embed letter.html
var letterHTML string
var letterTmpl = template.Must(template.New("letter").Parse(letterHTML))

// text is the letter for those who read mail without HTML.
func (l letter) text() string {
	var b strings.Builder
	part := func(s string) {
		if s = strings.TrimSpace(s); s != "" {
			if b.Len() > 0 {
				b.WriteString("\n\n")
			}
			b.WriteString(s)
		}
	}
	part(l.Hello)
	part(l.Title)
	part(l.Body)
	part(plainText(l.Rich))
	var rows []string
	for _, r := range l.Rows {
		rows = append(rows, r.Key+": "+r.Value)
	}
	part(strings.Join(rows, "\n"))
	part(l.Note)
	if l.URL != "" {
		part(l.Button + ": " + l.URL)
	}
	if l.Foot != "" {
		b.WriteString("\n\n-- \n" + l.Foot)
	}
	return b.String()
}

// html is the letter as a page; logo is the address of the picture.
func (l letter) html(b Branding, logo template.URL, pic letterLogo) (string, error) {
	accent, ink, link := letterColors(b.Color)
	dark, darkInk, darkLink := letterColorsDark(b.Color)
	type row struct {
		Key  string
		HTML template.HTML
		Code bool
	}
	var rows []row
	for _, r := range l.Rows {
		rows = append(rows, row{r.Key, richHTML(esc(r.Value), link), r.Code})
	}
	body := l.Rich
	if body == "" {
		body = esc(strings.TrimSpace(l.Body))
	}
	pre := l.Body
	if pre == "" {
		pre = plainText(l.Rich)
	}
	lang := l.Lang
	if lang != "uk" {
		lang = "en"
	}
	var out bytes.Buffer
	err := letterTmpl.Execute(&out, map[string]any{
		"Lang": lang, "Title": l.Title, "Pre": clip(strings.Join(strings.Fields(pre), " "), 140), "Hello": l.Hello,
		"Body": richHTML(body, link), "Rows": rows, "Note": richHTML(esc(strings.TrimSpace(l.Note)), link),
		"Button": l.Button, "URL": l.URL, "Foot": l.Foot,
		"Brand": b.public().Name, "Logo": logo, "LogoW": pic.size.X, "LogoH": pic.size.Y, "Plate": pic.plate,
		// A wide logo usually has the name in it already.
		"ShowName": logo == "" || pic.size.X < pic.size.Y*5/2,
		"Accent":   template.CSS(accent), "AccentInk": template.CSS(ink), "Edge": template.CSS(link),
		"DarkAccent": template.CSS(dark), "DarkInk": template.CSS(darkInk), "DarkLink": template.CSS(darkLink),
	})
	return out.String(), err
}

var linkRe = regexp.MustCompile(`https?://[^\s<>"']+[^\s<>"'.,;:!?)]`)

var richTags = map[string]string{
	"b":    `<strong>`,
	"i":    `<em>`,
	"code": `<code class="code" style="font-family:Menlo,Consolas,monospace;font-size:14px;background:#f0f2f6;border-radius:4px;padding:1px 5px">`,
	"pre":  `<pre class="code" style="margin:12px 0;padding:12px 14px;background:#f5f7fa;border-radius:8px;font-family:Menlo,Consolas,monospace;font-size:13px;line-height:20px;white-space:pre-wrap;word-break:break-word">`,
}
var richEnd = map[string]string{"b": "</strong>", "i": "</em>", "code": "</code>", "pre": "</pre>"}

// richHTML turns a notice's markup into that of a letter: the few tags
// above, addresses as links, and everything else as text.
func richHTML(s, link string) template.HTML {
	var b strings.Builder
	var open []string
	text := func(t string) {
		t = html.UnescapeString(t)
		var out strings.Builder
		at := 0
		for _, m := range linkRe.FindAllStringIndex(t, -1) {
			u := esc(t[m[0]:m[1]])
			out.WriteString(esc(t[at:m[0]]) + `<a class="lk" href="` + u + `" style="color:` + link + `">` + u + `</a>`)
			at = m[1]
		}
		t = out.String() + esc(t[at:])
		if len(open) == 0 || open[len(open)-1] != "pre" {
			t = strings.ReplaceAll(t, "\n", "<br>\n")
		}
		b.WriteString(t)
	}
	at := 0
	for _, m := range tagRe.FindAllStringIndex(s, -1) {
		text(s[at:m[0]])
		at = m[1]
		name := strings.Trim(s[m[0]:m[1]], "</>")
		if s[m[0]+1] == '/' {
			if n := len(open); n > 0 && open[n-1] == name {
				open = open[:n-1]
				b.WriteString(richEnd[name])
			}
		} else if start, ok := richTags[name]; ok {
			open = append(open, name)
			b.WriteString(start)
		}
	}
	text(s[at:])
	for i := len(open) - 1; i >= 0; i-- {
		b.WriteString(richEnd[open[i]])
	}
	return template.HTML(b.String())
}

// ---- colours ----

const defaultAccent = "#3a3f8f"

func hexRGB(c string) color.RGBA {
	var r, g, b uint8
	_, _ = fmt.Sscanf(c, "#%02x%02x%02x", &r, &g, &b)
	return color.RGBA{r, g, b, 255}
}

func luminance(c color.RGBA) float64 {
	f := func(v uint8) float64 {
		x := float64(v) / 255
		if x <= 0.03928 {
			return x / 12.92
		}
		return math.Pow((x+0.055)/1.055, 2.4)
	}
	return 0.2126*f(c.R) + 0.7152*f(c.G) + 0.0722*f(c.B)
}

// darkened is the colour made dark enough to be seen on white.
func darkened(c color.RGBA, below float64) color.RGBA {
	for i := 0; i < 24 && luminance(c) > below; i++ {
		c.R, c.G, c.B = uint8(float64(c.R)*0.88), uint8(float64(c.G)*0.88), uint8(float64(c.B)*0.88)
	}
	return c
}

// letterColors: the brand's colour, the text that reads on it, and the
// colour of links on white.
func letterColors(brand string) (accent, ink, link string) {
	if !brandColorRe.MatchString(brand) {
		brand = defaultAccent
	}
	hex := func(c color.RGBA) string { return fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B) }
	a := darkened(hexRGB(brand), 0.8)
	ink = "#ffffff"
	if luminance(a) > 0.25 {
		ink = "#1b2333"
	}
	return hex(a), ink, hex(darkened(a, 0.15))
}

// letterColorsDark: the same three for a letter read on a dark screen, where
// a dark brand colour is made light enough to be seen on the card.
func letterColorsDark(brand string) (accent, ink, link string) {
	if !brandColorRe.MatchString(brand) {
		brand = defaultAccent
	}
	hex := func(c color.RGBA) string { return fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B) }
	a := lightened(hexRGB(brand), 0.12)
	ink = "#ffffff"
	if luminance(a) > 0.25 {
		ink = "#1b2333"
	}
	return hex(a), ink, hex(lightened(a, 0.35))
}

// lightened is the colour mixed with white until it is bright enough.
func lightened(c color.RGBA, above float64) color.RGBA {
	for i := 0; i < 40 && luminance(c) < above; i++ {
		f := func(v uint8) uint8 { return v + uint8(math.Ceil(float64(255-v)*0.08)) }
		c.R, c.G, c.B = f(c.R), f(c.G), f(c.B)
	}
	return c
}

// ---- the logo ----

const (
	logoShown    = 40 // height in the letter; drawn twice as large for sharp screens
	logoShownMax = 220
	logoBytesMax = 110 << 10
)

type letterLogo struct {
	data []byte
	mime string
	size image.Point // as shown
	// plate: dark lines on nothing, lost on a dark screen without a white plate.
	plate bool
}

// needsPlate: part of the picture is see-through and the rest is dark.
func needsPlate(im image.Image) bool {
	var clear, solid, light float64
	b := im.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			c := color.NRGBAModel.Convert(im.At(x, y)).(color.NRGBA)
			if c.A < 128 {
				clear++
				continue
			}
			solid++
			light += luminance(color.RGBA{c.R, c.G, c.B, 255})
		}
	}
	return solid > 0 && clear > (clear+solid)*0.05 && light/solid < 0.25
}

var logoCache struct {
	sync.Mutex
	key  string
	logo letterLogo
}

func logoFor(b Branding) letterLogo {
	key := b.Color + "|" + b.public().Logo
	logoCache.Lock()
	defer logoCache.Unlock()
	if logoCache.key != key || logoCache.logo.data == nil {
		logoCache.key, logoCache.logo = key, makeLogo(b)
	}
	return logoCache.logo
}

// makeLogo is the brand's picture as mail programs can show it (not all know
// WebP) and no larger than needed; without one it is the owl. A picture that
// cannot be read is left out: the name is there anyway.
func makeLogo(b Branding) letterLogo {
	if b.Logo == "" {
		accent, _, _ := letterColors(b.Color)
		var out bytes.Buffer
		owl := owlImage(2*logoShown, hexRGB(accent))
		_ = png.Encode(&out, owl)
		return letterLogo{out.Bytes(), "image/png", image.Pt(logoShown, logoShown), needsPlate(owl)}
	}
	raw, err := base64.StdEncoding.DecodeString(b.Logo)
	if err != nil {
		return letterLogo{}
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > 6000 || cfg.Height > 6000 || cfg.Width*cfg.Height > 16<<20 {
		return letterLogo{}
	}
	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return letterLogo{}
	}
	scale := min(float64(logoShown)/float64(cfg.Height), float64(logoShownMax)/float64(cfg.Width))
	shown := image.Pt(max(1, int(math.Round(float64(cfg.Width)*scale))), max(1, int(math.Round(float64(cfg.Height)*scale))))
	dst := image.NewNRGBA(image.Rect(0, 0, 2*shown.X, 2*shown.Y))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, src.Bounds(), xdraw.Src, nil)
	var out bytes.Buffer
	if png.Encode(&out, dst) == nil && out.Len() <= logoBytesMax {
		return letterLogo{out.Bytes(), "image/png", shown, needsPlate(dst)}
	}
	out.Reset()
	if dst.Opaque() && jpeg.Encode(&out, dst, &jpeg.Options{Quality: 85}) == nil && out.Len() <= logoBytesMax {
		return letterLogo{out.Bytes(), "image/jpeg", shown, false}
	}
	return letterLogo{}
}

// owlImage draws the panel's owl (OwlMark.svelte) px pixels large.
func owlImage(px int, head color.RGBA) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, px, px))
	k := float32(px) / 32
	fill := func(c color.Color, path func(r *vector.Rasterizer)) {
		r := vector.NewRasterizer(px, px)
		path(r)
		r.ClosePath()
		r.Draw(img, img.Bounds(), image.NewUniform(c), image.Point{})
	}
	const q = 0.5522848 // a quarter of a circle as a curve
	circle := func(cx, cy, d float32) func(*vector.Rasterizer) {
		return func(r *vector.Rasterizer) {
			c := func(x1, y1, x2, y2, x, y float32) {
				r.CubeTo((cx+x1*d)*k, (cy+y1*d)*k, (cx+x2*d)*k, (cy+y2*d)*k, (cx+x*d)*k, (cy+y*d)*k)
			}
			r.MoveTo((cx+d)*k, cy*k)
			c(1, q, q, 1, 0, 1)
			c(-q, 1, -1, q, -1, 0)
			c(-1, -q, -q, -1, 0, -1)
			c(q, -1, 1, -q, 1, 0)
		}
	}
	fill(head, func(r *vector.Rasterizer) {
		r.MoveTo(6*k, 4*k)
		r.LineTo(11*k, 9*k)
		r.LineTo(21*k, 9*k)
		r.LineTo(26*k, 4*k)
		r.LineTo(26*k, 18*k)
		r.CubeTo(26*k, (18+10*q)*k, (16+10*q)*k, 28*k, 16*k, 28*k)
		r.CubeTo((16-10*q)*k, 28*k, 6*k, (18+10*q)*k, 6*k, 18*k)
	})
	amber, pupil := hexRGB("#e8a317"), hexRGB("#1b2333")
	for _, x := range []float32{11.5, 20.5} {
		fill(amber, circle(x, 16, 4.2))
		fill(pupil, circle(x, 16, 1.8))
	}
	fill(amber, func(r *vector.Rasterizer) {
		r.MoveTo(14.6*k, 21.5*k)
		r.LineTo(16*k, 24*k)
		r.LineTo(17.4*k, 21.5*k)
	})
	return img
}

// ---- sending ----

func writeBase64(w io.Writer, data []byte) {
	enc := base64.StdEncoding.EncodeToString(data)
	for len(enc) > 76 {
		_, _ = io.WriteString(w, enc[:76]+"\r\n")
		enc = enc[76:]
	}
	_, _ = io.WriteString(w, enc+"\r\n")
}

// message is the letter as it goes out: text and page, with the logo.
func (l letter) message(b Branding, from string, to *mail.Address) ([]byte, error) {
	logo := logoFor(b)
	var src template.URL
	if logo.data != nil {
		src = "cid:logo@panel"
	}
	page, err := l.html(b, src, logo)
	if err != nil {
		return nil, err
	}
	var alt bytes.Buffer
	aw := multipart.NewWriter(&alt)
	for _, p := range [][2]string{{"text/plain", l.text()}, {"text/html", page}} {
		w, err := aw.CreatePart(textproto.MIMEHeader{"Content-Type": {p[0] + "; charset=utf-8"}, "Content-Transfer-Encoding": {"quoted-printable"}})
		if err != nil {
			return nil, err
		}
		q := quotedprintable.NewWriter(w)
		_, _ = q.Write([]byte(strings.ReplaceAll(p[1], "\n", "\r\n")))
		if err := q.Close(); err != nil {
			return nil, err
		}
	}
	_ = aw.Close()

	body, ctype := alt.Bytes(), `multipart/alternative; boundary="`+aw.Boundary()+`"`
	if logo.data != nil {
		var rel bytes.Buffer
		rw := multipart.NewWriter(&rel)
		w, err := rw.CreatePart(textproto.MIMEHeader{"Content-Type": {ctype}})
		if err != nil {
			return nil, err
		}
		_, _ = w.Write(body)
		w, err = rw.CreatePart(textproto.MIMEHeader{"Content-Type": {logo.mime}, "Content-Transfer-Encoding": {"base64"},
			"Content-Id": {"<logo@panel>"}, "Content-Disposition": {"inline; filename=logo." + strings.TrimPrefix(logo.mime, "image/")}})
		if err != nil {
			return nil, err
		}
		writeBase64(w, logo.data)
		_ = rw.Close()
		body, ctype = rel.Bytes(), `multipart/related; type="multipart/alternative"; boundary="`+rw.Boundary()+`"`
	}

	if len(l.PDF) > 0 {
		var mixed bytes.Buffer
		mw := multipart.NewWriter(&mixed)
		w, err := mw.CreatePart(textproto.MIMEHeader{"Content-Type": {ctype}})
		if err != nil {
			return nil, err
		}
		_, _ = w.Write(body)
		w, err = mw.CreatePart(textproto.MIMEHeader{"Content-Type": {"application/pdf"}, "Content-Transfer-Encoding": {"base64"},
			"Content-Disposition": {mime.FormatMediaType("attachment", map[string]string{"filename": l.File})}})
		if err != nil {
			return nil, err
		}
		writeBase64(w, l.PDF)
		_ = mw.Close()
		body, ctype = mixed.Bytes(), `multipart/mixed; boundary="`+mw.Boundary()+`"`
	}

	var msg bytes.Buffer
	if from != "" {
		fmt.Fprintf(&msg, "From: %s\r\n", from)
	}
	fmt.Fprintf(&msg, "To: %s\r\n", mailTo(to.Name, to.Address))
	fmt.Fprintf(&msg, "Subject: %s\r\n", mimeWord(l.Subject))
	fmt.Fprintf(&msg, "Date: %s\r\n", nowLocal().Format(time.RFC1123Z))
	msg.WriteString("Auto-Submitted: auto-generated\r\nMIME-Version: 1.0\r\nContent-Type: " + ctype + "\r\n\r\n")
	msg.Write(body)
	return msg.Bytes(), nil
}

// sendLetter hands a letter to the local mail server, through the agent:
// the panel's sandbox keeps sendmail from queueing it.
func (s *Server) sendLetter(from, to string, l letter) error {
	return s.sendBrandedLetter(from, to, l, s.branding())
}

func (s *Server) sendBrandedLetter(from, to string, l letter, brand Branding) error {
	if strings.ContainsAny(to+l.Subject+from, "\r\n") {
		return fmt.Errorf("invalid header")
	}
	addr, err := mail.ParseAddress(to)
	if err != nil {
		return err
	}
	msg, err := l.message(brand, from, addr)
	if err != nil {
		return err
	}
	p := agent.MailSendParams{To: addr.Address, Message: msg}
	if from != "" {
		if f, err := mail.ParseAddress(from); err == nil {
			p.Sender = f.Address
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	if r := s.directRelay(ctx); r != nil {
		return s.sendDirect(r, p.Sender, p.To, msg)
	}
	return s.agent.Call(ctx, "mail.send", p, nil)
}

func mimeWord(s string) string { return mime.BEncoding.Encode("utf-8", s) }

// ---- the preview on the Branding page ----

func (s *Server) handleLetterPreview(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	b := s.branding()
	lang := u.Lang
	if lang != "en" {
		lang = "uk"
	}
	l := letter{Lang: lang, Title: tr(lang, "mail.sample_title"), Hello: greeting(lang, fullName(u.FirstName, u.LastName)), Body: tr(lang, "mail.sample_body"),
		Rows:   []letterRow{{Key: tr(lang, "mail.login"), Value: "client1", Code: true}, {Key: tr(lang, "mail.plan"), Value: tr(lang, "mail.sample_plan")}},
		Button: tr(lang, "mail.open"), URL: s.panelAddress(), Foot: tr(lang, "mail.footer", b.public().Name)}
	logo := logoFor(b)
	var src template.URL
	if logo.data != nil {
		src = template.URL("data:" + logo.mime + ";base64," + base64.StdEncoding.EncodeToString(logo.data))
	}
	page, err := l.html(b, src, logo)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	writeJSON(w, 200, map[string]any{"html": page, "can_send": s.canMail() && u.Email != "", "email": u.Email})
}
