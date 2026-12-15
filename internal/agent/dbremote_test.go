package agent

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestRemoteSource(t *testing.T) {
	for in, want := range map[string]string{"203.0.113.7": "203.0.113.7", " 203.0.113.7/32 ": "203.0.113.7", "203.0.113.77/24": "203.0.113.0/24", "::ffff:203.0.113.7": "203.0.113.7",
		"2001:DB8::1": "2001:db8::1", "10.0.0.5": "10.0.0.5",
		"": "", "0.0.0.0/0": "", "203.0.0.0/16": "", "127.0.0.1": "", "::1": "", "2001:db8::/64": "", "fe80::1%eth0": "", "%": "", "example.com": "", "0.0.0.0": "", "1.2.3.4'": "", "::ffff:1.2.3.4/128": ""} {
		p, err := RemoteSource(in)
		if got := SourceText(p); want == "" && err == nil || want != "" && (err != nil || got != want) {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
}

func TestRemotePieces(t *testing.T) {
	p := DBRemoteParams{Access: []DBRemoteAccess{
		{Engine: "mysql", Name: "shop", Users: []string{"u"}, Sources: []string{"203.0.113.7", "198.51.100.0/24"}},
		{Engine: "mysql", Name: "blog", Users: []string{"u"}, Sources: []string{"203.0.113.7"}},
		{Engine: "pgsql", Name: "all", Users: []string{"u", "old"}, Sources: []string{"2001:db8::1"}},
	}}
	w := p.wantedAccounts()
	if len(w) != 2 || w[0].Host != "198.51.100.0/255.255.255.0" || strings.Join(w[1].DBs, ",") != "blog,shop" {
		t.Errorf("%+v", w)
	}
	for from, want := range map[string]bool{"198.51.100.9:5000": true, "198.51.101.9:5000": false, "localhost": false, "::ffff:198.51.100.9:5": true} {
		if w[0].covers(from) != want {
			t.Error(from)
		}
	}
	g := renderGuard([]guardPort{{port: 3306, sources: p.sources("mysql")}, {port: 5432, sources: p.sources("pgsql"), open: true}})
	for _, s := range []string{"tcp dport 3306 ip saddr 203.0.113.7 meta mark", "tcp dport 3306 drop\n", "tcp dport 5432 ip6 saddr 2001:db8::1 meta mark"} {
		if !strings.Contains(g, s) {
			t.Errorf("no %q in\n%s", s, g)
		}
	}
	if strings.Contains(g, "5432 drop") {
		t.Error("a port that was open before is closed")
	}
	old := "local all all peer\n"
	text := putHBA(old, p.hbaLines(map[string]bool{"old": true}))
	if !strings.Contains(text, "\nhostssl \"all\" \"old\" 2001:db8::1/128 md5\n") || !strings.Contains(text, "\"u\" 2001:db8::1/128 scram-sha-256\n") {
		t.Error(text)
	}
	if putHBA(text, p.hbaLines(map[string]bool{"old": true})) != text || putHBA(text+"# after\n", nil) != old+"# after\n" {
		t.Error("the lines are not replaced cleanly")
	}
	for s, want := range map[string]bool{"127.0.0.1": true, "localhost,::1": true, "*": false, "0.0.0.0": false, "127.0.0.1,10.0.0.1": false, "": true} {
		if localOnly(s) != want {
			t.Error(s)
		}
	}
}

// TestDBRemoteLive needs root, MariaDB or MySQL, nftables and nothing to lose.
func TestDBRemoteLive(t *testing.T) {
	if os.Getenv("SOVA_TEST_DBREMOTE") != "1" {
		t.Skip("set SOVA_TEST_DBREMOTE=1 as root on a test server")
	}
	ctx := context.Background()
	sh := func(cmd string) string {
		out, _ := exec.Command("sh", "-c", cmd).CombinedOutput()
		return strings.TrimSpace(string(out))
	}
	clean := func() {
		_, _ = handleDBRemote(ctx, mustJSON(DBRemoteParams{Restart: true}))
		_, _ = handleDBDrop(ctx, mustJSON(DBDropParams{Engine: "mysql", Name: "t_rem", Users: []string{"t_rem"}}))
		sh("ip netns del t_rem; ip link del t_rem0")
	}
	clean()
	defer clean()
	sh(`ip netns add t_rem && ip link add t_rem0 type veth peer name t_rem1 && ip link set t_rem1 netns t_rem && ip addr add 10.99.7.1/24 dev t_rem0 && ip link set t_rem0 up &&
		ip netns exec t_rem ip addr add 10.99.7.2/24 dev t_rem1 && ip netns exec t_rem ip addr add 10.99.7.3/24 dev t_rem1 && ip netns exec t_rem ip link set t_rem1 up`)
	if _, err := handleDBCreate(ctx, mustJSON(DBCreateParams{Engine: "mysql", Name: "t_rem", User: "t_rem", Password: "secret-word-1"})); err != nil {
		t.Fatal(err)
	}
	from := func(addr string) { sh("ip netns exec t_rem ip route replace 10.99.7.0/24 dev t_rem1 src " + addr) }
	// The panel's firewall, when it is on here, has its own rule for this.
	sh("nft insert rule inet sova input meta mark " + remoteMark + " accept")
	ask := func(opt, q string) string {
		return sh("ip netns exec t_rem timeout 5 mariadb --connect-timeout=3 " + opt + " -h10.99.7.1 -ut_rem -psecret-word-1 t_rem -NBe \"" + q + "\" 2>&1")
	}
	p := DBRemoteParams{MySQL: true, Access: []DBRemoteAccess{{Engine: "mysql", Name: "t_rem", Users: []string{"t_rem"}, Sources: []string{"10.99.7.2"}}}}
	sync := func() DBRemoteStatus {
		t.Helper()
		v, err := handleDBRemote(ctx, mustJSON(p))
		if err != nil {
			t.Fatal(err)
		}
		return v.(DBRemoteStatus)
	}
	if st := sync(); st.MySQL.On {
		t.Error("on without a restart", st)
	}
	p.Restart = true
	if st := sync(); !st.MySQL.On || st.MySQL.Error != "" {
		t.Fatal(st)
	}
	p.Restart = false
	if v := ask("--ssl", "SELECT CURRENT_USER(); CREATE VIEW v AS SELECT 5 x; SHOW STATUS LIKE 'Ssl_cipher'"); !strings.HasPrefix(v, "t_rem@10.99.7.2\nSsl_cipher\tTLS") {
		t.Error(v)
	}
	if v := ask("--skip-ssl", "SELECT 1"); !strings.Contains(v, "Access denied") {
		t.Error("without TLS:", v)
	}
	from("10.99.7.3")
	if v := ask("--ssl", "SELECT 1"); strings.HasPrefix(v, "1") {
		t.Error("another address got in:", v)
	}
	p.Access[0].Sources = []string{"10.99.7.0/24"}
	sync()
	if v := ask("--ssl", "SELECT x, CURRENT_USER() FROM v"); v != "5\tt_rem@10.99.7.0/255.255.255.0" {
		t.Error("a network:", v)
	}
	if v := sh(`mariadb -NBe "SELECT DEFINER FROM information_schema.VIEWS WHERE TABLE_SCHEMA = 't_rem'"`); v != "t_rem@localhost" {
		t.Error("the view has lost its definer:", v)
	}
	// Into the trash and back.
	if _, err := handleDBClose(ctx, mustJSON(DBCloseParams{Engine: "mysql", Name: "t_rem"})); err != nil {
		t.Fatal(err)
	}
	if v := ask("--ssl", "SELECT 1"); !strings.Contains(v, "ERROR") {
		t.Error("closed:", v)
	}
	if _, err := handleDBOpen(ctx, mustJSON(DBCloseParams{Engine: "mysql", Name: "t_rem"})); err != nil {
		t.Fatal(err)
	}
	sync()
	if v := ask("--ssl", "SELECT x FROM v"); v != "5" {
		t.Error("opened again:", v)
	}
	clean()
	if v := sh("ss -ltnH 'sport = :3306' | awk '{print $4}'"); v != "127.0.0.1:3306" {
		t.Error("still listens:", v)
	}
	if v := sh("nft list tables"); strings.Contains(v, "sova_db") {
		t.Error("the guard stays")
	}
}
