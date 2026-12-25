package panel

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"sort"
	"sova/internal/agent"
	"strings"
	"testing"
)

func TestParseCronLine(t *testing.T) {
	for _, c := range []struct {
		line, sched, cmd string
		ok               bool
	}{
		{"17 10 * * * /opt/php74/bin/php /var/www/u/data/www/x/cron.php >/dev/null 2>&1", "17 10 * * *", "/usr/bin/php7.4 /var/www/u/data/www/x/cron.php >/dev/null 2>&1", true},
		{"@daily  wget -O /dev/null -q 'http://x/?a=1'", "@daily", "wget -O /dev/null -q 'http://x/?a=1'", true},
		{`0 3 * * * tar czf "b-$(date +\%F).tgz" www`, "0 3 * * *", `tar czf "b-$(date +%F).tgz" www`, true},
		{"PATH=/usr/bin:/bin", "", "", false},
		{"# 0 * * * * off", "", "", false},
		{"35 12 * * * /usr/local/fastpanel2/app/mogwai backup:plan -p 1", "", "", false},
		{"* * * *", "", "", false},
	} {
		got, ok := parseCronLine("u", c.line)
		if ok != c.ok || (ok && (got.Schedule != c.sched || got.Command != c.cmd)) {
			t.Errorf("%q: got %+v %v", c.line, got, ok)
		}
	}
}

func TestRelName(t *testing.T) {
	for in, want := range map[string]string{"gpt.pp.ua.": "@", "www.gpt.pp.ua.": "www", "dkim._domainkey.gpt.pp.ua.": "dkim._domainkey", "@": "@"} {
		if got := relName(in, "gpt.pp.ua"); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}

func TestDovecotHash(t *testing.T) {
	cram := "{CRAM-MD5}" + strings.Repeat("ab", 32)
	for in, want := range map[string]string{
		cram:                         cram,
		"$1$abcdefgh$0123456789abcd": "{MD5-CRYPT}$1$abcdefgh$0123456789abcd",
		"{PLAIN}secret":              "",
		"$6$saltsalt$hash.hash":      "$6$saltsalt$hash.hash",
	} {
		if got := dovecotHash(in); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
}

func TestMaildirRewrite(t *testing.T) {
	var src bytes.Buffer
	gw := gzip.NewWriter(&src)
	tw := tar.NewWriter(gw)
	add := func(name string, typ byte, body string) {
		_ = tw.WriteHeader(&tar.Header{Name: name, Typeflag: typ, Mode: 0o600, Size: int64(len(body)), Linkname: "/etc/passwd"})
		_, _ = tw.Write([]byte(body))
	}
	add("ex.com/", tar.TypeDir, "")
	add("ex.com/info/", tar.TypeDir, "")
	add("ex.com/info/.maildir/", tar.TypeDir, "")
	add("ex.com/info/.maildir/cur/1:2,S", tar.TypeReg, "mail")
	add("ex.com/info/.maildir/dovecot.index", tar.TypeReg, "idx")
	add("ex.com/info/.maildir/.Sent/cur/2:2,S", tar.TypeReg, "sent")
	add("ex.com/info/sieve", tar.TypeReg, "x")
	add("ex.com/info/.maildir/evil", tar.TypeSymlink, "")
	add("other.com/a/.maildir/cur/x", tar.TypeReg, "no")
	_ = tw.Close()
	_ = gw.Close()

	gz, err := gzip.NewReader(maildirRewrite(&src, "ex.com"))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	var names []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, h.Name)
	}
	sort.Strings(names)
	want := []string{"ex.com/", "ex.com/info/", "ex.com/info/Maildir/", "ex.com/info/Maildir/.Sent/cur/2:2,S", "ex.com/info/Maildir/cur/1:2,S"}
	if strings.Join(names, " ") != strings.Join(want, " ") {
		t.Errorf("got %v\nwant %v", names, want)
	}
}

func TestPHPIniFrom(t *testing.T) {
	e := phpIniFrom(`{"short_open_tag":"On","date.timezone":"Europe/Berlin","sendmail_path":"/usr/sbin/sendmail -t -i -f 'a@b'","session.save_path":"/var/www/u/data/tmp","opcache.max_accelerated_files":"100000","max_input_vars":"10000"}`)
	if e == nil || e.Ini["short_open_tag"] != "On" || e.Ini["date.timezone"] != "Europe/Berlin" || e.Ini["max_input_vars"] != "10000" || len(e.Ini) != 3 {
		t.Errorf("got %+v", e)
	}
}

func TestFoldWildcardSets(t *testing.T) {
	a := func(n, v string) agent.DNSRecord { return agent.DNSRecord{Name: n, Type: "A", Value: v, TTL: 300} }
	recs := []agent.DNSRecord{a(wildcardProbe, "1.1.1.1"), a(wildcardProbe, "2.2.2.2"), a("www", "1.1.1.1"), a("x", "1.1.1.1"), a("x", "2.2.2.2")}
	out := foldWildcard(recs)
	names := map[string]int{}
	for _, r := range out {
		names[r.Name]++
	}
	if names["*"] != 2 || names["www"] != 1 || names["x"] != 0 {
		t.Errorf("got %v", names)
	}
}

func TestWholeRedirect(t *testing.T) {
	for conf, want := range map[string]string{
		"location ~ / {\n   return 301 https://rukami.in.ua/maker/36/;\n}\n": "https://rukami.in.ua/maker/36/",
		"# x\nreturn 302 http://example.com;":                                "http://example.com",
		"rewrite ^ https://example.com/ permanent;":                          "https://example.com/",
		"location / { return 301 https://e.com$request_uri; }":               "",
		"location /a { return 301 https://e.com; }":                          "",
		"client_max_body_size 1g;":                                           "",
		"":                                                                   "",
	} {
		got, ok := wholeRedirect(conf)
		if got != want || ok != (want != "") {
			t.Errorf("%q: got %q %v", conf, got, ok)
		}
	}
}

func TestShortOpenTag(t *testing.T) {
	for in, want := range map[string]bool{
		"":                                  true,
		"; short_open_tag\nmemory_limit=1G": true,
		"short_open_tag = Off":              false,
		"short_open_tag=On":                 true,
		"short_open_tag = Off\nshort_open_tag = On": true,
	} {
		if got := shortOpenTag(in); got != want {
			t.Errorf("%q: %v", in, got)
		}
	}
}

func TestSameMachine(t *testing.T) {
	var here string
	for _, f := range machineFiles {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Skip(err)
		}
		here += string(b)
	}
	if !sameMachine(here) {
		t.Error("this server must know itself")
	}
	id, _, _ := strings.Cut(here, "\n")
	for _, other := range []string{"", id + "\n", id + "\n00000000-0000-0000-0000-000000000000\n"} {
		if sameMachine(other) {
			t.Errorf("%q is another server", other)
		}
	}
}
