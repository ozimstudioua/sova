package panel

import "testing"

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
