package panel

import (
	"encoding/base64"
	"encoding/json"
	"testing"
)

func TestParseMigrateKey(t *testing.T) {
	mk := func(v any) string {
		b, _ := json.Marshal(v)
		return migrateKeyPrefix + base64.RawURLEncoding.EncodeToString(b)
	}
	fp := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	good := mk(migrateKey{URL: "https://203.0.113.7:8888", Token: "tok", Fingerprint: fp})
	if k, err := parseMigrateKey("  " + good + "\n"); err != nil || k.Token != "tok" {
		t.Fatalf("good key: %v", err)
	}
	for _, bad := range []string{
		"", "sova1.", "abc", good[6:],
		mk(migrateKey{URL: "http://203.0.113.7:8888", Token: "t", Fingerprint: fp}),     // not https
		mk(migrateKey{URL: "https://203.0.113.7:8888/x", Token: "t", Fingerprint: fp}),  // path
		mk(migrateKey{URL: "https://203.0.113.7:8888", Token: "", Fingerprint: fp}),     // no token
		mk(migrateKey{URL: "https://203.0.113.7:8888", Token: "t", Fingerprint: "abc"}), // short pin
	} {
		if _, err := parseMigrateKey(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
