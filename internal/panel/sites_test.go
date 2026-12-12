package panel

import (
	"testing"

	"sova/internal/agent"
)

func TestDefaultOwnerName(t *testing.T) {
	cases := map[string]string{
		"example.com":                       "example_com_usr",
		"xn--80aairftm.test":                "xn__80aairftm_test_usr",
		"1site.com":                         "u1site_com_usr",
		"very-long-subdomain.example.co.uk": "very_long_subdomain_example_usr",
	}
	for in, want := range cases {
		got := defaultOwnerName(in)
		if got != want {
			t.Errorf("%s: got %s, want %s", in, got, want)
		}
		if !agent.ValidSysUser(got) {
			t.Errorf("%s: %s is not a valid owner name", in, got)
		}
	}
}
