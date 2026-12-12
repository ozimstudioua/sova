package agent

import "testing"

func TestHostsRenamed(t *testing.T) {
	in := "127.0.0.1\tlocalhost\n::1\tlocalhost ip6-localhost\n31.1.1.1\told.example.com old\n"
	got := hostsRenamed(in, "old.example.com", "srv.example.net")
	want := "127.0.0.1\tlocalhost\n::1\tlocalhost ip6-localhost\n31.1.1.1\tsrv.example.net srv\n"
	if got != want {
		t.Errorf("renamed:\n%q", got)
	}
	got = hostsRenamed("127.0.0.1\tlocalhost\n", "x", "srv.example.net")
	if want := "127.0.0.1\tlocalhost\n127.0.1.1\tsrv.example.net srv\n"; got != want {
		t.Errorf("added:\n%q", got)
	}
	// already there: left as is
	in = "127.0.0.1\tlocalhost\n31.1.1.1\tsrv.example.net\n"
	if got := hostsRenamed(in, "srv.example.net", "srv.example.net"); got != in {
		t.Errorf("same name:\n%q", got)
	}
}
