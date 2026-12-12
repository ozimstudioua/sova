package agent

import "testing"

func TestFTPNames(t *testing.T) {
	for _, s := range []string{"anna", "anna.ftp", "a1_b-c"} {
		if !ValidFTPLogin(s) {
			t.Errorf("login %q refused", s)
		}
	}
	for _, s := range []string{"", "a", "1abc", "Anna", "a b", "a:b", "root/x"} {
		if ValidFTPLogin(s) {
			t.Errorf("login %q accepted", s)
		}
	}
	for _, s := range []string{"", "www", "www/example.com", "www/my site", "a/b/c"} {
		if !ValidFTPDir(s) {
			t.Errorf("dir %q refused", s)
		}
	}
	for _, s := range []string{"..", "www/..", "../etc", "/www", "www/", "www//x", "./www", "a\nb", "a:b"} {
		if ValidFTPDir(s) {
			t.Errorf("dir %q accepted", s)
		}
	}
}
