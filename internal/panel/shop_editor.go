package panel

import (
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"strings"
)

// Rebuild only formatting elements, with no attributes, URLs or foreign content.
func shopHTML(body string) string {
	nodes, err := html.ParseFragment(strings.NewReader(body), &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div})
	if err != nil {
		return ""
	}
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(html.EscapeString(n.Data))
			return
		}
		if n.Type != html.ElementNode || n.Namespace != "" {
			return
		}
		switch n.Data {
		case "script", "style", "iframe", "object", "template":
			return
		case "br":
			b.WriteString("<br>")
			return
		case "b", "strong", "i", "em", "u", "p", "div", "ul", "ol", "li", "h2", "h3":
			b.WriteString("<" + n.Data + ">")
			defer b.WriteString("</" + n.Data + ">")
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	for _, n := range nodes {
		walk(n)
	}
	return b.String()
}
