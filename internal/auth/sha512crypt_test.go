package auth

import (
	"strings"
	"testing"
)

// Values from glibc crypt(3).
func TestSHA512Crypt(t *testing.T) {
	for _, c := range []struct{ key, salt, want string }{
		{"Hello world!", "saltstring", "$6$saltstring$svn8UoSVapNtMuq1ukKS4tPQd8iKwSMHWjl/O817G3uBnIFNjnQJuesI68u4OTLiBFdcbYEdFCoEOfaS35inz1"},
		{"we have a short salt string but not a short password", "short", "$6$short$qmfj2meTBr5G2EAGIJ4vjX7RpefsD4JzpEyTAeEUJdzdxlBS6pe8gdMHm5zFftaFSj/2p2bjBwyVS9ZhWpLZt."},
		{strings.Repeat("a", 100), "abcdefghijklmnop", "$6$abcdefghijklmnop$ZW3yixa3ExXjp32Kntt.IV2krvDXw.nWdGkqpCo65dluAx.25kaQM.iYywVP3SFVNEaptdOkL99N6Nf98Bmnr/"},
	} {
		if got := sha512Crypt([]byte(c.key), []byte(c.salt)); got != c.want {
			t.Errorf("sha512Crypt(%q, %q)\n got %s\nwant %s", c.key, c.salt, got, c.want)
		}
	}
	if h := SHA512Crypt("x"); !strings.HasPrefix(h, "$6$") || len(h) != 3+16+1+86 {
		t.Errorf("bad hash %q", h)
	}
}
