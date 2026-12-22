package fsop

import (
	"bufio"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path"
	"strings"
	"unicode/utf8"
)

type Hit struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Text string `json:"text"`
}

const maxHits, maxGrepFiles = 80, 20000

// grepSkip: folders of dependencies, caches and version control hold nothing
// a site's own templates need, and are often large.
var grepSkip = map[string]bool{"node_modules": true, "vendor": true, ".git": true, ".svn": true, "cache": true, TrashDir: true}

var grepText = map[string]bool{".php": true, ".phtml": true, ".html": true, ".htm": true, ".tpl": true, ".twig": true, ".latte": true,
	".hbs": true, ".ejs": true, ".njk": true, ".liquid": true, ".js": true, ".mjs": true, ".css": true, ".txt": true, ".xml": true,
	".json": true, ".md": true, ".inc": true, ".vue": true, ".svelte": true, ".jsx": true, ".tsx": true, ".ts": true}

// foldIndex is where want (in lower case) begins in line, 0 when it does not.
// A letter in lower case may take more or fewer bytes: counted in letters.
func foldIndex(line, want string) int {
	low := strings.ToLower(line)
	at := strings.Index(low, want)
	if at < 0 {
		return 0
	}
	n := utf8.RuneCountInString(low[:at])
	for i := range line {
		if n == 0 {
			return i
		}
		n--
	}
	return 0
}

// grep finds a text (case ignored) in a site's text files, line by line.
func grep(root *os.Root, p, text string, enc *json.Encoder) error {
	if strings.TrimSpace(text) == "" || len(text) > 200 || strings.ContainsAny(text, "\n\r") {
		return errors.New("invalid search")
	}
	want := strings.ToLower(text)
	hits := []Hit{}
	files := 0
	err := fs.WalkDir(root.FS(), p, func(fp string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if fp != p && grepSkip[d.Name()] {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || !grepText[strings.ToLower(path.Ext(d.Name()))] {
			return nil
		}
		if files++; files > maxGrepFiles {
			return fs.SkipAll
		}
		if info, err := d.Info(); err != nil || info.Size() > 1<<20 {
			return nil
		}
		f, err := root.Open(fp)
		if err != nil {
			return nil
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for n := 1; sc.Scan(); n++ {
			line := sc.Text()
			if !strings.Contains(strings.ToLower(line), want) || !utf8.ValidString(line) {
				continue
			}
			line = strings.TrimSpace(line)
			if len(line) > 240 {
				i := max(0, foldIndex(line, want)-80)
				for i > 0 && !utf8.RuneStart(line[i]) {
					i--
				}
				line = line[i:min(len(line), i+240)]
				for !utf8.ValidString(line) {
					line = line[:len(line)-1]
				}
			}
			hits = append(hits, Hit{fp, n, line})
			if len(hits) >= maxHits {
				return fs.SkipAll
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return enc.Encode(map[string]any{"hits": hits, "more": len(hits) >= maxHits || files > maxGrepFiles})
}
