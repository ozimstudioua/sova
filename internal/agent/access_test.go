package agent

import (
	"os"
	"strings"
	"testing"
)

func TestCron(t *testing.T) {
	for _, s := range []string{"* * * * *", "*/5 0-6 1,15 jan mon-fri", "@daily"} {
		if !ValidCronSchedule(s) {
			t.Errorf("%q should be valid", s)
		}
	}
	for _, s := range []string{"", "* * * *", "* * * * * *", "* * * * ;", "@every", "*  * * * *", "* * * * *\n"} {
		if ValidCronSchedule(s) {
			t.Errorf("%q should be rejected", s)
		}
	}
	for _, c := range []string{"", " php x", "a\nb", "a\rb", "x\x00"} {
		if ValidCronCommand(c) {
			t.Errorf("command %q should be rejected", c)
		}
	}
	got := RenderCrontab("o", []CronJob{{ID: 1, Schedule: "@daily", Command: "date +%F", Enabled: true}, {ID: 2, Schedule: "* * * * *", Command: "x", Enabled: false}})
	if !strings.Contains(got, `@daily date +\%F`) || !strings.Contains(got, "# [disabled 2] * * * * * x") || !strings.Contains(got, "HOME=/var/www/o/data") {
		t.Fatal(got)
	}
}

func TestKeys(t *testing.T) {
	good := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGd5V7dm9sQ0sMN9C3bm4OUBRhVYGv1qY6pz8c6l8cW0 me@laptop"
	out, err := NormalizeKeys([]string{good, "", "  "})
	if err != nil || len(out) != 1 || out[0] != good {
		t.Fatalf("%v %v", out, err)
	}
	for _, bad := range []string{"command=\"/bin/sh\" " + good, "ssh-ed25519 notbase64", "hello"} {
		if _, err := NormalizeKeys([]string{bad}); err == nil {
			t.Errorf("%q should be rejected", bad)
		}
	}
}

func TestAccountField(t *testing.T) {
	f := t.TempDir() + "/passwd"
	if err := os.WriteFile(f, []byte("anna2:x:1001:1001::/var/www/anna2:/bin/sh\nanna:x:1002:1002::/var/www/anna:/bin/bash\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if v := accountField(f, "anna", 6); v != "/bin/bash" {
		t.Fatal(v)
	}
	if accountField(f, "bohdan", 6) != "" || accountField(f+"x", "anna", 6) != "" || accountField(f, "anna", 9) != "" {
		t.Fatal("made up")
	}
}

// Sessions end for those who lost something, and only for them.
func TestFTPGone(t *testing.T) {
	gone := ftpGone([]byte("anna:h1:1:1::/a/./::\nbohdan:h2:2:2::/b/./::\nvira:h3:3:3::/c/./::\n"), []byte("anna:h1:1:1::/a/./::\nvira:NEW:3:3::/c/./::\n"))
	if len(gone) != 2 || !gone["bohdan"] || !gone["vira"] {
		t.Fatal(gone)
	}
	who := "101|anna|5|IDLE||host|ip|21|0|0|0|0\n102|bohdan|5|DL|x.zip|host|ip|21|0|0|0|0\n\nxx|vira|\n"
	if p := ftpSessions(who, gone); len(p) != 1 || p[0] != 102 {
		t.Fatal(p)
	}
}
