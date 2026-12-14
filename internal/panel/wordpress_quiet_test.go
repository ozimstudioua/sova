package panel

import (
	"slices"
	"testing"

	"sova/internal/agent"
)

func TestWPChanges(t *testing.T) {
	for kind, want := range map[string][]string{
		"core": nil, "plugin": {"www/a.ua/wp-content/plugins/x"}, "themes": {"www/a.ua/wp-content/themes"},
		"all": {"www/a.ua/wp-content/plugins", "www/a.ua/wp-content/themes"},
	} {
		if got := wpChanges(agent.WPParams{Dir: "a.ua", Change: agent.WPChange{Kind: kind, Name: "x"}}); !slices.Equal(got, want) {
			t.Error(kind, got)
		}
	}
}
