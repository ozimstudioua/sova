package panel

import (
	"strings"
	"testing"

	"sova/internal/agent"
)

func TestStoreAddressKeepsNoSecrets(t *testing.T) {
	a := storeAddress(agent.BackupTarget{Type: "s3", Bucket: "b1", Prefix: "x", AccessKey: "AK", SecretKey: "SK", Password: "pw", Key: "PEM"})
	for _, secret := range []string{"AK", "SK", "pw", "PEM"} {
		if strings.Contains(a, `"`+secret+`"`) {
			t.Errorf("secret %q stored in %s", secret, a)
		}
	}
	if !strings.Contains(a, `"bucket":"b1"`) {
		t.Errorf("bucket missing: %s", a)
	}
}
