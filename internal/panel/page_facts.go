package panel

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/net/html"
)

// pageFacts is what the HTML of a homepage says about its weight. Only counts
// leave the panel, never the page.
type pageFacts struct {
	Bytes    int `json:"bytes"` // uncompressed HTML
	Scripts  int `json:"scripts"`
	Blocking int `json:"blocking"` // scripts in <head> that hold the page back
	Styles   int `json:"styles"`
	Images   int `json:"images"`
	Eager    int `json:"eager"`   // images without loading="lazy"
	Unsized  int `json:"unsized"` // images that move the text when they arrive
	Hosts    int `json:"hosts"`   // other servers the page loads from
}

// readPage counts the first 2 MB of an HTML answer, nil when it is not one.
func readPage(resp *http.Response) *pageFacts {
	if !strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "text/html") {
		return nil
	}
	var body io.Reader = resp.Body
	switch resp.Header.Get("Content-Encoding") {
	case "":
	case "gzip":
		gz, err := gzip.NewReader(resp.Body)
		if err != nil {
			return nil
		}
		defer gz.Close()
		body = gz
	default:
		return nil
	}
	p, hosts := &pageFacts{}, map[string]bool{}
	z := html.NewTokenizer(io.LimitReader(body, 2<<20))
	head := true
	for {
		kind := z.Next()
		if kind == html.ErrorToken {
			p.Hosts = len(hosts)
			return p
		}
		p.Bytes += len(z.Raw())
		if kind != html.StartTagToken && kind != html.SelfClosingTagToken {
			continue
		}
		t := z.Token()
		a := map[string]string{}
		for _, x := range t.Attr {
			a[x.Key] = strings.TrimSpace(x.Val)
		}
		from := a["src"]
		switch t.Data {
		case "body":
			head = false
		case "script":
			if from == "" {
				continue
			}
			p.Scripts++
			_, async := a["async"]
			_, late := a["defer"]
			if head && !async && !late && !strings.EqualFold(a["type"], "module") {
				p.Blocking++
			}
		case "link":
			if !strings.Contains(" "+strings.ToLower(a["rel"])+" ", " stylesheet ") {
				continue
			}
			p.Styles++
			from = a["href"]
		case "img":
			p.Images++
			if !strings.EqualFold(a["loading"], "lazy") {
				p.Eager++
			}
			if a["width"] == "" || a["height"] == "" {
				p.Unsized++
			}
		default:
			continue
		}
		if u, err := url.Parse(from); err == nil && u.Host != "" && !strings.EqualFold(u.Hostname(), resp.Request.URL.Hostname()) {
			hosts[strings.ToLower(u.Hostname())] = true
		}
	}
}
