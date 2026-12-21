package panel

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestUnifiedDiff(t *testing.T) {
	var before strings.Builder
	for i := 1; i <= 40; i++ {
		before.WriteString("line " + string(rune('a'+i%26)) + "\n")
	}
	b := before.String()
	after := strings.Replace(b, "line c\n", "line C\nnew\n", 1)
	after = strings.Replace(after, "line x\n", "", 1)
	after += "tail"
	cases := []struct {
		name, before, after string
		created             bool
	}{
		{"edit.php", b, after, false},
		{"new/robots.txt", "", "User-agent: *\nDisallow: /cabinet/\n", true},
		{"head.html", "<head>\n<title>x</title>\n</head>\n", "<head>\n<title>x</title>\n<meta name=\"robots\" content=\"noindex\">\n</head>\n", false},
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git missing")
	}
	dir := t.TempDir()
	var patch strings.Builder
	for _, c := range cases {
		if !c.created {
			os.MkdirAll(filepath.Dir(filepath.Join(dir, c.name)), 0755)
			os.WriteFile(filepath.Join(dir, c.name), []byte(c.before), 0644)
		}
		patch.WriteString(unifiedDiff(c.name, c.before, c.after, c.created))
	}
	os.WriteFile(filepath.Join(dir, "fix.diff"), []byte(patch.String()), 0644)
	cmd := exec.Command("git", "apply", "--unsafe-paths", "--directory=.", "fix.diff")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s\n%s", out, patch.String())
	}
	for _, c := range cases {
		got, _ := os.ReadFile(filepath.Join(dir, c.name))
		if string(got) != c.after {
			t.Fatalf("%s: %q", c.name, got)
		}
	}
	if unifiedDiff("same", "x\n", "x\n", false) != "" {
		t.Fatal("no change, no diff")
	}
}
