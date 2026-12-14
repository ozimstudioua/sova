package panel

import (
	"slices"
	"testing"
)

func TestDeadMirrors(t *testing.T) {
	out := `apt-get install: n/g/gnupg2/gpgv_2.4.4-2ubuntu17.7_amd64.deb  Unable to connect to at.archive.ubuntu.com:http:
E: Failed to fetch http://at.archive.ubuntu.com/ubuntu/pool/main/d/distro-info/distro-info_1.7ubuntu0.1_amd64.deb  Unable to connect to at.archive.ubuntu.com:http:
E: Failed to fetch http://at.archive.ubuntu.com/ubuntu/pool/main/t/tmux/tmux_3.4-1ubuntu0.3_amd64.deb  Unable to connect to at.archive.ubuntu.com:http:
E: Failed to fetch https://nginx.org/packages/nginx.deb  Could not resolve 'nginx.org'
E: Failed to fetch http://security.ubuntu.com/ubuntu/old.deb  404  Not Found [IP: 91.189.91.82 80]
E: Unable to fetch some archives, maybe run apt-get update or try with --fix-missing?`
	if got := deadMirrors(out); !slices.Equal(got, []string{"at.archive.ubuntu.com", "nginx.org"}) {
		t.Fatalf("got %v", got)
	}
	if got := deadMirrors("dpkg: error processing package nginx"); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}

func TestOSUpgradeFailure(t *testing.T) {
	s := testServer(t)
	if s.osUpgradeFailure() != nil {
		t.Fatal("a failure with no upgrade")
	}
	add := func(status, e string) {
		if _, err := s.db.Exec(`INSERT INTO tasks (kind, status, error, finished_at) VALUES ('os.upgrade', ?, ?, 5)`, status, e); err != nil {
			t.Fatal(err)
		}
	}
	add("failed", "boom")
	if f := s.osUpgradeFailure(); f == nil || f.Error != "boom" || f.At != 5 {
		t.Fatalf("got %+v", f)
	}
	add("done", "")
	if s.osUpgradeFailure() != nil {
		t.Fatal("an upgrade that went through later must clear it")
	}
}
