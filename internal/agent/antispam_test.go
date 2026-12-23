package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestAntispamPolicy(t *testing.T) {
	uid := func(n string) string { return map[string]string{"shop": "1001"}[n] }
	b, err := antispamPolicy(json.RawMessage(`{"policies":{},"stops":{"site:shop":true,"ann@a.test":true},"v":"theirs"}`), "mx.a.test", uid)
	if err != nil {
		t.Fatal(err)
	}
	// The engine compares the first 48 bytes.
	if !strings.HasPrefix(string(b), `{"v":"`) || strings.Index(string(b), `",`) > 40 {
		t.Fatalf("%s", b)
	}
	var p struct {
		V, Host string
		Stops   map[string]bool
	}
	if err := json.Unmarshal(b, &p); err != nil || p.Host != "mx.a.test" || p.V == "theirs" {
		t.Fatal(err, p)
	}
	if len(p.Stops) != 3 || !p.Stops["uid:1001"] || !p.Stops["usr:shop"] || !p.Stops["ann@a.test"] {
		t.Fatal(p.Stops)
	}
	again, _ := antispamPolicy(json.RawMessage(`{"policies":{},"stops":{"site:shop":true}}`), "mx.a.test", uid)
	if string(again[:48]) == string(b[:48]) {
		t.Fatal("a change does not show in the mark")
	}
	for _, bad := range []string{``, `[]`, `{}`, `{"policies":{},"stops":[1]}`} {
		if _, err := antispamPolicy(json.RawMessage(bad), "", uid); err == nil {
			t.Error("accepted", bad)
		}
	}
}

func TestSiteNamed(t *testing.T) {
	name := func(id string) string { return map[string]string{"1001": "shop"}[id] }
	for in, want := range map[string]string{
		`{"who":"uid:1001"}`: "site:shop", `{"who":"usr:shop"}`: "site:shop", `{"who":"uid:7"}`: "uid:7", `{"who":"user@a.test"}`: "user@a.test", `{"who":""}`: "",
	} {
		var m struct{ Who string }
		if json.Unmarshal(siteNamed([]byte(in), name), &m) != nil || m.Who != want {
			t.Errorf("%s: %q, want %q", in, m.Who, want)
		}
	}
}

