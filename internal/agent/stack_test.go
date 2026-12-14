package agent

import (
	"os"
	"testing"
)

func TestNeedrestartMode(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.MkdirAll(dir+"/conf.d", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dir+"/"+name, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want string) {
		t.Helper()
		if got := needrestartMode(dir); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	check("a") // not installed
	write("needrestart.conf", "# Restart mode: (l)ist only, (i)nteractive or (a)utomatically.\n#$nrconf{restart} = 'i';\n$nrconf{override_rc} = {\n};\n")
	check("a")
	write("conf.d/50-own.conf", "$nrconf{restart} = 'l';\n")
	check("l")
	write("conf.d/60-more.conf", "$nrconf{restart} = \"a\";\n")
	check("a")
	write("conf.d/70-ask.conf", "  $nrconf{'restart'} = 'i';\n")
	check("l")
}
