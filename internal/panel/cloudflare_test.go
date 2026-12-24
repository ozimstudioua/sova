package panel

import (
	"testing"

	"sova/internal/agent"
)

func TestCloudflareSnapshot(t *testing.T) {
	s, _ := twoClients(t)
	s.must(t, "INSERT INTO dns_zones(id,name,user_id,status) VALUES(42,'anna.com',7,'active')")
	s.must(t, `INSERT INTO dns_records(zone_id,name,type,value,acme) VALUES
 (42,'@','A','192.0.2.1',0),(42,'@','NS','ns.example.org',0),(42,'_acme-challenge','TXT','secret',1)`)
	get := func() cfSnapshot {
		p, err := s.cfSnapshot(t.Context(), cfBinding{Name: "anna.com"})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := get()
	if p.Identity == "" || len(p.Records) != 1 || p.Records[0].Type != "A" {
		t.Fatalf("unexpected snapshot %+v", p)
	}
	s.must(t, "UPDATE dns_zones SET user_id=8 WHERE id=42")
	if get().Identity == p.Identity {
		t.Fatal("binding survived a change of owner")
	}
	s.must(t, "UPDATE dns_zones SET status='pending' WHERE id=42")
	if get().Identity != "" {
		t.Fatal("unapplied changes published")
	}
}

func TestCloudflareMailRequest(t *testing.T) {
	s, _ := twoClients(t)
	s.setSetting("mail", MailSettings{Hostname: "mx.anna.com"})
	s.setSetting("dns", DNSSettings{IP4: "192.0.2.1"})
	d := &MailDomain{Name: "anna.com", DKIM: "v=DKIM1; k=rsa; p=abc"}
	in := s.cfMailRequest(&User{ID: 7, Role: "user", CreatedAt: 100}, d, nil)
	if in.User != 7 || in.Since != 100 || in.Name != "anna.com" {
		t.Fatalf("owner: %+v", in)
	}
	got := map[string]string{}
	for _, r := range in.Records {
		got[r.Type+" "+r.Name] += r.Content
	}
	if got["MX anna.com"] != "mx.anna.com." || got["A mx.anna.com"] != "192.0.2.1" || got["TXT _dmarc.anna.com"] == "" || got["TXT "+agent.DKIMSelector+"._domainkey.anna.com"] != d.DKIM {
		t.Fatalf("records: %v", got)
	}
	if in := s.cfMailRequest(&User{ID: 1, Role: "admin", CreatedAt: 100}, d, nil); in.User != 0 || in.Since != 0 {
		t.Fatal("administrators share one workspace")
	}
}
