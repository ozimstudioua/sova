package agent

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/mail"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// The module SOVA Antispam on this server. Its engine is a Lua file from the
// module's package, which the agent itself has put in place after checking the
// signature; the panel sends only the policy, which is data. The engine writes
// down what became of each letter, the agent hands that over.
const (
	antispamDir    = "/etc/rspamd/sova"
	antispamLoader = "/etc/rspamd/local.d/rspamd.lua"
	antispamVirus  = "/etc/rspamd/local.d/antivirus.conf"
	antispamSpool  = "/var/lib/rspamd/sova-antispam" // the engine writes here
	antispamState  = "/var/lib/sova-antispam"
	antispamPHP    = "95-sova-antispam.ini"
	sieveBin       = "/etc/dovecot/sova-bin"
	rspamdControl  = "http://127.0.0.1:11334"
	learnMost      = 20 << 20 // a longer letter teaches nothing
)

const antispamLoaderText = `-- Managed by SOVA: the module SOVA Antispam.
local f, err = loadfile('` + antispamDir + `/antispam.lua')
if f then
  local ok, e = pcall(f, { dir = '` + antispamDir + `', spool = '` + antispamSpool + `', ask = '` + AntispamSocket + `' })
  if not ok then err = e end
end
if err then require('rspamd_logger').errx(rspamd_config, 'sova antispam: %s', err) end
`

var antispamMu sync.Mutex

type AntispamParams struct {
	On     bool            `json:"on"`
	Policy json.RawMessage `json:"policy"`
}

type AntispamStatus struct {
	On        bool  `json:"on"`
	Installed bool  `json:"installed"` // the mail server
	Spam      int64 `json:"spam"`      // letters the filter has learned from
	Ham       int64 `json:"ham"`
	Antivirus bool  `json:"antivirus"` // its daemon works
	MemoryMB  int64 `json:"memory_mb"`
}

// prepareAntispamDir makes the folder of the socket for the filter's questions.
// It has to be there before the panel starts, which may write nowhere else;
// until there is a mail filter nobody but the panel gets in.
func prepareAntispamDir(panelUser string) error {
	uid, _, err := lookupIDs(panelUser)
	if err != nil {
		return nil // no panel on this server
	}
	gid, mode := 0, os.FileMode(0o700)
	if _, g, err := lookupIDs("_rspamd"); err == nil {
		gid, mode = g, 0o750|os.ModeSetgid // the socket belongs to the filter's group
	}
	return ownedDir(filepath.Dir(AntispamSocket), uid, gid, mode)
}

func managedBySOVA(path string) bool {
	b, err := os.ReadFile(path)
	return err == nil && strings.Contains(string(b[:min(len(b), 80)]), "Managed by SOVA")
}

func handleAntispamApply(ctx context.Context, raw json.RawMessage) (any, error) {
	var p AntispamParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	antispamMu.Lock()
	defer antispamMu.Unlock()
	if !mailInstalled() {
		if p.On {
			return nil, errors.New("the mail server is not installed")
		}
		return nil, nil
	}
	if !p.On {
		return nil, antispamOff(ctx)
	}
	return nil, antispamOn(ctx, p.Policy)
}

