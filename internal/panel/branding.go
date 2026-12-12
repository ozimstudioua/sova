package panel

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Branding is how the panel presents itself: a hosting company can show
// its own name, logo and colour to its clients. The footer then says what the
// panel runs on, unless a support code (supportcode.go) is in place.
type Branding struct {
	Name  string `json:"name"`  // "" → SOVA
	Color string `json:"color"` // #rrggbb, "" → the default indigo
	Logo  string `json:"logo"`  // base64 PNG, JPEG or WebP; "" → the owl
	clean bool   // a support code is in place
}

// BrandPublic is what every visitor gets, the sign-in page included.
type BrandPublic struct {
	Name  string `json:"name"`
	Color string `json:"color,omitempty"`
	Logo  string `json:"logo,omitempty"`  // URL of the logo
	Clean bool   `json:"clean,omitempty"` // no "runs on SOVA" in the footer
}

const (
	brandKey     = "branding"
	brandLogoMax = 256 << 10
)

var brandColorRe = regexp.MustCompile(`^#[0-9a-f]{6}$`)

func (s *Server) branding() Branding {
	var b Branding
	s.getSetting(brandKey, &b)
	b.clean = s.supported()
	return b
}

func (b Branding) public() BrandPublic {
	p := BrandPublic{Name: b.Name, Color: b.Color, Clean: b.clean}
	if p.Name == "" {
		p.Name = "SOVA"
	}
	if b.Logo != "" {
		sum := sha256.Sum256([]byte(b.Logo))
		p.Logo = "/api/brand/logo?v=" + hex.EncodeToString(sum[:6])
	}
	return p
}

// logoType says what an uploaded logo is; "" when it is not an image the
// panel shows. SVG is refused: it can carry scripts.
func logoType(data []byte) string {
	switch ct := http.DetectContentType(data); ct {
	case "image/png", "image/jpeg", "image/webp":
		return ct
	}
	return ""
}

func validBrandName(n string) bool {
	if n == "" {
		return true
	}
	if !utf8.ValidString(n) || utf8.RuneCountInString(n) > 40 || strings.TrimSpace(n) != n {
		return false
	}
	for _, r := range n {
		if unicode.IsControl(r) || r == '<' || r == '>' {
			return false
		}
	}
	return true
}

func (s *Server) handleBranding(w http.ResponseWriter, r *http.Request) {
	b := s.branding()
	writeJSON(w, 200, map[string]any{"name": b.Name, "color": b.Color, "has_logo": b.Logo != "", "public": b.public()})
}

func (s *Server) handleBrandingSave(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name  string  `json:"name"`
		Color string  `json:"color"`
		Logo  *string `json:"logo"` // nil: keep; "": remove; data:image/…;base64,…
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	in.Color = strings.ToLower(strings.TrimSpace(in.Color))
	if !validBrandName(in.Name) {
		apiError(w, 400, "brand_invalid", "name")
		return
	}
	if in.Color != "" && !brandColorRe.MatchString(in.Color) {
		apiError(w, 400, "brand_invalid", "color")
		return
	}
	b := s.branding()
	b.Name, b.Color = in.Name, in.Color
	if in.Logo != nil {
		b.Logo = ""
		if *in.Logo != "" {
			_, payload, ok := strings.Cut(*in.Logo, ";base64,")
			if !ok {
				payload = *in.Logo
			}
			data, err := base64.StdEncoding.DecodeString(payload)
			if err != nil || len(data) == 0 || len(data) > brandLogoMax {
				apiError(w, 400, "brand_invalid", "logo_size")
				return
			}
			if logoType(data) == "" {
				apiError(w, 400, "brand_invalid", "logo_type")
				return
			}
			b.Logo = base64.StdEncoding.EncodeToString(data)
		}
	}
	if err := s.setSetting(brandKey, b); err != nil {
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, userFrom(r), "branding.update", b.public().Name, true, "")
	writeJSON(w, 200, b.public())
}

// handleBrandLogo serves the logo to anyone: the sign-in page shows it.
func (s *Server) handleBrandLogo(w http.ResponseWriter, r *http.Request) {
	b := s.branding()
	data, err := base64.StdEncoding.DecodeString(b.Logo)
	ct := logoType(data)
	if b.Logo == "" || err != nil || ct == "" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Header().Set("Content-Security-Policy", "default-src 'none'")
	_, _ = w.Write(data)
}
