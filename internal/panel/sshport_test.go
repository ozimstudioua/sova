package panel

import "testing"

func TestSSHRules(t *testing.T) {
	rules := []FWRule{
		{ID: 1, Action: "allow", Proto: "tcp", Ports: "22", Comment: "SSH", Enabled: true},
		{ID: 2, Action: "allow", Proto: "tcp", Ports: "22", Source: "203.0.113.5", Enabled: true}, // one address: left alone
		{ID: 3, Action: "allow", Proto: "tcp", Ports: "80,443", Enabled: true},
	}
	out, changed, added := sshRules(rules, []int{22}, []int{22, 2222})
	if added || len(changed) != 1 || out[0].Ports != "22,2222" || out[1].Ports != "22" {
		t.Fatalf("open: %+v %v %v", out, changed, added)
	}
	out, changed, _ = sshRules(out, []int{22, 2222}, []int{2222})
	if len(changed) != 1 || out[0].Ports != "2222" {
		t.Fatalf("keep: %+v", out)
	}
	out, _, added = sshRules([]FWRule{{Action: "allow", Proto: "tcp", Ports: "80,443"}}, []int{22}, []int{22, 2200})
	if !added || out[0].Ports != "22,2200" || out[0].Comment != "SSH" {
		t.Fatalf("no SSH rule: %+v", out)
	}
}
