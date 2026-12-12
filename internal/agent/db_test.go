package agent

import "testing"

func TestDBNames(t *testing.T) {
	for _, n := range []string{"wp", "shop_db", "a1"} {
		if !ValidDBName(n) || !ValidDBUser(n) {
			t.Errorf("%q should be valid", n)
		}
	}
	for _, n := range []string{"", "1db", "Shop", "a-b", "a b", "mysql", "postgres", "root", "x`y", "x'y", "a\"b", "phpmyadmin"} {
		if ValidDBName(n) && ValidDBUser(n) {
			t.Errorf("%q should be rejected", n)
		}
	}
	if ValidDBUser("a23456789012345678901234567890123") {
		t.Error("user names longer than 32 must be rejected")
	}
	if ValidDBPassword("short") || ValidDBPassword("with space 123") || !ValidDBPassword(`Abc'"\;--12`) {
		t.Error("password rules")
	}
	if got := myLit(`a'b\c`); got != `'a\'b\\c'` {
		t.Errorf("myLit: %s", got)
	}
	if got := pgLit(`a'b`); got != `'a''b'` {
		t.Errorf("pgLit: %s", got)
	}
}
