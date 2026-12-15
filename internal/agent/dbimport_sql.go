package agent

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// Dumps come from other servers and name what is not here: their database,
// their users, collations of another version. These filters take that out
// while the dump streams past, so it loads into one database of ours with
// the rights of that database only.
//
// They are no protection: that is the restricted account and the client's
// sandbox (see dbimport.go). What a filter misses is refused by the server.

var (
	errManyDBs    = errors.New("the dump holds several databases: export the one you need and import it alone")
	errCutDump    = errors.New("the dump is cut short: it ends in the middle of a statement")
	errUTF16Dump  = errors.New("the dump is in UTF-16: save it as UTF-8")
	errNotSQLDump = errors.New("this is not an SQL dump")
)

const sqlWindow = 1 << 20

// srcReader remembers why its source broke off: a look ahead may meet the
// error first, and it must never pass for the end of the dump.
type srcReader struct {
	r   io.Reader
	err error
}

func (s *srcReader) Read(b []byte) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	n, err := s.r.Read(b)
	s.err = err
	return n, err
}

func (s *srcReader) broken() error {
	if s.err != nil && s.err != io.EOF {
		return fmt.Errorf("read the dump: %w", s.err)
	}
	return nil
}

// ---------------------------------------------------------------- MySQL

var (
	myDelimiterRe = regexp.MustCompile(`(?i)^DELIMITER[ \t]+(\S+)[^\n]*\n?`)
	myUseRe       = regexp.MustCompile("(?i)^USE[ \t]+(`(?:[^`]|``)+`|[^\\s;`]+)")
	// Statements about the whole server or another database.
	myDropRe = regexp.MustCompile(`(?i)^(?:/\*M?!\d*\s*)?(?:(?:CREATE|DROP|ALTER)\s+(?:DATABASE|SCHEMA)\b|SET\s+(?:@@)?GLOBAL\b|SET\s+@@SESSION\.SQL_LOG_BIN\b|CHANGE\s+(?:MASTER|REPLICATION)\b|FLUSH\s+PRIVILEGES\b)`)
	// DEFINER=`user`@`host`, in any quotes.
	myDefinerRe = regexp.MustCompile("(?i)^DEFINER\\s*=\\s*(?:`(?:[^`]|``)*`|'[^']*'|\"[^\"]*\"|[\\w.%-]+(?:\\(\\))?)(?:\\s*@\\s*(?:`(?:[^`]|``)*`|'[^']*'|\"[^\"]*\"|[\\w.%-]+))?\\s*")
	myNewCollRe = regexp.MustCompile(`(?i)^utf8mb4_(?:\w+_)?0900_\w+$`)
	myUcaCollRe = regexp.MustCompile(`(?i)^(?:utf8mb4_)?uca1400_\w+$`)
)

type myFilter struct {
	r *bufio.Reader
	w *bufio.Writer
	// Which collations this server knows.
	has0900, hasUca bool

	delim    string
	start    bool // between statements
	drop     bool // the statement is left out
	dropLine bool // and ends with its line (USE)
	words    int
	first    string
	db       string // from USE
	any      bool   // something was passed on
}

// filterMySQL copies a dump from in to out. The statement after which it
// returns nil has ended; commit is appended so the whole loads without a
// disk flush per row (the client starts with autocommit off).
func filterMySQL(in io.Reader, out io.Writer, has0900, hasUca bool) error {
	src := &srcReader{r: in}
	f := &myFilter{r: bufio.NewReaderSize(src, sqlWindow), w: bufio.NewWriterSize(out, sqlWindow),
		has0900: has0900, hasUca: hasUca, delim: ";", start: true}
	err := checkText(f.r)
	if err == nil {
		err = f.run()
	}
	if broken := src.broken(); broken != nil {
		return broken
	}
	if err != nil {
		return err
	}
	if !f.any {
		return errNotSQLDump
	}
	// The last statement may lack its delimiter.
	if !f.start {
		_, _ = f.w.WriteString("\n" + f.delim)
	}
	_, _ = f.w.WriteString("\nCOMMIT" + f.delim + "\n")
	return f.w.Flush()
}