func antispamOn(ctx context.Context, raw json.RawMessage) error {
	engine, err := os.ReadFile(filepath.Join(ModulesDir, "antispam", "engine", "antispam.lua"))
	if err != nil {
		return fmt.Errorf("the module's engine: %w", err)
	}
	policy, err := antispamPolicy(raw, systemMailHost(ctx), lookupUID)
	if err != nil {
		return err
	}
	if fileExists(antispamLoader) && !managedBySOVA(antispamLoader) {
		return fmt.Errorf("%s has rules of your own: move them to /etc/rspamd/rspamd.local.lua", antispamLoader)
	}
	uid, gid, err := lookupIDs("_rspamd")
	if err != nil {
		return err
	}
	for _, d := range []struct {
		path     string
		uid, gid int
		mode     os.FileMode
	}{{antispamDir, 0, gid, 0o750}, {antispamSpool, uid, gid, 0o700}, {antispamState, 0, 0, 0o711}, {antispamState + "/taken", 0, 0, 0o700}} {
		if err := ownedDir(d.path, d.uid, d.gid, d.mode); err != nil {
			return err
		}
	}
	// The mail server may have come after the agent has started.
	if d := filepath.Dir(AntispamSocket); fileExists(d) {
		if err := errors.Join(os.Lchown(d, -1, gid), os.Chmod(d, 0o750|os.ModeSetgid)); err != nil {
			return err
		}
	}
	// The policy goes first: the engine reads it as soon as it starts. It is
	// replaced whole, the engine may be reading it now.
	if err := writeOwned(antispamDir+"/policy.json", policy, 0o640, 0, gid); err != nil {
		return err
	}
	old, _ := os.ReadFile(antispamDir + "/antispam.lua")
	changed := !bytes.Equal(old, engine)
	if changed {
		if err := writeOwned(antispamDir+"/antispam.lua", engine, 0o640, 0, gid); err != nil {
			return err
		}
	}
	c, err := writeIfChanged(antispamLoader, []byte(antispamLoaderText), 0o644)
	if err != nil {
		return err
	}
	if err := phpNamesScript(ctx, true); err != nil {
		return err
	}
	if !changed && !c {
		return nil
	}
	markOwn(antispamDir+"/antispam.lua", antispamLoader)
	if out, err := run(ctx, time.Minute, "rspamadm", "configtest"); err != nil {
		_ = os.Remove(antispamLoader)
		return fmt.Errorf("rspamd does not take the configuration: %s", strings.TrimSpace(lastLines(string(out), 5)))
	}
	return systemctl(ctx, "restart", "rspamd")
}

// antispamOff leaves the filter as the panel sets it up without the module.
func antispamOff(ctx context.Context) error {
	changed := managedBySOVA(antispamLoader)
	if changed {
		if err := os.Remove(antispamLoader); err != nil {
			return err
		}
	}
	for _, p := range []string{antispamDir + "/antispam.lua", antispamDir + "/policy.json"} {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	if err := phpNamesScript(ctx, false); err != nil {
		return err
	}
	if !changed {
		return nil
	}
	return systemctl(ctx, "restart", "rspamd")
}

func ownedDir(path string, uid, gid int, mode os.FileMode) error {
	if err := os.Mkdir(path, mode); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	if fi, err := os.Lstat(path); err != nil || !fi.IsDir() {
		return fmt.Errorf("%s is not a folder", path)
	}
	if err := os.Lchown(path, uid, gid); err != nil {
		return err
	}
	return os.Chmod(path, mode)
}

func systemMailHost(ctx context.Context) string {
	out, err := run(ctx, 10*time.Second, "postconf", "-h", "myhostname")
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(string(out)))
}

func lookupUID(name string) string {
	u, err := user.Lookup(name)
	if err != nil {
		return ""
	}
	return u.Uid
}

// antispamPolicy adds what only the server knows: its mail name and the
// numbers of the sites' accounts. The engine meets a site as "uid:1001" or
// "usr:name", people know it as "site:name". "v" comes first in the file, the
// engine looks there for a change.
func antispamPolicy(raw json.RawMessage, host string, uid func(string) string) ([]byte, error) {
	var p map[string]json.RawMessage
	if len(raw) > 32<<20 || json.Unmarshal(raw, &p) != nil || p["policies"] == nil {
		return nil, errors.New("bad policy")
	}
	stops, given := map[string]bool{}, map[string]bool{}
	if s := p["stops"]; s != nil {
		if err := json.Unmarshal(s, &given); err != nil {
			return nil, errors.New("bad policy")
		}
	}
	for who := range given {
		if name, ok := strings.CutPrefix(who, "site:"); ok {
			stops["usr:"+name] = true
			if n := uid(name); n != "" {
				stops["uid:"+n] = true
			}
			continue
		}
		stops[who] = true
	}
	p["stops"], _ = json.Marshal(stops)
	p["host"], _ = json.Marshal(host)
	delete(p, "v")
	body, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(body)
	return append([]byte(`{"v":"`+hex.EncodeToString(sum[:12])+`",`), body[1:]...), nil
}

