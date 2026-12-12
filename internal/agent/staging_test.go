package agent

import (
	"bytes"
	"strings"
	"testing"
)

func TestURLRewrite(t *testing.T) {
	rw := newURLRewriter("shop.com", "test.shop.com", true, false)
	for in, want := range map[string]string{
		"https://shop.com/a":           "http://test.shop.com/a",
		"http://www.shop.com":          "http://test.shop.com",
		"see https://shop.com.":        "see http://test.shop.com.",
		"https://shop.com.ua/x":        "https://shop.com.ua/x",
		"https://myshop.com/":          "https://myshop.com/",
		"https://shop.community":       "https://shop.community",
		`{"u":"https:\/\/shop.com\/"}`: `{"u":"http:\/\/test.shop.com\/"}`,
		`<img src="//shop.com/i.png">`: `<img src="//test.shop.com/i.png">`,
		"//cdn.shop.com/x":             "//cdn.shop.com/x",
		"mail info@shop.com":           "mail info@shop.com",
	} {
		if got := rw.replace(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
	back := newURLRewriter("test.shop.com", "shop.com", false, true)
	if got := back.replace("http://test.shop.com/p"); got != "https://shop.com/p" {
		t.Errorf("back: %q", got)
	}
}

func TestSerializedRewrite(t *testing.T) {
	rw := newURLRewriter("shop.com", "test.shop.com", true, true)
	in := `a:2:{s:3:"url";s:16:"https://shop.com";s:5:"inner";s:34:"a:1:{i:0;s:16:"https://shop.com";}";}`
	want := `a:2:{s:3:"url";s:21:"https://test.shop.com";s:5:"inner";s:39:"a:1:{i:0;s:21:"https://test.shop.com";}";}`
	if got := rw.value(in); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestFilterSQL(t *testing.T) {
	rw := newURLRewriter("shop.com", "test.shop.com", true, true)
	dump := "INSERT INTO `o` VALUES (1,'siteurl','https://shop.com','yes'),(2,'x','it\\'s \\\\ https://shop.com\\n',''),(3,'s','a:1:{i:0;s:16:\\\"https://shop.com\\\";}','');\n"
	var out bytes.Buffer
	if err := rw.filterSQL(strings.NewReader(dump), &out); err != nil {
		t.Fatal(err)
	}
	want := "INSERT INTO `o` VALUES (1,'siteurl','https://test.shop.com','yes'),(2,'x','it\\'s \\\\ https://test.shop.com\\n',''),(3,'s','a:1:{i:0;s:21:\\\"https://test.shop.com\\\";}','');\n"
	if out.String() != want {
		t.Errorf("got  %s\nwant %s", out.String(), want)
	}
}

func TestErrorLines(t *testing.T) {
	out := "Installing\nPHP Fatal error:  Uncaught Exception: theme not found in /x.php:3\nStack trace:\n#0 /a.php(1): f()\n#1 {main}\n"
	if got := errorLines(out); got != "PHP Fatal error:  Uncaught Exception: theme not found in /x.php:3" {
		t.Errorf("%q", got)
	}
}