// checkText refuses what is plainly not text and drops a byte order mark.
func checkText(r *bufio.Reader) error {
	b, _ := r.Peek(4)
	switch {
	case len(b) == 0:
		return errors.New("the dump is empty")
	case bytes.HasPrefix(b, []byte{0xEF, 0xBB, 0xBF}):
		_, _ = r.Discard(3)
	case bytes.HasPrefix(b, []byte{0xFF, 0xFE}), bytes.HasPrefix(b, []byte{0xFE, 0xFF}):
		return errUTF16Dump
	}
	return nil
}

// put passes bytes on; of a dropped statement only the line ends stay, so
// the server's "at line N" means the same line of the file.
func (f *myFilter) put(b []byte) error {
	if f.drop {
		for range bytes.Count(b, []byte{'\n'}) {
			if err := f.w.WriteByte('\n'); err != nil {
				return err
			}
		}
		return nil
	}
	_, err := f.w.Write(b)
	return err
}

// take passes on the next n bytes, which have been peeked.
func (f *myFilter) take(n int) error {
	b, err := f.r.Peek(n)
	if err != nil {
		return err
	}
	if err := f.put(b); err != nil {
		return err
	}
	_, err = f.r.Discard(n)
	return err
}

// until passes on everything up to and including end.
func (f *myFilter) until(end string) (found bool, err error) {
	for {
		b, rerr := f.r.Peek(max(f.r.Buffered(), len(end)))
		if i := bytes.Index(b, []byte(end)); i >= 0 {
			return true, f.take(i + len(end))
		}
		if rerr != nil {
			return false, f.take(len(b))
		}
		if err := f.take(len(b) - len(end) + 1); err != nil {
			return false, err
		}
	}
}

// quoted passes on a string or a quoted name, from its opening quote.
func (f *myFilter) quoted(q byte) error {
	if err := f.take(1); err != nil {
		return err
	}
	stop := string(q) + `\`
	if q == '`' {
		stop = "`"
	}
	for {
		if _, err := f.r.Peek(1); err != nil {
			return errCutDump
		}
		b, _ := f.r.Peek(f.r.Buffered())
		i := bytes.IndexAny(b, stop)
		if i < 0 {
			if err := f.take(len(b)); err != nil {
				return err
			}
			continue
		}
		if b[i] == '\\' {
			if err := f.take(i); err != nil {
				return err
			}
			if err := f.take(2); err != nil { // the escaped byte with it
				return errCutDump
			}
			continue
		}
		// A doubled quote opens the string again at once: the same to us.
		return f.take(i + 1)
	}
}

func isWord(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

// isPlain: bytes that never begin anything the filter looks for.
func isPlain(c byte) bool {
	return c >= '0' && c <= '9' || c == ',' || c == '(' || c == ')' || c == '.' || c == ' '
}

func (f *myFilter) ended() {
	f.start, f.drop, f.dropLine, f.words, f.first = true, false, false, 0, ""
}

func (f *myFilter) run() error {
	for {
		b, err := f.r.Peek(1)
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		c := b[0]
		if c == '\n' && f.dropLine {
			if err := f.take(1); err != nil {
				return err
			}
			f.ended()
			continue
		}
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			if err := f.take(1); err != nil {
				return err
			}
			continue
		}
		if c == f.delim[0] {
			if d, _ := f.r.Peek(len(f.delim)); string(d) == f.delim {
				// Without a statement before it there is nothing to end.
				if f.start || f.drop {
					_, _ = f.r.Discard(len(f.delim))
				} else if err := f.take(len(f.delim)); err != nil {
					return err
				}
				f.ended()
				continue
			}
		}

		// Comments.
		if c == '#' {
			if _, err := f.until("\n"); err != nil {
				return err
			}
			continue
		}
		if c == '-' {
			if d, _ := f.r.Peek(3); len(d) >= 2 && d[1] == '-' && (len(d) == 2 || d[2] <= ' ') {
				if _, err := f.until("\n"); err != nil {
					return err
				}
				continue
			}
		}
		if c == '/' {
			d, _ := f.r.Peek(16)
			s := string(d)
			if strings.HasPrefix(s, "/*") && (!strings.HasPrefix(s, "/*!") && !strings.HasPrefix(s, "/*M!") || strings.HasPrefix(s, `/*M!999999\-`)) {
				// `/*M!999999\- enable the sandbox mode */`: ours is on.
				was := f.drop
				f.drop = was || strings.HasPrefix(s, "/*M!")
				found, err := f.until("*/")
				f.drop = was
				if err != nil {
					return err
				}
				if !found {
					return errCutDump
				}
				continue
			}
		}

		if f.start {
			again, err := f.begin()
			if err != nil {
				return err
			}
			if again {
				continue
			}
		}

		switch {
		case isPlain(c) && c != f.delim[0]:
			// The bulk of a long INSERT outside its strings.
			b, _ := f.r.Peek(f.r.Buffered())
			n := 1
			for n < len(b) && isPlain(b[n]) && b[n] != f.delim[0] {
				n++
			}
			if err := f.take(n); err != nil {
				return err
			}
		case c == '\'' || c == '"' || c == '`':
			if err := f.quoted(c); err != nil {
				return err
			}
		case c == '/':
			// The opening of a versioned comment; what is in it counts.
			d, _ := f.r.Peek(16)
			n := 1
			if bytes.HasPrefix(d, []byte("/*!")) || bytes.HasPrefix(d, []byte("/*M!")) {
				for n = bytes.IndexByte(d, '!') + 1; n < len(d) && d[n] >= '0' && d[n] <= '9'; n++ {
				}
			}
			if err := f.take(n); err != nil {
				return err
			}
		case isWord(c):
			if err := f.word(); err != nil {
				return err
			}
		default:
			if err := f.take(1); err != nil {
				return err
			}
		}
	}
}

