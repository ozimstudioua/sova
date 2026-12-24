package agent

import (
	"os"
	"testing"
)

func TestSiteThere(t *testing.T) {
	base := t.TempDir()
	if err := os.Mkdir(base+"/one", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(base+"/file", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		base, folder  string
		skip, missing bool
		fails         bool
	}{
		{base, "one", true, false, false},
		{base, "gone", true, true, false},
		{base, "gone", false, false, true},
		{base, "file", true, false, true},
		{base + "/away", "one", true, false, true}, // the owner's folder is not there: a disk not mounted
	} {
		missing, err := siteThere(c.base, c.folder, c.skip)
		if missing != c.missing || (err != nil) != c.fails {
			t.Errorf("%+v: %v %v", c, missing, err)
		}
	}
}
