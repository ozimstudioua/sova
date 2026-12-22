package panel

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"sova/internal/agent"
)

func (s *Server) must(t *testing.T, q string, args ...any) {
	t.Helper()
	if _, err := s.db.Exec(q, args...); err != nil {
		t.Fatal(q, err)
	}
}

func (s *Server) num(t *testing.T, q string, args ...any) (n int) {
	t.Helper()
	if err := s.db.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(q, err)
	}
	return n
}

func (f *fakeAgent) set(action, fail string, on func(string, []byte)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail[action], f.on = fail, on
}

// ---- a task acts on what it was made for, not on what got its id ----

func TestQueuedDeleteKeepsItsCopy(t *testing.T) {
	s, f := twoClients(t)
	s.must(t, `INSERT INTO backups (id, run, storage_id, status, user_id) VALUES (50, 'annas', 1, 'done', 7)`)
	if code, v := s.as(tAnna, "DELETE", "/backups/50", ""); code != 202 {
		t.Fatal(code, v)
	}
	s.must(t, `DELETE FROM backups WHERE id = 50`)
	s.must(t, `INSERT INTO backups (id, run, storage_id, status, user_id) VALUES (50, 'bohdans', 1, 'done', 8)`)
	s.runTasks(t, "cbackup")
	if len(f.all("backup.delete")) != 0 || s.num(t, `SELECT COUNT(*) FROM backups WHERE run = 'bohdans' AND status = 'done'`) != 1 {
		t.Fatal("another client's copy was removed", f.all("backup.delete"))
	}

	// The client is gone and the copy is the administrators' now.
	s.must(t, `INSERT INTO backups (id, run, storage_id, status, user_id) VALUES (51, 'annas2', 1, 'done', 7)`)
	if code, _ := s.as(tAnna, "DELETE", "/backups/51", ""); code != 202 {
		t.Fatal(code)
	}
	s.must(t, `DELETE FROM users WHERE id = 7`)
	s.must(t, `INSERT INTO users (id, login, role, password_hash) VALUES (7, 'vira', 'user', 'x')`)
	s.runTasks(t, "cbackup")
	if len(f.all("backup.delete")) != 0 {
		t.Fatal("removed for a client who is gone")
	}

	// A task from before tasks were bound does nothing.
	if _, err := s.enqueue("backup.delete", nil, tAdmin, "annas2", map[string]int64{"backup_id": 51}); err != nil {
		t.Fatal(err)
	}
	s.runTasks(t, "backup")
	if len(f.all("backup.delete")) != 0 {
		t.Fatal("an unbound task was believed")
	}
	// And a good one works.
	if code, _ := s.as(tAdmin, "DELETE", "/backups/51", ""); code != 202 {
		t.Fatal(code)
	}
	s.runTasks(t, "backup")
	if len(f.all("backup.delete")) != 1 || s.num(t, `SELECT COUNT(*) FROM backups WHERE id = 51`) != 0 {
		t.Fatal("not removed")
	}
}

const localPlan = `{"name":"mine","storage_id":1,"frequency":"manual","hour":3,"keep":3,"sites":"all","databases":"none","mail":"none","enabled":true}`

func TestQueuedRunKeepsItsPlan(t *testing.T) {
	s, f := twoClients(t)
	_, v := s.as(tAnna, "POST", "/backups/plans", localPlan)
	id := int64(v["id"].(float64))
	if code, v := s.as(tAnna, "POST", "/backups/plans/"+itoa(id)+"/run", ""); code != 202 {
		t.Fatal(code, v)
	}
	s.must(t, `DELETE FROM backup_plans WHERE id = ?`, id)
	s.must(t, `INSERT INTO backup_plans (id, name, storage_id, user_id) VALUES (?, 'mine', 1, 8)`, id)
	s.runTasks(t, "cbackup")
	if len(f.all("backup.site")) != 0 || s.num(t, `SELECT COUNT(*) FROM backups`) != 0 {
		t.Fatal("another client's plan was run")
	}
}