// begin looks at a statement about to start. again: it was dealt with whole.
func (f *myFilter) begin() (again bool, err error) {
	head, _ := f.r.Peek(4096)
	if m := myDelimiterRe.FindSubmatchIndex(head); m != nil {
		f.delim = string(head[m[2]:m[3]])
		return true, f.take(m[1])
	}
	f.start = false
	if m := myUseRe.FindSubmatch(head); m != nil {
		name := strings.ToLower(strings.Trim(string(m[1]), "`"))
		if f.db != "" && f.db != name {
			return false, errManyDBs
		}
		f.db, f.drop, f.dropLine = name, true, true
		return false, nil
	}
	if f.drop = myDropRe.Match(head); !f.drop {
		f.any = true
	}
	return false, nil
}

func (f *myFilter) word() error {
	b, _ := f.r.Peek(65)
	n := 1
	for n < len(b) && isWord(b[n]) {
		n++
	}
	if n == 65 { // longer than any name we look for
		for {
			if err := f.take(n); err != nil {
				return err
			}
			b, _ = f.r.Peek(max(1, f.r.Buffered()))
			for n = 0; n < len(b) && isWord(b[n]); n++ {
			}
			if n == 0 {
				return nil
			}
		}
	}
	w := string(b[:n])
	f.words++
	if f.words == 1 {
		f.first = strings.ToUpper(w)
	}
	switch {
	case f.words <= 8 && (f.first == "CREATE" || f.first == "ALTER") && strings.EqualFold(w, "DEFINER"):
		// Our account may not make things in another's name.
		head, _ := f.r.Peek(1024)
		if m := myDefinerRe.Find(head); m != nil {
			_, err := f.r.Discard(len(m))
			return err
		}
	case !f.has0900 && myNewCollRe.MatchString(w), !f.hasUca && myUcaCollRe.MatchString(w):
		to := "utf8mb4_unicode_ci"
		if strings.HasSuffix(strings.ToLower(w), "_bin") {
			to = "utf8mb4_bin"
		}
		if err := f.put([]byte(to)); err != nil {
			return err
		}
		_, err := f.r.Discard(n)
		return err
	}
	return f.take(n)
}

// ---------------------------------------------------------------- PostgreSQL

var (
	pgRestrictRe = regexp.MustCompile(`^\\(?:un)?restrict\s`)
	pgConnectRe  = regexp.MustCompile(`^\\c(?:onnect)?\s`)
	pgCopyRe     = regexp.MustCompile(`(?i)^COPY\s.*\sFROM\s+stdin\b.*;\s*$`)
	// One-line statements of pg_dump about roles and the database itself,
	// and settings an older server does not know.
	pgDropRe = regexp.MustCompile(`(?i)^(?:ALTER\s.*\sOWNER\s+TO\s[^;]*;|(?:GRANT|REVOKE)\s.*;|ALTER\s+DEFAULT\s+PRIVILEGES\s.*;|COMMENT\s+ON\s+(?:EXTENSION|DATABASE|SCHEMA\s+public)\s.*;|(?:CREATE|DROP|ALTER)\s+DATABASE\s.*;|(?:CREATE|DROP)\s+SCHEMA\s+(?:IF\s+(?:NOT\s+)?EXISTS\s+)?public\s*;|SET\s+transaction_timeout\s.*;)\s*$`)
)

