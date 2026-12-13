package panel

import (
	"context"
	"database/sql"
	"net/http/httptest"
	"sova/internal/buildinfo"
	"testing"
)

func TestMailReadFailureStopsApply(t *testing.T) {
	s := testServer(t, "INSERT INTO mail_domains (id,name) VALUES (1,'example.org')", "INSERT INTO mail_boxes(domain_id,local,password_hash) VALUES (1,'test','x')")
	if err := s.setSetting("mail", MailSettings{Hostname: "mx.example.org", MaxSizeMB: 25}); err != nil {
		t.Fatal(err)
	}
	a, e := s.mailSpec()
	if e != nil || len(a.Domains) != 1 || len(a.Domains[0].Boxes) != 1 {
		t.Fatal(e)
	}
	s.must(t, "ALTER TABLE mail_boxes RENAME COLUMN password_hash TO unreadable")
	if b, e := s.mailSpec(); e == nil || b != nil {
		t.Fatal("partial configuration", b, e)
	}
}
func TestApplyQueueRollback(t *testing.T) {
	s := testServer(t, "INSERT INTO users(id,login,role,password_hash) VALUES (1,'root','admin','x')", "INSERT INTO mail_domains(id,name) VALUES (1,'example.org')", "INSERT INTO mail_boxes(id,domain_id,local,password_hash) VALUES(1,1,'test','x')", "INSERT INTO dns_zones(id,name,status) VALUES (1,'example.org','active')", "CREATE TRIGGER noqueue BEFORE INSERT ON tasks BEGIN SELECT RAISE(ABORT,'write failed'); END")
	change := func(tx *sql.Tx) error { _, err := tx.Exec("UPDATE dns_zones SET serial=2 WHERE id=1"); return err }
	if err := s.changeZone(1, payAdmin, "example.org", change); err == nil {
		t.Fatal("expected queue failure")
	}
	if c, _ := as(s.handleMailBoxDelete, payAdmin, "DELETE", "", "bid", "1"); c != 500 {
		t.Fatal(c)
	}
	if s.num(t, "SELECT COUNT(*) FROM mail_boxes") != 1 || s.num(t, "SELECT COUNT(*) FROM dns_zones WHERE status='active' AND serial=0") != 1 {
		t.Fatal("partial change")
	}
	s.must(t, "DROP TRIGGER noqueue")
	for range 2 {
		if err := s.changeZone(1, payAdmin, "example.org", change); err != nil {
			t.Fatal(err)
		}
	}
	if c, _ := as(s.handleMailBoxDelete, payAdmin, "DELETE", "", "bid", "1"); c != 200 {
		t.Fatal(c)
	}
	if s.num(t, "SELECT count(*) FROM tasks") != 2 || s.num(t, "SELECT count(*) FROM mail_boxes") != 0 {
		t.Fatal("unexpected state")
	}
}
func TestRecoverTasksRetry(t *testing.T) {
	s := testServer(t, "INSERT INTO tasks(kind,status) VALUES('site.apply','running')", "CREATE TRIGGER transient BEFORE UPDATE ON tasks BEGIN SELECT RAISE(ABORT,'write failed'); END")
	if s.recoverTasks() == nil {
		t.Fatal("ignored write failure")
	}
	s.must(t, "DROP TRIGGER transient")
	if err := s.recoverTasks(); err != nil || s.num(t, "SELECT count(*) FROM tasks WHERE status='queued'") != 1 {
		t.Fatal(err)
	}
}
func TestLatePaymentRound(t *testing.T) {
	for _, mode := range []string{"pending", "write failure", "declined"} {
		t.Run(mode, func(t *testing.T) {
			s, f := payServer(t)
			x := newBill(t, s)
			if c, _ := as(s.handleInvoicePay, payUser, "POST", `{"provider":"mono"}`, "id", itoa(x.ID)); c != 200 {
				t.Fatal(c)
			}
			s.must(t, "UPDATE online_payments SET created_at=created_at-4*86400,checked_at=0")
			f.status = "processing"
			if mode == "write failure" {
				f.status = "success"
				s.must(t, "CREATE TRIGGER transient BEFORE UPDATE OF status ON online_payments WHEN NEW.status='paid' BEGIN SELECT RAISE(ABORT,'write failed'); END")
			}
			if mode == "declined" {
				f.status = "failure"
			}
			s.onlineRound(context.Background())
			got := s.onlinePayments("")[0].Status
			if mode == "declined" {
				if got != "failed" {
					t.Fatal(got)
				}
				return
			}
			if got != "created" {
				t.Fatal(got)
			}
			s.must(t, "DROP TRIGGER IF EXISTS transient")
			s.must(t, "UPDATE online_payments SET checked_at=0")
			f.status = "success"
			s.onlineRound(context.Background())
			s.onlineRound(context.Background())
			if invoiceStatus(t, s, x.ID) != "paid" || s.num(t, "SELECT count(*) FROM payments") != 1 {
				t.Fatal("payment did not settle exactly once")
			}
		})
	}
}
func TestInstallerReadiness(t *testing.T) {
	s := testServer(t)
	s.cfg.Listen = ":8888"
	agent := withAgent(t, s)
	h := s.routes()
	for _, tc := range []struct {
		reply string
		want  int
	}{{"busy", 503}, {"pong", 200}} {
		agent.mu.Lock()
		agent.data = map[string]any{"ping": tc.reply}
		agent.mu.Unlock()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/api/ready", nil))
		if w.Code != tc.want || tc.want == 200 && w.Body.String() != buildinfo.Version {
			t.Fatal(w.Code, w.Body.String())
		}
	}
}