// The plan goes away during its run and its id to another client's: their
// copies are not pruned by it.
func TestPruneAfterPlanIsGone(t *testing.T) {
	s, f := twoClients(t)
	_, v := s.as(tAnna, "POST", "/backups/plans", strings.Replace(localPlan, `"keep":3`, `"keep":1`, 1))
	id := int64(v["id"].(float64))
	var once sync.Once
	f.set("", "", func(action string, _ []byte) {
		if action != "backup.site" {
			return
		}
		once.Do(func() {
			s.must(t, `DELETE FROM backup_plans WHERE id = ?`, id)
			s.must(t, `INSERT INTO backup_plans (id, name, storage_id, user_id, keep) VALUES (?, 'b', 1, 8, 3)`, id)
			s.must(t, `INSERT INTO backups (run, plan_id, storage_id, status, user_id) VALUES ('b1', ?, 1, 'done', 8), ('b2', ?, 1, 'done', 8), ('b3', ?, 1, 'done', 8)`, id, id, id)
		})
	})
	s.as(tAnna, "POST", "/backups/plans/"+itoa(id)+"/run", "")
	s.runTasks(t, "cbackup")
	if s.num(t, `SELECT COUNT(*) FROM backups WHERE user_id = 8`) != 3 {
		t.Fatal("another client's copies were pruned")
	}
}

// ---- a copy that is not whole says so ----

func TestUnreadListIsNotDone(t *testing.T) {
	s, f := twoClients(t)
	s.must(t, `UPDATE backup_plans SET storage_id = 1, keep = 1, password = ''`)
	s.must(t, `INSERT INTO backups (run, plan_id, storage_id, status) VALUES ('good', 1, 1, 'done')`)
	s.must(t, `ALTER TABLE mail_domains RENAME TO mail_domains_away`)
	s.as(tAdmin, "POST", "/backups/plans/1/run", "")
	s.runTasks(t, "backup")
	if s.num(t, `SELECT COUNT(*) FROM backups WHERE run <> 'good' AND status = 'partial' AND items LIKE '%could not be read%'`) != 1 {
		t.Fatal("an incomplete copy passes for a complete one")
	}
	if s.num(t, `SELECT COUNT(*) FROM backups WHERE run = 'good'`) != 1 || len(f.all("backup.delete")) != 0 {
		t.Fatal("the last complete copy was removed")
	}
}

