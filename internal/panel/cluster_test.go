package panel

import (
	"crypto/sha256"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sova/internal/auth"
	"sova/internal/metrics"
)

func clusterCall(t *testing.T, h http.Handler, key, path, body string, code int) string {
	t.Helper()
	method := "GET"
	if body != "" {
		method = "POST"
	}
	req := httptest.NewRequest(method, "https://panel.test/api/"+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+key)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != code {
		t.Fatalf("%s got %d want %d: %s", path, w.Code, code, w.Body.String())
	}
	return w.Body.String()
}

func clusterNode(t *testing.T, s *Server) http.Handler {
	t.Helper()
	s.tokenLimit = auth.NewLimiter(20, time.Minute)
	s.exportLimit = auth.NewLimiter(20, time.Minute)
	s.metrics = &metrics.Collector{}
	s.must(t, `INSERT INTO api_tokens(id,user_id,name,token_hash,prefix,cluster) VALUES(1,1,'cluster','`+auth.HashToken("sova_cluster.test")+`','test',1),(2,1,'api','`+auth.HashToken("sova_api")+`','api',0)`)
	return s.routes()
}

func TestClusterScopeAndInventory(t *testing.T) {
	s, _ := twoClients(t)
	h := clusterNode(t, s)
	const key = "sova_cluster.test"
	clusterCall(t, h, "sova_api", "cluster/status", "", 403)
	clusterCall(t, h, "sova_api", "cluster/update", "{}", 403)
	clusterCall(t, h, key, "system", "", 403)
	clusterCall(t, h, key, "tokens", "{}", 403)
	clusterCall(t, h, key, "update", "{}", 403)
	clusterCall(t, h, key, "cluster/clients", `{"login":"owner","role":"admin"}`, 403)
	admin := signedIn(t, s, h, 1)
	admin.want(403, "GET", "/cluster/status", "")
	for _, v := range []string{"status", "sites", "backups", "billing"} {
		data := clusterCall(t, h, key, "cluster/"+v, "", 200)
		if strings.Contains(data, "hunter22") || strings.Contains(data, "adminpassword") || strings.Contains(data, key) {
			t.Fatal("secret returned", v)
		}
		if v == "status" && (!strings.Contains(data, `"sites":2`) || !strings.Contains(data, `"mail":2`)) {
			t.Fatal(data)
		}
	}
	s.must(t, `INSERT INTO tasks(kind,status) VALUES('backup.run','running')`)
	clusterCall(t, h, key, "cluster/update", "{}", 409)
	clusterCall(t, h, key, "cluster/backups/1", "{}", 202)
	s.must(t, "DELETE FROM api_tokens WHERE id=1")
	clusterCall(t, h, key, "cluster/status", "", 401)
}

func TestClusterPairAndTransfer(t *testing.T) {
	src, _ := twoClients(t)
	src.must(t, "UPDATE sites SET status='active'")
	src.must(t, "UPDATE databases SET site_id=user_id-6")
	source := clusterNode(t, src)
	server := httptest.NewTLSServer(source)
	defer server.Close()
	cert := server.Certificate().Raw
	fp := fmt.Sprintf("%x", sha256.Sum256(cert))
	src.cfg.TLSCert = filepath.Join(t.TempDir(), "cert.pem")
	if err := os.WriteFile(src.cfg.TLSCert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert}), 0600); err != nil {
		t.Fatal(err)
	}
	admin := signedIn(t, src, source, 1)
	tok := admin.want(201, "POST", "/tokens", `{"name":"control","cluster":true}`)["token"].(string)
	token, ok := strings.CutSuffix(tok, "."+fp)
	if !ok || !strings.HasPrefix(tok, "sova_cluster.") {
		t.Fatal("bad pairing key")
	}
	grant := clusterCall(t, source, token, "cluster/export", `{"domain":"anna.com"}`, 201)
	var out struct {
		Key string `json:"key"`
	}
	if json.Unmarshal([]byte(grant), &out) != nil || !strings.HasPrefix(out.Key, "sc.") {
		t.Fatal("missing export key")
	}
	for _, path := range []string{"site?domain=bohdan.com", "db?engine=mysql&name=bohdan_db", "mail?domain=anna.com"} {
		clusterCall(t, source, out.Key, "migrate/source/"+path, "", 403)
	}
	raw := clusterCall(t, source, out.Key, "migrate/source/manifest", "", 200)
	if strings.Contains(raw, "bohdan") || strings.Contains(raw, "mail_boxes") || !strings.Contains(raw, "anna_db") {
		t.Fatal("wrong migration scope", raw)
	}
	dst := testServer(t, `INSERT INTO users(id,login,password_hash,role) VALUES(1,'root','x','admin')`)
	target := clusterNode(t, dst)
	body := fmt.Sprintf(`{"domain":"anna.com","source":%q,"pin":%q,"key":%q}`, server.URL, fp, out.Key)
	clusterCall(t, target, "sova_cluster.test", "cluster/import", body, 202)
	clusterCall(t, target, "sova_cluster.test", "cluster/import", body, 409)
	m, err := dst.migration(1)
	if err != nil || len(m.Items) != 3 || m.Items[0].Key != "anna.com" {
		t.Fatalf("unexpected items %+v %v", m, err)
	}
	history := clusterCall(t, target, "sova_cluster.test", "cluster/sites", "", 200)
	if !strings.Contains(history, "anna.com") || strings.Contains(history, out.Key) {
		t.Fatal(history)
	}
	src.must(t, "DELETE FROM api_tokens")
	clusterCall(t, source, out.Key, "migrate/source/manifest", "", 401)
}

func TestClusterClientAndInvoice(t *testing.T) {
	s, _ := twoClients(t)
	h := clusterNode(t, s)
	const key = "sova_cluster.test"
	clusterCall(t, h, key, "cluster/plans", `{"name":"Partner","reseller":true}`, 403)
	clusterCall(t, h, key, "cluster/plans", `{"name":"Start","sites":5,"price":1000,"ssh":"sftp"}`, 200)
	clusterCall(t, h, key, "cluster/plans/1", `{"name":"Start","sites":6,"price":1200,"ssh":"sftp"}`, 200)
	clusterCall(t, h, key, "cluster/clients", `{"login":"clusterclient","password":"Th1s-is-Just-a-Test!","role":"user","plan_id":1,"email":"client@example.org"}`, 201)
	s.want(t, 1, "SELECT count(*) FROM users WHERE login='clusterclient' AND plan_id=1 AND role='user'")
	if err := s.setSetting(billingKey, BillingSettings{Enabled: true, Currency: "EUR"}); err != nil {
		t.Fatal(err)
	}
	id := s.num(t, "SELECT id FROM users WHERE login='clusterclient'")
	raw := clusterCall(t, h, key, fmt.Sprintf("cluster/invoice/%d", id), `{"months":3}`, 200)
	var x Invoice
	if json.Unmarshal([]byte(raw), &x) != nil || x.Amount != 3600 || x.ID <= 0 || x.Currency != "€" {
		t.Fatal(raw)
	}
	paid := fmt.Sprintf("cluster/paid/%d", x.ID)
	clusterCall(t, h, key, paid, "{}", 200)
	clusterCall(t, h, key, paid, "{}", 409)
	s.want(t, 1, "SELECT count(*) FROM invoices WHERE user_id=? AND status='paid'", id)
}
