package panel

import "testing"

func TestPHPFromOtherPanel(t *testing.T) {
	js := `{"upload_max_filesize":"100M","post_max_size":"200M","max_execution_time":"120","memory_limit":"512M","opcache.max_accelerated_files":"1",
		"sendmail_path":"/usr/sbin/sendmail -t -i -f 'admin@example.com'","session.save_path":"/x","max_input_vars":"10000"}`
	site := MigSite{MaxBodyMB: 128, MemoryLimit: "256M", UploadMax: "128M", MaxExecTime: 60}
	phpLimitsFrom(js, &site)
	if site.MemoryLimit != "512M" || site.UploadMax != "100M" || site.MaxBodyMB != 200 || site.MaxExecTime != 120 {
		t.Errorf("limits: %+v", site)
	}
	ini := phpIniFrom(js).Ini
	if ini["max_input_vars"] != "10000" || ini["session.save_path"] != "" {
		t.Errorf("ini: %v", ini)
	}
	if v := sendmailFrom(js); v != "/usr/sbin/sendmail -t -i -f admin@example.com" {
		t.Errorf("sendmail_path: %q", v)
	}
	if v := sendmailFrom(`{"sendmail_path":"/usr/sbin/sendmail -f 'a@b.c; rm x'"}`); v != "" {
		t.Errorf("unsafe sendmail_path taken over: %q", v)
	}
	phpLimitsFrom(`{"memory_limit":"-1","max_execution_time":"0"}`, &site)
	if site.MemoryLimit != "512M" || site.MaxExecTime != 120 {
		t.Errorf("odd limits taken over: %+v", site)
	}
}