func TestUnrecordedRunPrunesNothing(t *testing.T) {
	runRetry = time.Millisecond
	defer func() { runRetry = time.Second }()
	s, f := twoClients(t)
	s.must(t, `UPDATE backup_plans SET storage_id = 1, keep = 1, password = ''`)
	s.must(t, `INSERT INTO backups (run, plan_id, storage_id, status) VALUES ('older', 1, 1, 'done'), ('good', 1, 1, 'done')`)
	s.must(t, `CREATE TRIGGER full BEFORE UPDATE OF status ON backups WHEN NEW.status = 'done' BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
	s.as(tAdmin, "POST", "/backups/plans/1/run", "")
	s.runTasks(t, "backup")
	if s.num(t, `SELECT COUNT(*) FROM tasks WHERE status = 'failed'`) != 1 || len(f.all("backup.delete")) != 0 {
		t.Fatal("a run without a record replaced older copies")
	}
}

// ---- the limit of local copies is the client's, not the plan's ----

func TestLocalLimitAcrossPlans(t *testing.T) {
	s, _ := twoClients(t)
	run := func() {
		t.Helper()
		_, v := s.as(tAnna, "POST", "/backups/plans", localPlan)
		id := itoa(int64(v["id"].(float64)))
		if code, v := s.as(tAnna, "POST", "/backups/plans/"+id+"/run", ""); code != 202 {
			t.Fatal(code, v)
		}
		s.runTasks(t, "cbackup")
		// Run names are by the second.
		s.must(t, `UPDATE backups SET run = run || '-' || id WHERE user_id = 7 AND run NOT LIKE '%-' || id`)
		s.as(tAnna, "DELETE", "/backups/plans/"+id, "")
	}
	for i := 0; i < 5; i++ {
		run()
	}
	if n := s.num(t, `SELECT COUNT(*) FROM backups WHERE user_id = 7`); n != 3 {
		t.Fatal("copies of removed plans escape the limit:", n)
	}
	_ = s.setSetting("client_backups", ClientBackups{Own: true, See: true, Local: 1})
	run()
	if n := s.num(t, `SELECT COUNT(*) FROM backups WHERE user_id = 7`); n != 1 {
		t.Fatal("the lowered limit is not kept:", n)
	}
}

// ---- storages that change during a check over the network ----

func TestStorageChangedDuringCheck(t *testing.T) {
	s, f := twoClients(t)
	s.must(t, `INSERT INTO backup_storages (id, name, type, config, user_id) VALUES (9, 'a', 'sftp', '{"type":"sftp","host":"anna.example"}', 7)`)
	var once sync.Once
	f.set("", "", func(action string, _ []byte) {
		if action == "backup.test" {
			once.Do(func() {
				s.must(t, `DELETE FROM backup_storages WHERE id = 9`)
				s.must(t, `INSERT INTO backup_storages (id, name, type, config, user_id) VALUES (9, 'b', 'sftp', '{"type":"sftp","host":"bohdan.example"}', 8)`)
			})
		}
	})
	code, v := s.as(tAnna, "PUT", "/backups/storages/9", `{"name":"a","config":{"type":"sftp","host":"new.example","user":"u"}}`)
	if code != 409 || s.num(t, `SELECT COUNT(*) FROM backup_storages WHERE id = 9 AND config LIKE '%bohdan.example%' AND name = 'b'`) != 1 {
		t.Fatal("another client's storage was changed", code, v)
	}
}

func TestCopyInAnotherCloudAccount(t *testing.T) {
	s, f := twoClients(t)
	s.must(t, `INSERT INTO backup_storages (id, name, type, config, user_id) VALUES (9, 'd', 'dropbox', '{"type":"dropbox","account_id":"one","path":"srv"}', 7)`)
	st, _ := s.storage(9)
	s.must(t, `INSERT INTO backups (id, run, storage_id, status, user_id, target) VALUES (60, 'r', 9, 'done', 7, ?)`, storeAddress(st.Config))
	b, err := s.visibleBackup(tAnna, 60)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.backupStorage(b); err != nil {
		t.Fatal(err)
	}
	s.must(t, `UPDATE backup_storages SET config = json_set(config, '$.account_id', 'two') WHERE id = 9`)
	if _, err := s.backupStorage(b); err == nil {
		t.Fatal("looked for in another account")
	}
	if err := s.deleteBackup(context.Background(), 60, b.gen); err == nil || len(f.all("backup.delete")) != 0 {
		t.Fatal("deleted in another account")
	}
}

// ---- ways in end with the client ----

func clientWithAccess(t *testing.T) (*Server, *fakeAgent) {
	s := testServer(t,
		`INSERT INTO users (id, login, role, password_hash) VALUES (1, 'root', 'admin', 'x'), (7, 'anna', 'user', 'x'), (8, 'bohdan', 'user', 'x')`,
		`INSERT INTO hosting_plans (id, name, ssh) VALUES (1, 'Shell', 'shell')`,
		`UPDATE users SET plan_id = 1 WHERE id = 7`,
		`INSERT INTO sysusers (id, name, panel_user_id, ssh_mode, ssh_keys, ssh_pass) VALUES (1, 'anna', 7, 'shell', 'ssh-ed25519 KEY', 1)`,
		`INSERT INTO ftp_accounts (login, sysuser_id, dir, password_hash) VALUES ('anna', 1, 'www', '$6$salt$abcdefgh')`)
	s.ctx = context.Background()
	f := withAgent(t, s)
	f.data = map[string]any{"ftp.status": agent.FTPStatus{Installed: true, Active: true}}
	return s, f
}

func lastFTP(t *testing.T, f *fakeAgent) agent.FTPAccount {
	t.Helper()
	l := f.all("ftp.apply")
	if len(l) == 0 {
		t.Fatal("FTP was not applied")
	}
	var p agent.FTPSpec
	_ = json.Unmarshal([]byte(l[len(l)-1]), &p)
	return p.Accounts[0]
}

func lastAccess(t *testing.T, f *fakeAgent) agent.SSHAccessParams {
	t.Helper()
	l := f.all("ssh.access")
	if len(l) == 0 {
		t.Fatal("the agent was not asked")
	}
	var p agent.SSHAccessParams
	_ = json.Unmarshal([]byte(l[len(l)-1]), &p)
	return p
}

func TestBlockedClientHasNoWayIn(t *testing.T) {
	s, f := clientWithAccess(t)
	ctx := context.Background()
	s.must(t, `UPDATE users SET status = 'disabled' WHERE id = 7`)
	s.accessChanged(ctx)
	if p := lastAccess(t, f); p.Mode != "none" || accessOf(t, s, "anna").Mode != "none" {
		t.Fatal(p)
	}
	if lastFTP(t, f).Enabled {
		t.Fatal("FTP still works")
	}
	if code, _ := callAs(s, tAdmin, s.handleAccessUpdate, "PUT", "/owners/{owner}/access", "/owners/anna/access", `{"mode":"sftp","generate":true}`); code != 409 {
		t.Fatal("opened for a blocked client", code)
	}
	// Let in again: the same keys and password.
	s.must(t, `UPDATE users SET status = 'active' WHERE id = 7`)
	s.accessChanged(ctx)
	if p := lastAccess(t, f); p.Mode != "shell" || len(p.Keys) != 1 || !p.Unlock || !lastFTP(t, f).Enabled {
		t.Fatal(p)
	}
	if o := accessOf(t, s, "anna"); o.Mode != "shell" || o.Held != "" || !o.HasPass {
		t.Fatalf("%+v", o)
	}
}

func TestDeletedClientHasNoWayIn(t *testing.T) {
	s, f := clientWithAccess(t)
	ctx := context.Background()
	f.set("ssh.access", "usermod: cannot lock /etc/shadow", nil)
	s.must(t, `DELETE FROM users WHERE id = 7`)
	s.accessChanged(ctx)
	o := accessOf(t, s, "anna")
	if !o.Revoke || o.Error == "" || o.Mode != "shell" {
		t.Fatalf("recorded as closed while it is open: %+v", o)
	}
	if a := lastFTP(t, f); a.Enabled || a.Hash != revokedHash {
		t.Fatal(a)
	}
	// The agent is well again: the loop finishes it.
	f.set("ssh.access", "", nil)
	s.applyAccess(ctx, true)
	if o := accessOf(t, s, "anna"); o.Revoke || o.Mode != "none" || o.HasPass || o.Keys != "" || o.Error != "" {
		t.Fatalf("%+v", o)
	}
	n := len(f.all("ssh.access"))
	s.applyAccess(ctx, true)
	if len(f.all("ssh.access")) != n {
		t.Fatal("asked again for nothing")
	}
	// The FTP account does not come back with the old password.
	if code, v := callAs(s, tAdmin, s.handleFTPSave, "PUT", "/ftp/{id}", "/ftp/1", `{"owner_id":1,"dir":"www","enabled":true}`); code != 400 || v["error"] != "ftp_needs_password" {
		t.Fatal(code, v)
	}
}

func TestOwnerChangesHands(t *testing.T) {
	s, f := clientWithAccess(t)
	if code, _ := callAs(s, tAdmin, s.handleSysUserUpdate, "PUT", "/sysusers/{id}", "/sysusers/1", `{"panel_user_id":8}`); code != 200 {
		t.Fatal(code)
	}
	for i := 0; i < 100 && accessOf(t, s, "anna").Revoke; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	waitMode(t, s, "anna", "sftp")
	if p := lastAccess(t, f); len(p.Keys) != 0 || p.Unlock || p.Password != "" || p.PasswordHash != "" {
		t.Fatal(p)
	}
	if o := accessOf(t, s, "anna"); o.HasPass || o.Keys != "" || o.Revoke {
		t.Fatalf("the former client's keys stayed: %+v", o)
	}
	var first agent.SSHAccessParams
	_ = json.Unmarshal([]byte(f.all("ssh.access")[0]), &first)
	if first.Mode != "none" {
		t.Fatal("not closed first", first)
	}
}

// Less in the plan is not on record until the server has done it.
func TestLoweredPlanIsRetried(t *testing.T) {
	s, f := clientWithAccess(t)
	ctx := context.Background()
	f.set("ssh.access", "the SSH sessions do not end", nil)
	s.must(t, `UPDATE hosting_plans SET ssh = 'sftp'`)
	s.planChanged(ctx)
	if o := accessOf(t, s, "anna"); o.Mode != "shell" || o.Error == "" {
		t.Fatalf("%+v", o)
	}
	w := httptest.NewRecorder()
	s.handleAccessPending(w, httptest.NewRequest("GET", "/x", nil))
	if b := w.Body.String(); !strings.Contains(b, `"mode":"shell","wanted":"sftp"`) {
		t.Fatal("the administrator is not told", b)
	}
	f.set("ssh.access", "", nil)
	s.applyAccess(ctx, true)
	if p := lastAccess(t, f); p.Mode != "sftp" || !p.End {
		t.Fatal(p)
	}
	if o := accessOf(t, s, "anna"); o.Mode != "sftp" || o.Error != "" {
		t.Fatalf("%+v", o)
	}
}

// ---- online payments ----

func TestSandboxPaysNothing(t *testing.T) {
	for _, c := range []struct{ provider, paid string }{{"liqpay", "sandbox"}, {"liqpay", "success"}, {"paypal", "APPROVED"}} {
		s, f := payServer(t)
		p := s.payOnline()
		p.LiqPay.ID, p.PayPal.Sandbox = "sandbox_good", true
		_ = s.setSetting(payOnlineKey, p)
		x := newBill(t, s)
		_, _, before := s.testUser(t)
		f.asked = x.Amount
		if code, out := as(s.handleInvoicePay, payUser, "POST", `{"provider":"`+c.provider+`"}`, "id", itoa(x.ID)); code != 200 {
			t.Fatal(code, out)
		}
		f.status = c.paid
		o := s.onlinePayments(``)[0]
		if st := s.settleOnline(context.Background(), o.ID); st != "test" {
			t.Fatal(c, st)
		}
		_, _, after := s.testUser(t)
		if invoiceStatus(t, s, x.ID) != "unpaid" || after != before || len(s.payments(7, 9)) != 0 {
			t.Fatal(c, "a test payment paid a real invoice")
		}
	}
	// Opened with test keys, asked about with the real ones: still a test.
	s, f := payServer(t)
	x := newBill(t, s)
	as(s.handleInvoicePay, payUser, "POST", `{"provider":"liqpay"}`, "id", itoa(x.ID))
	s.must(t, `UPDATE online_payments SET test = 1`)
	f.status, f.asked = "success", x.Amount
	if st := s.settleOnline(context.Background(), 1); st != "created" || invoiceStatus(t, s, x.ID) != "unpaid" {
		t.Fatal(st)
	}
}

func TestPaymentOutlivesClient(t *testing.T) {
	s, f := payServer(t)
	x := newBill(t, s)
	as(s.handleInvoicePay, payUser, "POST", `{"provider":"mono"}`, "id", itoa(x.ID))
	s.must(t, `DELETE FROM users WHERE id = 7`)
	// Another client's invoice gets the id.
	s.must(t, `INSERT INTO invoices (id, number, user_id, plan_name, kind, months, amount, currency, period_from, period_to) VALUES (?, '2099-00099', 8, 'p', 'renew', 1, ?, 'грн', 0, 1)`, x.ID, x.Amount)
	f.status = "success"
	p := s.onlinePayments(``)
	if len(p) != 1 || p[0].Number != x.Number || p[0].Login != "olena" || p[0].Ref == "" {
		t.Fatal("the attempt went with the client", p)
	}
	if st := s.settleOnline(context.Background(), p[0].ID); st != "review" || invoiceStatus(t, s, x.ID) != "unpaid" {
		t.Fatal(st)
	}
	_, out := as(s.handlePayOnline, payAdmin, "GET", "")
	l := out["review"].([]any)
	if len(l) != 1 || l[0].(map[string]any)["login"] != "olena" || l[0].(map[string]any)["gone"] != true {
		t.Fatal(out["review"])
	}
}

func TestTwoPressesOneLink(t *testing.T) {
	s, _ := payServer(t)
	x := newBill(t, s)
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if code, out := as(s.handleInvoicePay, payUser, "POST", `{"provider":"mono"}`, "id", itoa(x.ID)); code != 200 {
				t.Error(code, out)
			}
		}()
	}
	wg.Wait()
	if n := len(s.onlinePayments(``)); n != 1 {
		t.Fatal("links to pay:", n)
	}
}

// An attempt is given up on only after the provider has answered.
func TestUnansweredIsNotFailed(t *testing.T) {
	s, f := payServer(t)
	x := newBill(t, s)
	as(s.handleInvoicePay, payUser, "POST", `{"provider":"mono"}`, "id", itoa(x.ID))
	p := s.payOnline()
	good := p.Mono.Secret
	p.Mono.Secret = "revoked-token"
	_ = s.setSetting(payOnlineKey, p)
	s.must(t, `UPDATE online_payments SET created_at = created_at - 5*86400, checked_at = 0`)
	s.onlineRound(context.Background())
	if st := s.onlinePayments(``)[0].Status; st != "created" {
		t.Fatal("given up without an answer", st)
	}
	s.must(t, `UPDATE online_payments SET created_at = created_at - 10*86400`)
	s.onlineRound(context.Background())
	if st := s.onlinePayments(``)[0].Status; st != "unknown" {
		t.Fatal("nobody is told", st)
	}
	// The money turns up after all.
	p.Mono.Secret = good
	_ = s.setSetting(payOnlineKey, p)
	f.status = "success"
	if st := s.settleOnline(context.Background(), 1); st != "paid" || invoiceStatus(t, s, x.ID) != "paid" {
		t.Fatal(st)
	}
}

// The space of deleted incremental copies is given back once, by the last of
// them, whatever other copies are still waiting to be deleted.
func TestFreeRepoAmongOthers(t *testing.T) {
	s, f := twoClients(t)
	s.must(t, `INSERT INTO backups (id, run, storage_id, status, repo) VALUES (60, 'i1', 1, 'done', 'inc-aa'), (61, 'i2', 1, 'done', 'inc-aa'), (62, 'i3', 1, 'done', 'inc-aa'), (63, 'plain', 1, 'done', '')`)
	for _, id := range []string{"60", "61", "63"} {
		if code, v := s.as(tAdmin, "DELETE", "/backups/"+id, ""); code != 202 {
			t.Fatal(code, v)
		}
	}
	s.runTasks(t, "backup")
	n := 0
	for _, c := range f.all("backup.inc_forget") {
		if strings.Contains(string(c), `"prune":true`) {
			n++
		}
	}
	if n != 1 || s.num(t, `SELECT COUNT(*) FROM backups WHERE id BETWEEN 60 AND 63`) != 1 {
		t.Fatal("pruned", n)
	}
}

func TestBackupLog(t *testing.T) {
	s, _ := twoClients(t)
	s.must(t, `INSERT INTO backup_plans (id, name, storage_id, user_id) VALUES (70, 'a', 1, NULL), (71, 'b', 1, 7)`)
	s.must(t, `INSERT INTO tasks (kind, params, status, log, started_at, finished_at) VALUES
		('backup.run', '{"plan_id":70}', 'done', 'first', 100, 200), ('backup.run', '{"plan_id":70}', 'running', 'second', 300, NULL),
		('backup.run', '{"plan_id":72}', 'done', 'other plan', 100, 200), ('cbackup.run', '{"plan_id":71}', 'done', 'annas', 100, 200)`)
	s.must(t, `INSERT INTO backups (id, run, plan_id, storage_id, status, user_id, created_at) VALUES
		(80, 'r1', 70, 1, 'done', NULL, 101), (81, 'r2', 70, 1, 'running', NULL, 301), (82, 'r3', 70, 1, 'done', NULL, 250), (83, 'r4', 71, 1, 'done', 7, 100)`)
	for id, want := range map[string]string{"80": "first", "81": "second", "82": ""} {
		if code, v := s.as(tAdmin, "GET", "/backups/"+id+"/log", ""); code != 200 || v["log"] != want {
			t.Error(id, code, v)
		}
	}
	if code, v := s.as(tAnna, "GET", "/backups/83/log", ""); code != 200 || v["log"] != "annas" {
		t.Error(code, v)
	}
	if code, _ := s.as(tAnna, "GET", "/backups/80/log", ""); code != 404 {
		t.Error("the administrator's journal to a client", code)
	}
	if code, _ := s.as(tBohd, "GET", "/backups/83/log", ""); code != 404 {
		t.Error("another client's journal", code)
	}
}
