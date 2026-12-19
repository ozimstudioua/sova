package panel

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/html"
)

// Which pages of a site are worth recording: the panel walks its public ones,
// as a visitor without an account, so a closed admin area is never offered.

type scannedPage struct {
	Path      string `json:"path"`
	Title     string `json:"title"`
	Form      bool   `json:"form"`
	Suggested bool   `json:"suggested"`
}

const (
	scanPages = 40
	scanBytes = 1 << 20
)

var (
	// The same names SOVA Replay never records.
	scanAdmin = regexp.MustCompile(`(?i)(^|/)(admin|wp-admin|wp-login|administrator|adminer|phpmyadmin)(\.php)?(/|$)`)
	// Addresses that do something when opened, and files that are not pages.
	scanSkip = regexp.MustCompile(`(?i)(logout|signout|delete|remove|unsubscribe|/add(/|$)|\.(jpe?g|png|gif|webp|svg|ico|css|js|pdf|zip|gz|mp4|mp3|xml|json|txt|woff2?)$)`)
	// Where visitors usually have a goal.
	scanGoal = regexp.MustCompile(`(?i)(regist|sign-?up|signup|join|login|checkout|cart|basket|order|contact|subscribe|feedback|booking|pay|pricing|price|plans|zamov|reiestr|reestr|oplat|koshyk|kontakt)`)
)

// scanRead takes the title, the links and whether there is something to fill.
func scanRead(r io.Reader) (title string, links []string, form bool) {
	z := html.NewTokenizer(r)
	inTitle, inForm := false, false
	for {
		switch z.Next() {
		case html.ErrorToken:
			return strings.Join(strings.Fields(title), " "), links, form
		case html.TextToken:
			if inTitle {
				title += string(z.Text())
			}
		case html.EndTagToken:
			name, _ := z.TagName()
			switch string(name) {
			case "title":
				inTitle = false
			case "form":
				inForm = false
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			t := z.Token()
			attr := map[string]string{}
			for _, a := range t.Attr {
				attr[a.Key] = a.Val
			}
			switch t.Data {
			case "title":
				inTitle = title == ""
			case "a":
				links = append(links, attr["href"])
			case "form":
				// A search box is on every page and is nobody's goal.
				inForm = attr["role"] != "search"
			case "input", "select", "textarea":
				switch attr["type"] {
				case "hidden", "search", "submit", "button", "reset":
				default:
					form = form || inForm && attr["name"] != "s" && attr["name"] != "q"
				}
			}
		}
	}
}

// walkSite walks the site from its first page, breadth first.
func walkSite(ctx context.Context, c *http.Client, scheme, domain string) []scannedPage {
	base := &url.URL{Scheme: scheme, Host: domain, Path: "/"}
	own := func(u *url.URL) bool {
		return (u.Scheme == "http" || u.Scheme == "https") && strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.") == strings.TrimPrefix(domain, "www.")
	}
	// Only this site is followed: the client dials this server for any name.
	visitor := *c
	visitor.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if len(via) > 5 || !own(r.URL) {
			return http.ErrUseLastResponse
		}
		return nil
	}
	queue, seen := []string{"/"}, map[string]bool{"/": true}
	out, found := []scannedPage{}, map[string]bool{}
	add := func(at *url.URL, href string) {
		u, err := at.Parse(strings.TrimSpace(href))
		if err != nil || !own(u) {
			return
		}
		p := u.Path
		if p == "" {
			p = "/"
		}
		if len(p) > 200 || len(seen) > 1000 || seen[p] || scanAdmin.MatchString(p) || scanSkip.MatchString(p) {
			return
		}
		seen[p] = true
		queue = append(queue, p)
	}
	for i := 0; i < len(queue) && len(out) < scanPages && i < 3*scanPages && ctx.Err() == nil; i++ {
		req, err := http.NewRequestWithContext(ctx, "GET", base.ResolveReference(&url.URL{Path: queue[i]}).String(), nil)
		if err != nil {
			continue
		}
		req.Header.Set("User-Agent", "SOVA-scan")
		resp, err := visitor.Do(req)
		if err != nil {
			continue
		}
		at := resp.Request.URL
		if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") || scanAdmin.MatchString(at.Path) {
			resp.Body.Close()
			continue
		}
		title, links, form := scanRead(io.LimitReader(resp.Body, scanBytes))
		resp.Body.Close()
		p := at.Path
		if p == "" {
			p = "/"
		}
		if !found[p] {
			found[p] = true
			seen[p] = true
			if r := []rune(title); len(r) > 100 {
				title = string(r[:100])
			}
			out = append(out, scannedPage{p, title, form, p == "/" || form || scanGoal.MatchString(p)})
		}
		for _, l := range links {
			add(at, l)
		}
	}
	slices.SortStableFunc(out, func(a, b scannedPage) int {
		if a.Suggested != b.Suggested {
			if a.Suggested {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Path, b.Path)
	})
	return out
}

// One scan at a time: any client may ask, and each is many requests.
var scanSlot = make(chan struct{}, 1)

func (s *Server) handleReplayScan(w http.ResponseWriter, r *http.Request) {
	_, x, ok := s.replayFor(w, r)
	if !ok {
		return
	}
	select {
	case scanSlot <- struct{}{}:
		defer func() { <-scanSlot }()
	default:
		apiError(w, 409, "scan_busy")
		return
	}
	scheme := "http"
	var n int
	if s.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM certificates WHERE site_id = ? AND not_after > unixepoch()`, x.ID).Scan(&n) == nil && n > 0 {
		scheme = "https"
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	writeJSON(w, 200, map[string]any{"pages": walkSite(ctx, s.monitorClient(), scheme, x.Domain)})
}
