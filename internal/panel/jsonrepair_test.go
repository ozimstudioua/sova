package panel

import "testing"

func TestSalvageJSON(t *testing.T) {
	var p doctorPlan
	text := `{"summary":"ok","actions":[{"title":"A","level":"high"},{"title":"B \"}]\" quoted","level":"low"},{"title":"C","evidence":"Повне чит`
	cut, ok := salvageJSON(text, &p)
	if !ok || !cut || p.Summary != "ok" || len(p.Actions) != 2 || p.Actions[1].Title != `B "}]" quoted` {
		t.Fatalf("%v %v %+v", cut, ok, p)
	}
	cut, ok = salvageJSON(`{"summary":"x","actions":[]}`, &p)
	if !ok || cut {
		t.Fatal("whole answer")
	}
	if _, ok = salvageJSON(`not json`, &p); ok {
		t.Fatal("text accepted")
	}
}
