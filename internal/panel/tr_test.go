package panel

import (
	"strings"
	"testing"
)

func TestIssueTextsHaveNoExtra(t *testing.T) {
	for lang, m := range msgs {
		for key := range m {
			if !strings.HasPrefix(key, "issue.") && !strings.HasPrefix(key, "fine.") {
				continue
			}
			if got := tr(lang, key, "/", "90"); strings.Contains(got, "%!") {
				t.Errorf("%s %s: %q", lang, key, got)
			}
		}
	}
}
