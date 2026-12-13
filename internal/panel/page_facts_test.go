package panel

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/url"
	"testing"
)

func TestPageFacts(t *testing.T) {
	page := `<!doctype html><html><head><link rel="stylesheet" href="/a.css"><link rel="icon" href="/i.png">
<script src="/one.js"></script><script defer src="//cdn.example/two.js"></script><script>var x = "<img>";</script></head>
<body><img src="/a.png" loading="lazy" width="1" height="2"><img src="https://SITE.test/b.png"><script src="https://cdn.example/three.js"></script></body></html>`
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	io.WriteString(w, page)
	w.Close()
	ask := func(body []byte, kind, encoding string) *pageFacts {
		u, _ := url.Parse("https://site.test/")
		return readPage(&http.Response{Body: io.NopCloser(bytes.NewReader(body)), Request: &http.Request{URL: u},
			Header: http.Header{"Content-Type": {kind}, "Content-Encoding": {encoding}}})
	}
	want := pageFacts{Bytes: len(page), Scripts: 3, Blocking: 1, Styles: 1, Images: 2, Eager: 1, Unsized: 1, Hosts: 1}
	for encoding, body := range map[string][]byte{"": []byte(page), "gzip": gz.Bytes()} {
		if got := ask(body, "text/html; charset=utf-8", encoding); got == nil || *got != want {
			t.Fatalf("%q: %+v", encoding, got)
		}
	}
	if ask([]byte("{}"), "application/json", "") != nil || ask([]byte("x"), "text/html", "br") != nil || ask([]byte("x"), "text/html", "gzip") != nil {
		t.Fatal("not a page")
	}
}
