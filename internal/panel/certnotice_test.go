package panel

import "testing"

func TestCertFailureRecipients(t *testing.T) {
	s := testServer(t)
	for _, q := range []string{
		"INSERT INTO users(id,login,role,password_hash) VALUES (1,'root','admin','x'),(2,'olena','user','x')",
		"INSERT INTO sysusers(id,name,panel_user_id) VALUES (1,'olena',2)",
		"INSERT INTO sites(id,sysuser_id,domain,mode,doc_root) VALUES (1,1,'a.example','static','a.example')",
		"INSERT INTO certificates(site_id,kind,challenge,names,status,error,updated_at) VALUES (1,'letsencrypt','http','[]','error','no',100)",
		"INSERT INTO tasks(kind,site_id,user_id) VALUES ('ssl.issue',1,2)",
	} {
		s.must(t, q)
	}
	got := func() map[int64]bool { return s.recipients(s.certFailures(0, 200)[0]) }
	if r := got(); len(r) != 1 || !r[2] {
		t.Fatal("own request", r)
	}
	s.must(t, "INSERT INTO tasks(kind,site_id) VALUES ('ssl.renew',1)")
	if r := got(); !r[1] || !r[2] {
		t.Fatal("renewal", r)
	}
}
