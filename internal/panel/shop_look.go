package panel

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"html"
	"net/http"
	"strings"
	"unicode"
)

// shopLogo is the stored form of an uploaded logo: base64 of a PNG, JPEG or
// WebP; "" removes it. The second value says why it was refused.
func shopLogo(v string) (string, string) {
	if v == "" {
		return "", ""
	}
	_, payload, ok := strings.Cut(v, ";base64,")
	if !ok {
		payload = v
	}
	data, err := base64.StdEncoding.DecodeString(payload)
	if err != nil || len(data) == 0 || len(data) > brandLogoMax {
		return "", "logo_size"
	}
	if logoType(data) == "" {
		return "", "logo_type"
	}
	return base64.StdEncoding.EncodeToString(data), ""
}

func shopLogoURL(stored string) string {
	if stored == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(stored))
	return "/api/brand/logo?v=" + hex.EncodeToString(sum[:6])
}

// serveShopIcon answers the logo and the tab icon of a reseller's site: its
// own logo, else its first letter. The panel's owl never shows there.
func (s *Server) serveShopIcon(w http.ResponseWriter, shop int64) {
	var title, color, logo string
	if s.db.QueryRow(`SELECT title, color, logo FROM billing_shops WHERE id = ?`, shop).Scan(&title, &color, &logo) != nil {
		apiError(w, 404, "not_found")
		return
	}
	data, _ := base64.StdEncoding.DecodeString(logo)
	ct := logoType(data)
	if ct == "" {
		letter := "?"
		if r := []rune(strings.TrimSpace(title)); len(r) > 0 {
			letter = string(unicode.ToUpper(r[0]))
		}
		if !brandColorRe.MatchString(color) || color == "" {
			color = "#3a3f8f"
		}
		ct = "image/svg+xml"
		data = fmt.Appendf(nil, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><rect width="32" height="32" rx="8" fill="%s"/><text x="16" y="22" font-family="sans-serif" font-size="18" font-weight="700" text-anchor="middle" fill="#fff">%s</text></svg>`, color, html.EscapeString(letter))
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Content-Security-Policy", "default-src 'none'")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(data)
}
