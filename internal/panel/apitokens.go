package panel

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"sova/internal/agent"
	"sova/internal/auth"
)

// API tokens let a program (a hosting company's billing, a script) use the
// same API as the panel's pages: "Authorization: Bearer sova_…". A token
// acts as the admin who made it. What only a person should do (tokens,
// own password and second factor, sessions, signing in as someone, accounts of
// administrators) is refused.

const tokenPrefix = "sova_"

var errTokenIP = errors.New("token not allowed from this address")

// tokenDenied are the paths a token may not use.
var tokenDenied = []string{"/api/tokens", "/api/profile", "/api/auth/", "/api/telegram", "/api/branding", "/api/support-code", "/api/modules", "/api/billingpro", "/api/billing/online", "/api/update", "/api/system/reboot"}

func tokenAllowedPath(r *http.Request) bool {
	p := r.URL.Path
	if strings.HasSuffix(p, "/impersonate") {
		return false
	}
	for _, d := range tokenDenied {
		if p == d || strings.HasPrefix(p, d+"/") || (strings.HasSuffix(d, "/") && strings.HasPrefix(p, d)) {
			return false
		}
	}
	return true
}

func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if v, ok := strings.CutPrefix(h, "Bearer "); ok && strings.HasPrefix(v, tokenPrefix) {
		return strings.TrimSpace(v)
	}
	return ""
}

func ipAllowed(list, ip string) bool {
	if strings.TrimSpace(list) == "" {
		return true
	}
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}
	a = a.Unmap()
	for _, x := range strings.Fields(list) {
		if p, err := agent.ParseSource(x); err == nil && p.Contains(a) {
			return true
		}
	}
	return false
}

// lookupToken returns the admin a bearer token acts as.
func (s *Server) lookupToken(r *http.Request, token string) (*User, error) {
	hash := auth.HashToken(token)
	var id int64
	var cluster bool
	var ips, lastIP string
	var lastUsed int64
	uu, err := scanUser(s.db.QueryRowContext(r.Context(), `SELECT t.id, t.allowed_ips, COALESCE(t.last_used_at,0), t.last_ip, t.cluster, `+prefixed("u.", userCols)+`
		FROM api_tokens t JOIN users u ON u.id = t.user_id
		WHERE t.token_hash = ? AND u.status = 'active' AND u.role = 'admin'`, hash), &id, &ips, &lastUsed, &lastIP, &cluster)
	if err != nil {
		return nil, err
	}
	ip := clientIP(r)
	if !ipAllowed(ips, ip) {
		return nil, errTokenIP
	}
	uu.ViaToken = true
	if cluster {
		uu.ClusterID = id
	}
	if lastIP != ip || time.Now().Unix()-lastUsed >= 60 {
		_, _ = s.db.Exec(`UPDATE api_tokens SET last_used_at = unixepoch(), last_ip = ? WHERE id = ? AND token_hash = ?`, ip, id, hash)
	}
	return uu, nil
}

type apiToken struct {
	Cluster    bool   `json:"cluster"`
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Prefix     string `json:"prefix"`
	AllowedIPs string `json:"allowed_ips"`
	Owner      string `json:"owner"`
	CreatedAt  int64  `json:"created_at"`
	LastUsedAt *int64 `json:"last_used_at"`
	LastIP     string `json:"last_ip"`
}

func (s *Server) handleTokens(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.Query(`SELECT t.id, t.name, t.prefix, t.allowed_ips, u.login, t.created_at, t.last_used_at, t.last_ip, t.cluster
		FROM api_tokens t JOIN users u ON u.id = t.user_id ORDER BY t.id`)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	defer rows.Close()
	list := []apiToken{}
	for rows.Next() {
		var t apiToken
		if rows.Scan(&t.ID, &t.Name, &t.Prefix, &t.AllowedIPs, &t.Owner, &t.CreatedAt, &t.LastUsedAt, &t.LastIP, &t.Cluster) == nil {
			list = append(list, t)
		}
	}
	writeJSON(w, 200, list)
}

// Pin the endpoint used to create the key. nginx serves the panel site's
// certificate on its domain, independently of the direct panel listener.
func (s *Server) clusterFingerprint(r *http.Request) (string, error) {
	if r.Context().Value(ctxPanelWeb) != true {
		return certFingerprint(s.panelCertFile())
	}
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = normDomain(host)
	hosts, err := s.appsTLSHosts(r.Context())
	if err != nil {
		return "", err
	}
	for _, site := range hosts {
		if host == "" || !slices.Contains(site.names, host) {
			continue
		}
		cert, err := s.loadManagedAppsCert(r.Context(), site.PanelTLSRef)
		if err != nil {
			return "", err
		}
		now := time.Now()
		if err := cert.Leaf.VerifyHostname(host); err != nil {
			return "", err
		}
		if now.Before(cert.Leaf.NotBefore) || !now.Before(cert.Leaf.NotAfter) {
			return "", errors.New("panel site certificate outside validity period")
		}
		sum := sha256.Sum256(cert.Leaf.Raw)
		return hex.EncodeToString(sum[:]), nil
	}
	return "", errors.New("no managed certificate for panel domain")
}

func (s *Server) handleTokenCreate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name       string `json:"name"`
		Cluster    bool   `json:"cluster"`
		AllowedIPs string `json:"allowed_ips"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 60 || strings.ContainsAny(in.Name, "<>\r\n") {
		apiError(w, 400, "token_invalid", "name")
		return
	}
	var ips []string
	for _, x := range strings.FieldsFunc(in.AllowedIPs, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' }) {
		p, err := agent.ParseSource(x)
		if err != nil {
			apiError(w, 400, "token_invalid", "ips")
			return
		}
		ips = append(ips, p.String())
	}
	if len(ips) > 50 {
		apiError(w, 400, "token_invalid", "ips")
		return
	}
	raw, _ := auth.NewToken()
	prefix := tokenPrefix
	pin := ""
	if in.Cluster {
		if s.cfg.InsecureHTTP {
			apiError(w, 409, "migrate_needs_tls")
			return
		}
		fp, err := s.clusterFingerprint(r)
		if err != nil {
			apiError(w, 409, "cluster_certificate")
			return
		}
		prefix += "cluster."
		pin = "." + fp
	}
	token := prefix + raw
	u := userFrom(r)
	res, err := s.db.Exec(`INSERT INTO api_tokens (user_id, name, token_hash, prefix, allowed_ips, cluster) VALUES (?,?,?,?,?,?)`,
		u.ID, in.Name, auth.HashToken(token), token[:len(prefix)+6], strings.Join(ips, " "), in.Cluster)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	id, _ := res.LastInsertId()
	s.audit(r, u, "token.create", in.Name, true, "")
	// The token itself is shown this once; only its hash is kept.
	writeJSON(w, 201, map[string]any{"id": id, "token": token + pin})
}

func (s *Server) handleTokenDelete(w http.ResponseWriter, r *http.Request) {
	id := pathID(r, "id")
	var name string
	if s.db.QueryRow(`SELECT name FROM api_tokens WHERE id = ?`, id).Scan(&name) != nil {
		apiError(w, 404, "not_found")
		return
	}
	if _, err := s.db.Exec(`DELETE FROM api_tokens WHERE id = ?`, id); err != nil {
		s.audit(r, userFrom(r), "token.delete", name, false, err.Error())
		apiError(w, 500, "internal")
		return
	}
	s.audit(r, userFrom(r), "token.delete", name, true, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}
