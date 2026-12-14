package agent

import "testing"

func TestMergeKeys(t *testing.T) {
	const a = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGd5V7dm9sQ0sMN9C3bm4OUBRhVYGv1qY6pz8c6l8cW0"
	file := "# mine\n" + a + " laptop\nfrom=\"192.0.2.1\" " + a + " backup\n"
	same, err := mergeKeys(file, authorizedLines(file))
	if err != nil || same != file {
		t.Fatalf("%v\n%s", err, same)
	}
	got, err := mergeKeys(file, []string{`from="192.0.2.1" ` + a + " backup", "", " " + a + " new "})
	if want := "# mine\nfrom=\"192.0.2.1\" " + a + " backup\n" + a + " new\n"; err != nil || got != want {
		t.Fatalf("%v\n%s", err, got)
	}
	if got, err := mergeKeys(file, nil); err != nil || got != "# mine\n" {
		t.Fatalf("%v %q", err, got)
	}
	if got, err := mergeKeys("", []string{a}); err != nil || got != a+"\n" {
		t.Fatalf("%v %q", err, got)
	}
	// One entry is one line.
	if got, err := mergeKeys("", []string{a + " x\nssh-rsa AAAA"}); err != nil || got != a+" x\n" {
		t.Fatalf("%v %q", err, got)
	}
	// What was not there may not bring options or anything else.
	for _, bad := range []string{`command="id" ` + a, "hello"} {
		if _, err := mergeKeys(file, []string{bad}); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