// filterPg copies a plain dump of pg_dump. Data of COPY and what is inside
// strings and function bodies goes through untouched.
func filterPg(in io.Reader, out io.Writer) error {
	src := &srcReader{r: in}
	r, w := bufio.NewReaderSize(src, sqlWindow), bufio.NewWriterSize(out, sqlWindow)
	if err := checkText(r); err != nil {
		if broken := src.broken(); broken != nil {
			return broken
		}
		return err
	}
	var lex pgLexer
	inCopy, whole, any := false, true, false
	for {
		line, err := r.ReadSlice('\n')
		if len(line) > 0 {
			starts := whole
			whole = !errors.Is(err, bufio.ErrBufferFull)
			switch {
			case inCopy:
				if starts && whole && string(bytes.TrimRight(line, "\r\n")) == `\.` {
					inCopy = false
				}
			case starts && lex.idle():
				if pgConnectRe.Match(line) {
					return errManyDBs
				}
				if whole && (pgRestrictRe.Match(line) || pgDropRe.Match(line)) {
					line = []byte{'\n'}
					break
				}
				if whole && pgCopyRe.Match(line) {
					inCopy, any = true, true
					break
				}
				lex.scan(line)
			default:
				lex.scan(line)
			}
			any = any || lex.seen
			if _, werr := w.Write(line); werr != nil {
				return werr
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) {
			return err
		}
	}
	if inCopy {
		return errCutDump
	}
	if !any {
		return errNotSQLDump
	}
	return w.Flush()
}

// pgLexer follows whether the text is between statements.
type pgLexer struct {
	in     byte   // 0, ', ", $, - (line comment), * (block comment)
	tag    string // of a dollar quote
	esc    bool   // an E'' string
	depth  int    // of block comments
	inStmt bool
	seen   bool
}

func (l *pgLexer) idle() bool { return l.in == 0 && !l.inStmt }

func (l *pgLexer) scan(b []byte) {
	for i := 0; i < len(b); i++ {
		c := b[i]
		next := byte(0)
		if i+1 < len(b) {
			next = b[i+1]
		}
		switch l.in {
		case '\'':
			if l.esc && c == '\\' {
				i++
			} else if c == '\'' {
				l.in = 0
			}
		case '"':
			if c == '"' {
				l.in = 0
			}
		case '$':
			j := bytes.Index(b[i:], []byte(l.tag))
			if j < 0 {
				return
			}
			i += j + len(l.tag) - 1
			l.in = 0
		case '-':
			if c == '\n' {
				l.in = 0
			}
		case '*':
			if c == '*' && next == '/' {
				i++
				if l.depth--; l.depth == 0 {
					l.in = 0
				}
			} else if c == '/' && next == '*' {
				i++
				l.depth++
			}
		default:
			switch {
			case c == '-' && next == '-':
				l.in = '-'
				continue
			case c == '/' && next == '*':
				l.in, l.depth = '*', 1
				i++
				continue
			case c == ' ' || c == '\t' || c == '\r' || c == '\n':
				continue
			case c == ';':
				l.inStmt = false
				continue
			case c == '\'':
				l.in, l.esc = '\'', i > 0 && (b[i-1] == 'E' || b[i-1] == 'e') && (i < 2 || !isWord(b[i-2]))
			case c == '"':
				l.in = '"'
			case c == '$' && (i == 0 || !isWord(b[i-1])):
				j := i + 1
				for j < len(b) && isWord(b[j]) {
					j++
				}
				if j < len(b) && b[j] == '$' && !(next >= '0' && next <= '9') {
					l.in, l.tag = '$', string(b[i:j+1])
					i = j
				}
			}
			l.inStmt, l.seen = true, true
		}
	}
}
