package panel

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"sova/internal/agent"
)

func TestManagedAppsTLSHandshake(t *testing.T) {
	s := testServer(t,
		`INSERT INTO sysusers (id, name) VALUES (1, 'owner')`,
		`INSERT INTO sites (id, domain, sysuser_id, doc_root, mode) VALUES (1, 'panel.example.com', 1, 'panel.example.com', 'panel')`,
		`INSERT INTO certificates (site_id, kind, not_after) VALUES (1, 'letsencrypt', unixepoch() + 3600)`,
	)
	s.wakeTLS = make(chan struct{}, 1)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{"panel.example.com"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	public, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(t.TempDir(), "agent.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	s.agent = &agent.Client{Socket: socket}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			var req agent.Request
			var result []byte
			if err = json.NewDecoder(conn).Decode(&req); err == nil {
				switch req.Action {
				case "ssl.panel_cert":
					result = certPEM
				case "ssl.panel_sign":
					var sign agent.PanelTLSSignRequest
					err = json.Unmarshal(req.Params, &sign)
					if err == nil && sign.Domain == "panel.example.com" && sign.PublicKey == sha256.Sum256(public) &&
						sign.Hash == crypto.SHA256 && !sign.PSS {
						result, err = key.Sign(rand.Reader, sign.Digest, sign.Hash)
					}
				}
			}
			data, _ := json.Marshal(result)
			_ = json.NewEncoder(conn).Encode(agent.Response{OK: err == nil && len(result) > 0, Data: data})
			conn.Close()
		}
	}()

	selectCert := s.managedAppsCertificates(t.Context())
	for deadline := time.Now().Add(3 * time.Second); ; {
		cert, err := selectCert(&tls.ClientHelloInfo{ServerName: "panel.example.com"})
		if err != nil {
			t.Fatal(err)
		}
		if cert != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("managed apps TLS certificate was not loaded")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if cert, err := selectCert(&tls.ClientHelloInfo{ServerName: "other.example.com"}); cert != nil || err != nil {
		t.Fatalf("unexpected certificate for another hostname: %v, %v", cert, err)
	}

	web := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	web.TLS = &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: selectCert}
	web.StartTLS()
	defer web.Close()
	trust := x509.NewCertPool()
	trust.AppendCertsFromPEM(certPEM)
	client := &http.Client{
		Timeout: 3 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12, ServerName: "panel.example.com", RootCAs: trust,
		}},
	}
	response, err := client.Get(web.URL + "/webmail/")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("apps port returned HTTP %d", response.StatusCode)
	}
	s.must(t, "DELETE FROM certificates WHERE site_id = 1")
	s.refreshAppsCertificates()
	for deadline := time.Now().Add(3 * time.Second); ; {
		cert, err := selectCert(&tls.ClientHelloInfo{ServerName: "panel.example.com"})
		if err != nil {
			t.Fatal(err)
		}
		if cert == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("removed panel certificate still served on the apps port")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// With every slot taken a handshake is refused at once, not queued at the agent.
func TestAppsSignBusy(t *testing.T) {
	for range cap(appsSignSlots) {
		appsSignSlots <- struct{}{}
	}
	defer func() {
		for range cap(appsSignSlots) {
			<-appsSignSlots
		}
	}()
	if _, err := (managedAppsSigner{}).Sign(nil, make([]byte, 32), crypto.SHA256); !errors.Is(err, errAppsSignBusy) {
		t.Fatal(err)
	}
}
