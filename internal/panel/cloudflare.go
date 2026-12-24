package panel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"
)

// Only the panel can supply a local snapshot. The module proxy rebuilds
// headers from scratch and never forwards X-Sova-Sync.
type cfBinding struct {
	User, Since int64
	Account     string
	Zone        string
	Name        string
}

type cfSnapshot struct {
	cfBinding
	Identity string
	Records  []DNSRecord
	Enable   bool
}

func (s *Server) cfSnapshot(ctx context.Context, b cfBinding) (cfSnapshot, error) {
	p := cfSnapshot{cfBinding: b}
	// A scheduled sync has no session. Re-read the account and plan on each run.
	if b.User != 0 {
		u, err := scanUser(s.db.QueryRowContext(ctx, "SELECT "+userCols+" FROM users WHERE id=? AND created_at=? AND role='user' AND status='active'", b.User, b.Since))
		if err != nil || !s.moduleAllowed(u, "cloudflare") {
			return p, nil
		}
	}
	rows, err := s.db.QueryContext(ctx, `SELECT z.id,z.created_at,coalesce(z.user_id,0),coalesce(r.id,0),coalesce(r.name,''),coalesce(r.type,''),coalesce(r.ttl,0),coalesce(r.priority,0),coalesce(r.value,'')
 FROM dns_zones z LEFT JOIN dns_records r ON z.id=r.zone_id AND r.acme=0 AND r.type IN ('A','AAAA','CNAME','TXT','MX')
 WHERE z.name=? AND z.status='active' AND (?=0 OR z.user_id=?) ORDER BY r.id`, b.Name, b.User, b.User)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, created, owner int64
		var r DNSRecord
		if err := rows.Scan(&id, &created, &owner, &r.ID, &r.Name, &r.Type, &r.TTL, &r.Priority, &r.Value); err != nil {
			return p, err
		}
		p.Identity = fmt.Sprintf("%d-%d-%d", id, created, owner)
		if r.ID != 0 {
			p.Records = append(p.Records, r)
		}
	}
	return p, rows.Err()
}

// errModuleOld: the installed module does not know the request yet.
var errModuleOld = errors.New("module too old")

func (s *Server) cfCall(ctx context.Context, path string, data, out any) error {
	l, license := s.license()
	if !l.allows("cloudflare", time.Now()) || installedModules()["cloudflare"].Name == "" {
		return errors.New("module unavailable")
	}
	body, err := json.Marshal(data)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", "http://module/"+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("X-Sova-Panel", s.panelID())
	req.Header.Set("X-Sova-License", license)
	req.Header.Set("X-Sova-Sync", "1")
	resp, err := moduleTransport("cloudflare").RoundTrip(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == 404 {
		return errModuleOld
	}
	if resp.StatusCode != 200 {
		return fmt.Errorf("sync HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
}

func (s *Server) handleCloudflareSync(w http.ResponseWriter, r *http.Request) {
	var b cfBinding
	if !readJSON(w, r, &b) {
		return
	}
	u := userFrom(r)
	// The request body can only select the connection, never its owner.
	b.User, b.Since = 0, 0
	if !u.IsAdmin() {
		b.User, b.Since = u.ID, u.CreatedAt
	}
	if !s.moduleAllowed(u, "cloudflare") {
		apiError(w, 403, "forbidden")
		return
	}
	p, err := s.cfSnapshot(r.Context(), b)
	if err != nil {
		apiError(w, 500, "internal")
		return
	}
	if p.Identity == "" {
		apiError(w, 409, "cf_zone_missing")
		return
	}
	p.Enable = true
	var result json.RawMessage
	err = s.cfCall(r.Context(), "sync", p, &result)
	s.audit(r, userFrom(r), "cloudflare.sync", b.Name, err == nil, "")
	if err != nil {
		apiError(w, 502, "cf_sync")
		return
	}
	writeJSON(w, 200, result)
}

// cfMail asks the module to compare a mail domain's records with its
// Cloudflare zone and, with keys, to write the changes the person agreed to.
type cfMail struct {
	User, Since int64
	Name        string
	Records     []cfRecord
	Keys        []string
}

type cfRecord struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Content  string `json:"content"`
	TTL      int    `json:"ttl"`
	Priority int    `json:"priority"`
}

func (s *Server) cfMailRequest(u *User, d *MailDomain, keys []string) cfMail {
	in := cfMail{Name: d.Name, Keys: keys, Records: []cfRecord{}}
	// Whoever asks uses their own connections; administrators share theirs.
	if !u.IsAdmin() {
		in.User, in.Since = u.ID, u.CreatedAt
	}
	for _, r := range s.mailRecords(d) {
		name := d.Name
		if r.Name != "@" {
			name = r.Name + "." + d.Name
		}
		in.Records = append(in.Records, cfRecord{name, r.Type, r.Value, r.TTL, r.Priority})
	}
	return in
}

func (s *Server) handleMailCloudflare(w http.ResponseWriter, r *http.Request) {
	d, ok := s.mailDomainFor(w, r, pathID(r, "id"))
	if !ok {
		return
	}
	u := userFrom(r)
	if !s.moduleAllowed(u, "cloudflare") {
		apiError(w, 403, "forbidden")
		return
	}
	var body struct {
		Keys []string `json:"keys"`
	}
	write := r.Method == http.MethodPost
	if write && !readJSON(w, r, &body) {
		return
	}
	var result struct {
		Zone, Status, Error string
		Written             int
		Items               []struct {
			Key, Name, Type, State, Value string
			Priority                      int
			Found                         []string
		}
	}
	err := s.cfCall(r.Context(), "mail", s.cfMailRequest(u, d, body.Keys), &result)
	if write {
		s.audit(r, u, "mail.cloudflare", d.Name, err == nil && result.Error == "", strconv.Itoa(result.Written))
	}
	switch {
	case errors.Is(err, errModuleOld):
		apiError(w, 409, "cf_old")
	case err != nil:
		apiError(w, 502, "cf_mail")
	default:
		writeJSON(w, 200, result)
	}
}

func (s *Server) cloudflareLoop(ctx context.Context) {
	tick := time.NewTicker(5 * time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if installedModules()["cloudflare"].Name == "" {
				continue
			}
			var bindings []cfBinding
			if err := s.cfCall(ctx, "bindings", nil, &bindings); err != nil {
				continue
			}
			for _, b := range bindings {
				if ctx.Err() != nil {
					return
				}
				p, err := s.cfSnapshot(ctx, b)
				if b.User != 0 && p.Identity == "" {
					continue
				}
				if err == nil {
					var result json.RawMessage
					err = s.cfCall(ctx, "sync", p, &result)
				}
				if err != nil {
					s.log.Warn("Cloudflare sync", "zone", b.Name, "error", err)
				}
			}
		}
	}
}
