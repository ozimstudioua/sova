package auth

import (
	"encoding/base32"
	"testing"
	"time"
)

// RFC 6238 appendix B, SHA-1 vectors (8 digits there; we compare the last 6).
func TestTOTPVectors(t *testing.T) {
	secret := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString([]byte("12345678901234567890"))
	cases := map[int64]string{59: "287082", 1111111109: "081804", 1111111111: "050471", 1234567890: "005924", 2000000000: "279037"}
	for ts, want := range cases {
		step, ok := VerifyTOTP(secret, want, time.Unix(ts, 0), 0)
		if !ok {
			t.Fatalf("ts=%d: code %s rejected", ts, want)
		}
		if _, ok := VerifyTOTP(secret, want, time.Unix(ts, 0), step); ok {
			t.Fatalf("ts=%d: code reused", ts)
		}
	}
	if _, ok := VerifyTOTP(secret, "000000", time.Unix(59, 0), 0); ok {
		t.Fatal("wrong code accepted")
	}
}

func TestPassword(t *testing.T) {
	h, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !CheckPassword(h, "correct horse battery") || CheckPassword(h, "wrong") || CheckPasswordOrDummy("", "x") {
		t.Fatal("password check broken")
	}
}

func TestLimiter(t *testing.T) {
	l := NewLimiter(3, time.Minute)
	for i := 0; i < 3; i++ {
		l.Fail("k")
	}
	if b, _ := l.Blocked("k"); !b {
		t.Fatal("not blocked")
	}
	l.Reset("k")
	if b, _ := l.Blocked("k"); b {
		t.Fatal("still blocked")
	}
}