func TestAntispamReadAndAck(t *testing.T) {
	dir := t.TempDir()
	spool, taken, moves := dir+"/spool", dir+"/taken", dir+"/moves"
	for _, d := range []string{spool, taken, moves} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	put := func(p, text string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	big := `{"id":"x","p":"` + strings.Repeat("a", 60000) + `"}` + "\n"
	put(spool+"/1.log", strings.Repeat(big, 50)+"broken\n")
	put(spool+"/2.log", `{"id":"last"}`+"\n")
	put(moves+"/a.eml", "ham Ann@a.test\nFrom: Tom <Tom@x.test>\r\nMessage-ID: <1@x>\r\n\r\nhi\r\n")
	put(moves+"/b.tmp", "ham ann@a.test\n")
	put(moves+"/d.eml", "rm -rf\n")
	secret := dir + "/secret"
	put(secret, `{"secret":1}`)
	if err := os.Symlink(secret, moves+"/c.eml"); err != nil {
		t.Fatal(err)
	}
	learned, down := "", true
	ctx := context.Background()
	learn := func(_ context.Context, class string, body []byte) error {
		if down {
			return errNoRspamd
		}
		learned = class + " " + string(body[:4])
		return nil
	}
	if b, err := antispamRead(ctx, spool, taken, moves, learn); err != nil || len(b.Moves)+len(b.Token.Moves) != 0 {
		t.Fatal("did not wait for Rspamd", err)
	}
	down = false
	n, m := 0, 0
	for i := 0; ; i++ {
		b, err := antispamRead(ctx, spool, taken, moves, learn)
		if err != nil || i > 9 {
			t.Fatal(i, err)
		}
		if i == 0 { // not acknowledged: the same again
			if c, _ := antispamRead(ctx, spool, taken, moves, learn); len(c.Records) != len(b.Records) || c.Token.File != b.Token.File || len(b.Records) == 50 {
				t.Fatal("not the same part again")
			}
		}
		n, m = n+len(b.Records), m+len(b.Moves)
		for _, x := range b.Moves {
			if !strings.Contains(string(x), `"box":"ann@a.test"`) || !strings.Contains(string(x), `"from":"tom@x.test"`) || !strings.Contains(string(x), `"mid":"1@x"`) || learned != "ham From" {
				t.Fatalf("%s, learned %q", x, learned)
			}
		}
		if err := antispamAck(b.Token, taken, moves); err != nil {
			t.Fatal(err)
		}
		if !b.More {
			break
		}
	}
	if n != 51 || m != 1 {
		t.Fatal(n, m)
	}
	if left, _ := os.ReadDir(taken); len(left) != 0 {
		t.Fatal("left behind:", left)
	}
	// The engine's folder may hold a link in place of a journal.
	if err := os.Symlink(secret, spool+"/3.log"); err != nil {
		t.Fatal(err)
	}
	if _, err := antispamRead(ctx, spool, taken, moves, learn); err == nil {
		t.Fatal("a link was read")
	}
	if b, err := antispamRead(ctx, spool, taken, moves, learn); err != nil || len(b.Records) != 0 {
		t.Fatal("stuck on it", err)
	}
	for _, bad := range []AntispamToken{{File: "../secret.log", Done: true}, {File: "secret"}, {Moves: []string{"../x.eml"}}} {
		if antispamAck(bad, taken, moves) == nil {
			t.Error("accepted", bad)
		}
	}
}

func TestFindAndPlaceLetter(t *testing.T) {
	dir := t.TempDir()
	for _, d := range []string{"new", "cur", "tmp", ".Junk/new", ".Junk/cur", ".Junk/tmp"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Now().Unix()
	name := func(sec int64, rest string) string { return strconv.FormatInt(sec, 10) + "." + rest }
	junk := filepath.Join(dir, ".Junk/cur", name(at, "M1.host:2,S"))
	for p, mid := range map[string]string{junk: "one@x", filepath.Join(dir, "cur", name(at-90000, "M2.host:2,S")): "two@x"} {
		if err := os.WriteFile(p, []byte("From: a@b.test\r\nMessage-ID: <"+mid+">\r\n\r\nhi\r\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := findLetter(dir, "one@x", at); got != junk {
		t.Fatal(got)
	}
	if findLetter(dir, "none@x", at) != "" || findLetter(dir, "two@x", at) != "" {
		t.Fatal("found what is not there or too old")
	}
	moved, err := placeLetter(dir, junk, false, os.Getuid(), os.Getgid())
	if err != nil || !moved || !fileExists(filepath.Join(dir, "cur", filepath.Base(junk))) {
		t.Fatal(moved, err)
	}
	if moved, err := placeLetter(dir, filepath.Join(dir, "cur", filepath.Base(junk)), false, os.Getuid(), os.Getgid()); moved || err != nil {
		t.Fatal(moved, err)
	}
}

func TestDovecotLearning(t *testing.T) {
	for major, want := range map[string][]string{
		"2.3": {"imap_quota imap_sieve\n", "sieve_plugins = sieve_imapsieve", "imapsieve_mailbox2_from = Junk"},
		"2.4": {"    imap_sieve = yes\n", "sieve_script learn-spam", "imapsieve_from Junk", "sieve_extprograms = yes"},
	} {
		plain := dovecotConfig(major, &MailSpec{}, "c", "k", 999)
		with := dovecotLearning(major, plain)
		for _, w := range want {
			if strings.Count(with, w) != 1 {
				t.Errorf("%s: %q is there %d times", major, w, strings.Count(with, w))
			}
		}
		if strings.Contains(plain, "imap_sieve") {
			t.Error(major, "learns without being asked")
		}
	}
}
