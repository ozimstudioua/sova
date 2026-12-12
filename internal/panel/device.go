package panel

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A device cookie marks a browser that has signed in to a login before.
// With it the per-address limit is skipped for that login, so failures of
// strangers behind the same NAT or carrier address cannot lock its owner
// out; the per-login limit still applies to every attempt.

const (
	deviceCookie = "sova_device"
	deviceTTL    = 90 * 24 * time.Hour
)

var deviceKeyOnce struct {
	sync.Mutex
	key []byte
}

func (s *Server) deviceKey() []byte {
	deviceKeyOnce.Lock()
	defer deviceKeyOnce.Unlock()
	if deviceKeyOnce.key != nil {
		return deviceKeyOnce.key
	}
	var hexKey string
	if !s.getSetting("device_key", &hexKey) || len(hexKey) != 64 {
		b := make([]byte, 32)
		_, _ = rand.Read(b)
		hexKey = hex.EncodeToString(b)
		_ = s.setSetting("device_key", hexKey)
	}
	deviceKeyOnce.key, _ = hex.DecodeString(hexKey)
	return deviceKeyOnce.key
}

func (s *Server) deviceMAC(login string, exp int64) string {
	m := hmac.New(sha256.New, s.deviceKey())
	m.Write([]byte(login + "\x00" + strconv.FormatInt(exp, 10)))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// setDeviceCookie remembers this browser for login; a browser keeps one
// login at a time.
func (s *Server) setDeviceCookie(w http.ResponseWriter, login string) {
	exp := time.Now().Add(deviceTTL).Unix()
	v := base64.RawURLEncoding.EncodeToString([]byte(login)) + "." + strconv.FormatInt(exp, 10) + "." + s.deviceMAC(login, exp)
	http.SetCookie(w, &http.Cookie{
		Name: deviceCookie, Value: v, Path: "/api/auth/", MaxAge: int(deviceTTL.Seconds()),
		HttpOnly: true, Secure: !s.cfg.InsecureHTTP, SameSite: http.SameSiteStrictMode,
	})
}

// knownDevice reports whether the request carries a valid device cookie for login.
func (s *Server) knownDevice(r *http.Request, login string) bool {
	c, err := r.Cookie(deviceCookie)
	if err != nil {
		return false
	}
	parts := strings.Split(c.Value, ".")
	if len(parts) != 3 {
		return false
	}
	l, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil || string(l) != login {
		return false
	}
	exp, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || time.Now().Unix() > exp {
		return false
	}
	return hmac.Equal([]byte(parts[2]), []byte(s.deviceMAC(login, exp)))
}