// phpNamesScript has PHP say in each letter which account and script it is
// from. The engine takes the line out again before the letter leaves.
func phpNamesScript(ctx context.Context, on bool) error {
	changed := false
	dirs, _ := filepath.Glob("/etc/php/*/*/conf.d")
	for _, d := range dirs {
		p := filepath.Join(d, antispamPHP)
		if on {
			c, err := writeIfChanged(p, []byte("; Managed by SOVA: SOVA Antispam shows which script sent a letter.\nmail.add_x_header = On\n"), 0o644)
			if err != nil {
				return err
			}
			changed = changed || c
		} else if err := os.Remove(p); err == nil {
			changed = true
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	if !changed {
		return nil
	}
	if w := reloadPHP(ctx); len(w) > 0 { // the setting waits for the next restart, mail works without
		log.Print("antispam: ", strings.Join(w, "; "))
	}
	return nil
}

func handleAntispamStatus(ctx context.Context, _ json.RawMessage) (any, error) {
	st := AntispamStatus{On: managedBySOVA(antispamLoader), Installed: mailInstalled(), MemoryMB: int64(MemTotalMB())}
	if !st.Installed {
		return st, nil
	}
	req, err := http.NewRequestWithContext(ctx, "GET", rspamdControl+"/stat", nil)
	if err != nil {
		return nil, err
	}
	c := &http.Client{Timeout: 5 * time.Second}
	if resp, err := c.Do(req); err == nil {
		var in struct {
			Statfiles []struct {
				Symbol   string  `json:"symbol"`
				Revision float64 `json:"revision"`
			} `json:"statfiles"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&in)
		resp.Body.Close()
		for _, f := range in.Statfiles {
			switch f.Symbol {
			case "BAYES_SPAM":
				st.Spam += int64(f.Revision)
			case "BAYES_HAM":
				st.Ham += int64(f.Revision)
			}
		}
	}
	if managedBySOVA(antispamVirus) {
		out, _ := run(ctx, 10*time.Second, "systemctl", "is-active", "clamav-daemon")
		st.Antivirus = strings.TrimSpace(string(out)) == "active"
	}
	return st, nil
}

// ---- the journal

// AntispamBatch is a part of what the engine and the mailboxes wrote down. It
// is given again until acknowledged by its token.
type AntispamBatch struct {
	Records []json.RawMessage `json:"records"`
	Moves   []json.RawMessage `json:"moves"`
	Token   AntispamToken     `json:"token"`
	More    bool              `json:"more"`
}

type AntispamToken struct {
	File  string   `json:"file"`
	Next  int64    `json:"next"`
	Done  bool     `json:"done"`
	Moves []string `json:"moves"`
}

const (
	batchBytes = 2 << 20
	batchMoves = 100
)

func handleAntispamRead(ctx context.Context, _ json.RawMessage) (any, error) {
	antispamMu.Lock()
	defer antispamMu.Unlock()
	return antispamRead(ctx, antispamSpool, antispamState+"/taken", antispamState+"/moves", learnLetter)
}

func antispamRead(ctx context.Context, spool, taken, moves string, learn func(context.Context, string, []byte) error) (*AntispamBatch, error) {
	b := &AntispamBatch{Records: []json.RawMessage{}, Moves: []json.RawMessage{}, Token: AntispamToken{Moves: []string{}}}
	list := func() []string {
		files, _ := filepath.Glob(taken + "/*.log")
		slices.Sort(files) // by the time they were taken
		return files
	}
	files := list()
	if len(files) == 0 {
		fresh, _ := filepath.Glob(spool + "/*.log")
		for i, f := range fresh {
			to := fmt.Sprintf("%s/%d-%04d.log", taken, time.Now().UnixNano(), i)
			if err := os.Rename(f, to); err != nil && !os.IsNotExist(err) {
				return nil, err
			}
		}
		if len(fresh) > 0 {
			time.Sleep(50 * time.Millisecond) // a line may be on its way into a file just taken
		}
		files = list()
	}
	if len(files) > 0 {
		if err := b.records(files[0]); err != nil {
			return nil, err
		}
		b.More = len(files) > 1 || !b.Token.Done
	}
	left, _ := os.ReadDir(moves)
	for _, e := range left {
		if !strings.HasSuffix(e.Name(), ".eml") {
			continue
		}
		if len(b.Token.Moves) >= batchMoves {
			b.More = true
			break
		}
		note, err := takeMove(ctx, filepath.Join(moves, e.Name()), learn)
		if errors.Is(err, errNoRspamd) {
			break // Rspamd is being restarted: they wait
		}
		b.Token.Moves = append(b.Token.Moves, e.Name())
		if err == nil {
			b.Moves = append(b.Moves, note)
		}
	}
	return b, nil
}

// records reads on where the last acknowledged part ended.
func (b *AntispamBatch) records(path string) error {
	b.Token.File = filepath.Base(path)
	off, _ := os.ReadFile(path + ".at")
	at, _ := strconv.ParseInt(string(off), 10, 64)
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return dropBroken(path, err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return dropBroken(path, errors.New("not a file"))
	}
	if _, err := f.Seek(at, io.SeekStart); err != nil {
		return err
	}
	r := bufio.NewReaderSize(f, 64<<10)
	for b.Token.Next = at; b.Token.Next-at < batchBytes; {
		line, err := r.ReadBytes('\n')
		b.Token.Next += int64(len(line))
		if line = bytes.TrimSpace(line); len(line) > 0 && len(line) < 64<<10 {
			if line = bytes.ToValidUTF8(line, []byte("?")); json.Valid(line) {
				b.Records = append(b.Records, siteNamed(line, userName))
			}
		}
		if err == io.EOF {
			b.Token.Done = true
			break
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func dropBroken(path string, err error) error {
	if rerr := os.Remove(path); rerr != nil {
		return errors.Join(err, rerr)
	}
	return fmt.Errorf("the engine's journal: %w", err)
}

func userName(uid string) string {
	u, err := user.LookupId(uid)
	if err != nil {
		return ""
	}
	return u.Username
}

// siteNamed calls a site by its account, however the engine met it.
func siteNamed(line []byte, name func(string) string) json.RawMessage {
	if !bytes.Contains(line, []byte(`"who":"u`)) {
		return line
	}
	var m map[string]json.RawMessage
	var who string
	if json.Unmarshal(line, &m) != nil || json.Unmarshal(m["who"], &who) != nil {
		return line
	}
	if n, ok := strings.CutPrefix(who, "usr:"); ok {
		who = "site:" + n
	} else if id, ok := strings.CutPrefix(who, "uid:"); ok {
		if n := name(id); n != "" {
			who = "site:" + n
		}
	}
	m["who"], _ = json.Marshal(who)
	out, err := json.Marshal(m)
	if err != nil {
		return line
	}
	return out
}

func readPlain(path string, most int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > most {
		return nil, errors.New("not a file to read")
	}
	return io.ReadAll(io.LimitReader(f, most))
}

func handleAntispamAck(_ context.Context, raw json.RawMessage) (any, error) {
	var t AntispamToken
	if err := decode(raw, &t); err != nil {
		return nil, err
	}
	antispamMu.Lock()
	defer antispamMu.Unlock()
	return nil, antispamAck(t, antispamState+"/taken", antispamState+"/moves")
}

func antispamAck(t AntispamToken, taken, moves string) error {
	plain := func(n string) bool { return n == filepath.Base(n) && n != "." && n != ".." }
	if t.File != "" {
		if !plain(t.File) || !strings.HasSuffix(t.File, ".log") {
			return errors.New("bad token")
		}
		p := filepath.Join(taken, t.File)
		if t.Done {
			for _, f := range []string{p + ".at", p} {
				if err := os.Remove(f); err != nil && !os.IsNotExist(err) {
					return err
				}
			}
		} else if err := os.WriteFile(p+".at", []byte(strconv.FormatInt(t.Next, 10)), 0o600); err != nil {
			return err
		}
	}
	for _, m := range t.Moves {
		if !plain(m) || !strings.HasSuffix(m, ".eml") {
			return errors.New("bad token")
		}
		if err := os.Remove(filepath.Join(moves, m)); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

// ---- learning

func learnLetter(ctx context.Context, class string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, "POST", rspamdControl+"/learn"+class, bytes.NewReader(body))
	if err != nil {
		return err
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", errNoRspamd, err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	switch resp.StatusCode {
	case 200, 204, 208: // 208: knows it already; 204: too little in it to learn
		return nil
	}
	return fmt.Errorf("rspamd: HTTP %d %s", resp.StatusCode, strings.TrimSpace(string(out)))
}

var errNoRspamd = errors.New("rspamd does not answer")

// takeMove reads a letter that a person has put into Junk or taken out, as
// moveScript left it: a line with the kind and the mailbox, then the letter.
// The filter learns it, and its sender is reported for the mailbox's lists.
func takeMove(ctx context.Context, path string, learn func(context.Context, string, []byte) error) (json.RawMessage, error) {
	raw, err := readPlain(path, learnMost)
	if err != nil {
		return nil, err
	}
	head, body, _ := bytes.Cut(raw, []byte("\n"))
	class, box, _ := strings.Cut(strings.ToLower(string(head)), " ")
	if class != "spam" && class != "ham" || !ValidMailAddress(box) {
		return nil, errors.New("not a letter that was moved")
	}
	if err := learn(ctx, class, body); err != nil {
		if errors.Is(err, errNoRspamd) {
			return nil, err
		}
		log.Print("antispam: learning: ", err)
	}
	note := map[string]any{"kind": class, "box": box, "t": time.Now().Unix()}
	if m, err := mail.ReadMessage(bytes.NewReader(body)); err == nil {
		note["mid"] = strings.Trim(strings.TrimSpace(m.Header.Get("Message-Id")), "<>")
		if from, err := mail.ParseAddress(m.Header.Get("From")); err == nil {
			note["from"] = strings.ToLower(from.Address)
		}
	}
	return json.Marshal(note)
}

type AntispamLearnParams struct {
	Class string   `json:"class"`
	Boxes []string `json:"boxes"`
	Mid   string   `json:"mid"`
	T     int64    `json:"t"`
}

type AntispamLearnResult struct {
	Found int `json:"found"` // mailboxes that still had the letter
	Moved int `json:"moved"`
}

// handleAntispamLearn finds a letter of the journal in the mailboxes it went
// to, teaches the filter and puts it into the folder where it belongs.
func handleAntispamLearn(ctx context.Context, raw json.RawMessage) (any, error) {
	var p AntispamLearnParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if p.Class != "spam" && p.Class != "ham" || len(p.Boxes) > 50 {
		return nil, errors.New("bad request")
	}
	res := AntispamLearnResult{}
	if p.Mid == "" {
		return res, nil
	}
	uid, gid, err := lookupIDs(mailUser)
	if err != nil {
		return nil, err
	}
	learned := false
	for _, a := range p.Boxes {
		if !ValidMailAddress(a) {
			return nil, errors.New("bad address")
		}
		local, dom, _ := strings.Cut(a, "@")
		dir := filepath.Join(MailRoot, dom, local, "Maildir")
		path := findLetter(dir, p.Mid, p.T)
		if path == "" {
			continue
		}
		res.Found++
		if !learned {
			body, err := readPlain(path, learnMost)
			if err == nil {
				err = learnLetter(ctx, p.Class, body)
			}
			if err != nil {
				return nil, err
			}
			learned = true
		}
		moved, err := placeLetter(dir, path, p.Class == "spam", uid, gid)
		if err != nil {
			return nil, err
		}
		if moved {
			res.Moved++
		}
	}
	return res, nil
}

const AntispamLetterMost = 512 << 10 // more than the text of any letter

type AntispamLetterResult struct {
	Raw []byte `json:"raw"` // its beginning; nothing: no mailbox has it any more
}

// handleAntispamLetter reads a letter of the journal for a person who asks what
// is wrong with it.
func handleAntispamLetter(_ context.Context, raw json.RawMessage) (any, error) {
	var p AntispamLearnParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if len(p.Boxes) > 50 {
		return nil, errors.New("bad request")
	}
	res := AntispamLetterResult{}
	for _, a := range p.Boxes {
		if !ValidMailAddress(a) {
			return nil, errors.New("bad address")
		}
		if p.Mid == "" || res.Raw != nil {
			continue
		}
		local, dom, _ := strings.Cut(a, "@")
		path := findLetter(filepath.Join(MailRoot, dom, local, "Maildir"), p.Mid, p.T)
		if path == "" {
			continue
		}
		f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
		if err != nil {
			continue
		}
		b, err := io.ReadAll(io.LimitReader(f, AntispamLetterMost))
		f.Close()
		if err == nil {
			res.Raw = b
		}
	}
	return res, nil
}

// findLetter looks through the inbox and Junk for a Message-ID, among the
// letters that came about then.
func findLetter(dir, mid string, t int64) string {
	for _, sub := range []string{".Junk/new", ".Junk/cur", "new", "cur"} {
		list, _ := os.ReadDir(filepath.Join(dir, sub))
		for _, e := range list {
			// A Maildir name begins with the time of delivery.
			sec, _, _ := strings.Cut(e.Name(), ".")
			at, err := strconv.ParseInt(sec, 10, 64)
			if err != nil || !e.Type().IsRegular() || t > 0 && (at < t-3600 || at > t+5*86400) {
				continue
			}
			p := filepath.Join(dir, sub, e.Name())
			if letterID(p) == mid {
				return p
			}
		}
	}
	return ""
}

func letterID(path string) string {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return ""
	}
	defer f.Close()
	m, err := mail.ReadMessage(bufio.NewReader(io.LimitReader(f, 256<<10)))
	if err != nil {
		return ""
	}
	return strings.Trim(strings.TrimSpace(m.Header.Get("Message-Id")), "<>")
}

func placeLetter(dir, path string, junk bool, uid, gid int) (bool, error) {
	sub := filepath.Base(filepath.Dir(path)) // new or cur
	was := filepath.Base(filepath.Dir(filepath.Dir(path))) == ".Junk"
	if was == junk {
		return false, nil
	}
	to := dir
	if junk {
		to = filepath.Join(dir, ".Junk")
		for _, d := range []string{to, to + "/tmp", to + "/new", to + "/cur"} {
			if err := mkdirOwned(d, uid, gid); err != nil {
				return false, err
			}
		}
	}
	return true, os.Rename(path, filepath.Join(to, sub, filepath.Base(path)))
}

type AntispamTrainResult struct {
	Spam int `json:"spam"`
	Ham  int `json:"ham"`
}

const trainBox, trainAll = 200, 2000 // letters of a kind

// handleAntispamTrain teaches the filter on the mail there already is: what
// lies in Junk is spam, what people wrote or read and kept is not.
func handleAntispamTrain(ctx context.Context, _ json.RawMessage) (any, error) {
	res := AntispamTrainResult{}
	boxes, _ := filepath.Glob(MailRoot + "/*/*/Maildir")
	for _, dir := range boxes {
		one := func(class string, n *int, subs []string, ok func(string) bool) error {
			done := 0
			for _, sub := range subs {
				list, _ := os.ReadDir(filepath.Join(dir, sub))
				slices.Reverse(list) // the newest first
				for _, e := range list {
					if done >= trainBox || *n >= trainAll {
						return nil
					}
					if ctx.Err() != nil {
						return ctx.Err()
					}
					if !e.Type().IsRegular() || !ok(e.Name()) {
						continue
					}
					body, err := readPlain(filepath.Join(dir, sub, e.Name()), 2<<20)
					if err != nil {
						continue
					}
					if err := learnLetter(ctx, class, body); err != nil {
						return err
					}
					done++
					*n++
				}
			}
			return nil
		}
		if err := one("spam", &res.Spam, []string{".Junk/cur", ".Junk/new"}, func(string) bool { return true }); err != nil {
			return nil, err
		}
		old := time.Now().Add(-3 * 24 * time.Hour).Unix()
		if err := one("ham", &res.Ham, []string{".Sent/cur", "cur"}, func(name string) bool {
			sec, _, _ := strings.Cut(name, ".")
			at, err := strconv.ParseInt(sec, 10, 64)
			_, flags, _ := strings.Cut(name, ":2,")
			return err == nil && at < old && strings.Contains(flags, "S") && !strings.Contains(flags, "T")
		}); err != nil {
			return nil, err
		}
	}
	return res, nil
}

// ---- attachments and viruses

const antivirusConf = `# Managed by SOVA: attachments are checked by ClamAV.
clamav {
  type = "clamav";
  symbol = "CLAM_VIRUS";
  action = "reject";
  message = "This letter carries a virus: \"${VIRUS}\"";
  scan_mime_parts = true;
  scan_text_mime = false;
  max_size = 20000000;
  servers = "/run/clamav/clamd.ctl";
}
`

// AntivirusMemoryMB: ClamAV keeps its signatures, over a gigabyte, in memory.
const AntivirusMemoryMB = 2800

type AntispamVirusParams struct {
	On bool `json:"on"`
}

func handleAntispamAntivirus(ctx context.Context, raw json.RawMessage) (any, error) {
	var p AntispamVirusParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	antispamMu.Lock()
	defer antispamMu.Unlock()
	if !p.On {
		if !managedBySOVA(antispamVirus) {
			return nil, nil
		}
		if err := os.Remove(antispamVirus); err != nil {
			return nil, err
		}
		return nil, errors.Join(systemctl(ctx, "restart", "rspamd"), systemctl(ctx, "disable", "--now", "clamav-daemon"))
	}
	if MemTotalMB() < AntivirusMemoryMB {
		return nil, errors.New("too little memory for ClamAV")
	}
	if !installed("clamav-daemon") {
		if err := installQuietly(ctx, []string{"clamav-daemon", "clamav-freshclam"}); err != nil {
			return nil, err
		}
	}
	_ = systemctl(ctx, "enable", "--now", "clamav-freshclam")
	// The daemon does not start without signatures: the first download takes minutes.
	for virusBase() == 0 {
		select {
		case <-ctx.Done():
			return nil, errors.New("the virus signatures have not been downloaded")
		case <-time.After(5 * time.Second):
		}
	}
	if err := systemctl(ctx, "enable", "--now", "clamav-daemon"); err != nil {
		return nil, err
	}
	if _, err := writeIfChanged(antispamVirus, []byte(antivirusConf), 0o644); err != nil {
		return nil, err
	}
	return nil, systemctl(ctx, "restart", "rspamd")
}

// ---- Dovecot's side of learning

const learnScript = `# Managed by SOVA: SOVA Antispam learns from what people move.
require ["vnd.dovecot.pipe", "copy", "imapsieve", "environment", "variables"];
if environment :matches "imap.user" "*" { set "user" "${1}"; }
%spipe :copy "moved" ["%s", "${user}"];
`

// moveScript is run by Dovecot as vmail. Dovecot gives its programs little
// memory, too little for Go, so it only puts the letter down for the agent. It
// never fails the move itself, and with thousands waiting the rest is skipped.
const moveScript = `#!/bin/sh
# Managed by SOVA. A failure here must not stop the move.
cd ` + antispamState + `/moves 2>/dev/null || { cat >/dev/null; exit 0; }
[ "$(ls | wc -l)" -lt 2000 ] || { cat >/dev/null; exit 0; }
umask 077
f=$(mktemp ./XXXXXXXXXXXX.tmp) || { cat >/dev/null; exit 0; }
{ echo "$1 $2"; head -c 2000000; cat >/dev/null; } >"$f" && mv "$f" "${f%.tmp}.eml"
exit 0
`

// writeLearnScripts keeps the scripts Dovecot runs on a move. Emptying Junk
// into Trash is not a word in the spam's favour.
func writeLearnScripts(ctx context.Context) error {
	uid, gid, err := lookupIDs(mailUser)
	if err != nil {
		return err
	}
	if err := ownedDir(antispamState, 0, 0, 0o711); err != nil {
		return err
	}
	if err := ownedDir(antispamState+"/moves", uid, gid, 0o700); err != nil {
		return err
	}
	if err := ownedDir(sieveBin, 0, 0, 0o755); err != nil {
		return err
	}
	if _, err := writeIfChanged(sieveBin+"/moved", []byte(moveScript), 0o755); err != nil {
		return err
	}
	for name, text := range map[string]string{
		"learn-spam": fmt.Sprintf(learnScript, "", "spam"),
		"learn-ham":  fmt.Sprintf(learnScript, "if environment :matches \"imap.mailbox\" [\"Trash\", \"Junk\"] { stop; }\n", "ham"),
	} {
		p := dovecotSieve + "/" + name + ".sieve"
		c, err := writeIfChanged(p, []byte(text), 0o644)
		if err != nil {
			return err
		}
		if c || !fileExists(dovecotSieve+"/"+name+".svbin") {
			if out, err := run(ctx, time.Minute, "sievec", "-x", "+vnd.dovecot.pipe +vnd.dovecot.environment +imapsieve", "-P", "sieve_imapsieve", "-P", "sieve_extprograms", p); err != nil {
				return fmt.Errorf("sievec %s: %v: %s", name, err, strings.TrimSpace(string(out)))
			}
		}
	}
	return nil
}

// dovecotLearning adds to the configuration what runs those scripts.
func dovecotLearning(major, conf string) string {
	if major == "2.3" {
		return strings.NewReplacer(
			"mail_plugins = $mail_plugins imap_quota\n", "mail_plugins = $mail_plugins imap_quota imap_sieve\n",
			"plugin {\n", `plugin {
  sieve_plugins = sieve_imapsieve sieve_extprograms
  sieve_pipe_bin_dir = `+sieveBin+`
  sieve_global_extensions = +vnd.dovecot.pipe +vnd.dovecot.environment
  imapsieve_mailbox1_name = Junk
  imapsieve_mailbox1_causes = COPY APPEND
  imapsieve_mailbox1_before = file:`+dovecotSieve+`/learn-spam.sieve
  imapsieve_mailbox2_name = *
  imapsieve_mailbox2_from = Junk
  imapsieve_mailbox2_causes = COPY
  imapsieve_mailbox2_before = file:`+dovecotSieve+`/learn-ham.sieve
`).Replace(conf)
	}
	conf = strings.NewReplacer(
		"    special_use = \\Junk\n    auto = subscribe\n", `    special_use = \Junk
    auto = subscribe
    sieve_script learn-spam {
      type = before
      cause = copy append
      driver = file
      path = `+dovecotSieve+`/learn-spam.sieve
    }
`,
		"    imap_quota = yes\n", "    imap_quota = yes\n    imap_sieve = yes\n").Replace(conf)
	return conf + `
imapsieve_from Junk {
  sieve_script learn-ham {
    type = before
    cause = copy
    driver = file
    path = ` + dovecotSieve + `/learn-ham.sieve
  }
}
sieve_plugins {
  sieve_imapsieve = yes
  sieve_extprograms = yes
}
sieve_global_extensions {
  vnd.dovecot.pipe = yes
  vnd.dovecot.environment = yes
}
sieve_pipe_bin_dir = ` + sieveBin + `
`
}
