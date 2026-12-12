package agent

import (
	"strings"
	"testing"
)

func TestRelaySettings(t *testing.T) {
	spec := &MailSpec{Hostname: "mail.example.com", MaxSizeMB: 25}
	get := func() map[string]string {
		m := map[string]string{}
		for _, kv := range postconfSettings(spec, "c", "k") {
			k, v, _ := strings.Cut(kv, "=")
			if _, dup := m[k]; dup {
				t.Errorf("%s set twice", k)
			}
			m[k] = v
		}
		return m
	}
	m := get()
	if m["relayhost"] != "" || m["smtp_tls_security_level"] != "may" || m["smtp_sasl_auth_enable"] != "no" {
		t.Errorf("direct: %v", m)
	}
	spec.Relay = &MailRelay{Host: "smtp.example.net", Port: 465, User: "u", Password: "p"}
	m = get()
	if m["relayhost"] != "[smtp.example.net]:465" || m["smtp_tls_security_level"] != "encrypt" || m["smtp_tls_wrappermode"] != "yes" || m["smtp_sasl_auth_enable"] != "yes" {
		t.Errorf("relay: %v", m)
	}
	for _, r := range []MailRelay{{Host: "a b", Port: 25}, {Host: "x.com", Port: 0}, {Host: "x.com", Port: 587, User: "u"}, {Host: "x.com", Port: 587, User: "u", Password: "a\nb"}} {
		if r.Validate() == nil {
			t.Errorf("accepted %+v", r)
		}
	}
}
