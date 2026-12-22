package agent

import "testing"

func TestLintMessage(t *testing.T) {
	for in, want := range map[string]string{
		"\nParse error: Unclosed '(' in Standard input code on line 2\nErrors parsing Standard input code\n": "Parse error: Unclosed '(' on line 2",
		"": "PHP syntax error",
	} {
		if got := lintMessage(in); got != want {
			t.Errorf("%q", got)
		}
	}
}
