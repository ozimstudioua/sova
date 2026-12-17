package auth

import (
	"strings"
	"testing"
)

func TestCheckPasswordRejectsHugeParams(t *testing.T) {
	h, _ := HashPassword("secret-password")
	if !CheckPassword(h, "secret-password") {
		t.Fatal("good password refused")
	}
	if CheckPassword(strings.Replace(h, "v=19", "v=16", 1), "secret-password") {
		t.Fatal("unsupported Argon2 version accepted")
	}
	bad := strings.Replace(h, "m=65536", "m=4000000000", 1)
	if CheckPassword(bad, "secret-password") {
		t.Fatal("a hash with absurd memory was used")
	}
}

func TestRandomPasswordAlphabet(t *testing.T) {
	const alphabet = "abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	seen := map[rune]int{}
	for i := 0; i < 2000; i++ {
		for _, c := range RandomPassword(28) {
			if !strings.ContainsRune(alphabet, c) {
				t.Fatalf("unexpected %q", c)
			}
			seen[c]++
		}
	}
	// 56000 draws: the last characters must not be starved (they were at
	// about three quarters of the others with byte % 56).
	lo, hi := 1<<30, 0
	for _, n := range seen {
		lo, hi = min(lo, n), max(hi, n)
	}
	if len(seen) != len(alphabet) || float64(lo)/float64(hi) < 0.8 {
		t.Fatalf("uneven: %d characters, min %d max %d", len(seen), lo, hi)
	}
}
