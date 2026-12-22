package agent

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// ---------------------------------------------------------------- SFTP

type sftpRemote struct {
	conn *ssh.Client
	c    *sftp.Client
	base string
	stop func() bool
}

var remotePathRe = regexp.MustCompile(`^[A-Za-z0-9._/~ -]{0,255}$`)

func openSFTP(ctx context.Context, t BackupTarget) (*sftpRemote, error) {
	if t.Host == "" || t.User == "" || !remotePathRe.MatchString(t.Path) || strings.Contains(t.Path, "..") {
		return nil, errors.New("incomplete SFTP settings")
	}
	conn, err := sshDial(ctx, t)
	if err != nil {
		return nil, err
	}
	// SFTP calls take no context: when the work is called off, the
	// connection goes.
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	c, err := sftp.NewClient(conn, sftp.UseConcurrentWrites(true))
	if err != nil {
		stop()
		conn.Close()
		return nil, err
	}
	base := t.Path
	if base == "" {
		base = "."
	}
	return &sftpRemote{conn: conn, c: c, base: base, stop: stop}, nil
}

// sshDial connects with the target's password or key, checking the host
// key the panel pinned on first connection.
func sshDial(ctx context.Context, t BackupTarget) (*ssh.Client, error) {
	if t.Host == "" || t.User == "" {
		return nil, errors.New("set the host and the user")
	}
	port := t.Port
	if port == 0 {
		port = 22
	}
	var auth []ssh.AuthMethod
	if t.Key != "" {
		signer, err := ssh.ParsePrivateKey([]byte(t.Key))
		if err != nil {
			return nil, errors.New("the private key cannot be read (a passphrase is not supported)")
		}
		auth = append(auth, ssh.PublicKeys(signer))
	}
	if t.Password != "" {
		auth = append(auth, ssh.Password(t.Password))
	}
	if len(auth) == 0 {
		return nil, errors.New("set a password or a private key")
	}
	hostKey := func(_ string, _ net.Addr, key ssh.PublicKey) error {
		got := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
		if t.HostKey == "" {
			return &hostKeyError{key: got}
		}
		if got != strings.TrimSpace(t.HostKey) {
			return errors.New("the server's host key changed; check the server and confirm the new key")
		}
		return nil
	}
	cfg := &ssh.ClientConfig{User: t.User, Auth: auth, HostKeyCallback: hostKey, Timeout: 20 * time.Second}
	addr := net.JoinHostPort(t.Host, strconv.Itoa(port))
	raw, err := dialerFor(t).DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	// A server that accepts and says nothing must not hold the work up.
	_ = raw.SetDeadline(time.Now().Add(time.Minute))
	sc, chans, reqs, err := ssh.NewClientConn(raw, addr, cfg)
	if err != nil {
		raw.Close()
		var hk *hostKeyError
		if errors.As(err, &hk) {
			return nil, hk
		}
		return nil, err
	}
	_ = raw.SetDeadline(time.Time{})
	return ssh.NewClient(sc, chans, reqs), nil
}

// hostKeyError carries an unknown host key back to the panel for confirmation.
type hostKeyError struct{ key string }

func (e *hostKeyError) Error() string { return "unknown host key: " + e.key }

func (s *sftpRemote) Put(_ context.Context, key string, r io.Reader, _ int64) error {
	p := path.Join(s.base, key)
	if err := s.c.MkdirAll(path.Dir(p)); err != nil {
		return err
	}
	f, err := s.c.OpenFile(p+".part", 0x0001|0x0040|0x0200) // O_WRONLY|O_CREATE|O_TRUNC
	if err != nil {
		return err
	}
	if _, err := f.ReadFrom(r); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	_ = s.c.Remove(p)
	return s.c.Rename(p+".part", p)
}

func (s *sftpRemote) Get(_ context.Context, key string, w io.Writer) error {
	f, err := s.c.Open(path.Join(s.base, key))
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteTo(w)
	return err
}

func (s *sftpRemote) DeleteRun(_ context.Context, run string) error {
	dir := path.Join(s.base, run)
	list, err := s.c.ReadDir(dir)
	if err != nil {
		if errors.Is(err, io.EOF) || strings.Contains(err.Error(), "not exist") {
			return nil
		}
		return err
	}
	for _, e := range list {
		if err := s.c.Remove(path.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	return s.c.RemoveDirectory(dir)
}

func (s *sftpRemote) Close() error {
	s.stop()
	s.c.Close()
	return s.conn.Close()
}

// ---------------------------------------------------------------- S3

type s3Remote struct {
	t      BackupTarget
	host   string
	scheme string
	client *http.Client
}

var bucketRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)

func openS3(t BackupTarget) (*s3Remote, error) {
	if !bucketRe.MatchString(t.Bucket) || t.AccessKey == "" || t.SecretKey == "" || !remotePathRe.MatchString(t.Prefix) || strings.Contains(t.Prefix, "..") {
		return nil, errors.New("incomplete S3 settings")
	}
	if t.Region == "" {
		t.Region = "us-east-1"
	}
	ep := t.Endpoint
	if ep == "" {
		ep = "https://s3." + t.Region + ".amazonaws.com"
	}
	u, err := url.Parse(ep)
	if err == nil && t.PublicOnly && u.Scheme != "https" {
		return nil, errors.New("the S3 address must begin with https://")
	}
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, errors.New("invalid S3 endpoint")
	}
	return &s3Remote{t: t, host: u.Host, scheme: u.Scheme, client: httpFor(t)}, nil
}

func (s *s3Remote) objectURL(key string, q url.Values) (*url.URL, string) {
	full := strings.Trim(path.Join(s.t.Prefix, key), "/")
	u := &url.URL{Scheme: s.scheme}
	if s.t.PathStyle {
		u.Host = s.host
		u.Path = "/" + s.t.Bucket + "/" + full
	} else {
		u.Host = s.t.Bucket + "." + s.host
		u.Path = "/" + full
	}
	if key == "" {
		u.Path = strings.TrimSuffix(u.Path, "/")
		if u.Path == "" {
			u.Path = "/"
		}
	}
	if q != nil {
		u.RawQuery = q.Encode()
	}
	return u, full
}

func hmacSHA(key []byte, s string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(s))
	return m.Sum(nil)
}

// s3Escape is the URI encoding SigV4 expects.
func s3Escape(s string, slash bool) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		switch {
		case 'A' <= c && c <= 'Z', 'a' <= c && c <= 'z', '0' <= c && c <= '9', c == '-', c == '_', c == '.', c == '~':
			b.WriteByte(c)
		case c == '/' && !slash:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func (s *s3Remote) do(ctx context.Context, method string, u *url.URL, body io.Reader, size int64) (*http.Response, error) {
	return s.doRange(ctx, method, u, body, size, "")
}

// s3Error is an answer other than success.
type s3Error struct {
	status int
	text   string
}

func (e *s3Error) Error() string { return e.text }

func (s *s3Remote) doRange(ctx context.Context, method string, u *url.URL, body io.Reader, size int64, rng string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.ContentLength = size
	}
	now := time.Now().UTC()
	amzDate := now.Format("20060102T150405Z")
	day := now.Format("20060102")
	payload := "UNSIGNED-PAYLOAD"
	if body == nil {
		payload = hex.EncodeToString(sha256.New().Sum(nil))
	}
	if rng != "" {
		req.Header.Set("Range", rng)
	}
	req.Header.Set("x-amz-date", amzDate)
	req.Header.Set("x-amz-content-sha256", payload)

	// Canonical query: sorted, encoded.
	q := u.Query()
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var cq []string
	for _, k := range keys {
		for _, v := range q[k] {
			cq = append(cq, s3Escape(k, true)+"="+s3Escape(v, true))
		}
	}
	canonPath := s3Escape(u.Path, false)
	signed := "host;x-amz-content-sha256;x-amz-date"
	canon := strings.Join([]string{method, canonPath, strings.Join(cq, "&"),
		"host:" + u.Host + "\nx-amz-content-sha256:" + payload + "\nx-amz-date:" + amzDate + "\n", signed, payload}, "\n")
	scope := day + "/" + s.t.Region + "/s3/aws4_request"
	h := sha256.Sum256([]byte(canon))
	toSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hex.EncodeToString(h[:])
	k := hmacSHA([]byte("AWS4"+s.t.SecretKey), day)
	k = hmacSHA(k, s.t.Region)
	k = hmacSHA(k, "s3")
	k = hmacSHA(k, "aws4_request")
	sig := hex.EncodeToString(hmacSHA(k, toSign))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+s.t.AccessKey+"/"+scope+", SignedHeaders="+signed+", Signature="+sig)
	// Keep the encoded path we signed.
	req.URL.RawPath = canonPath
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		var e struct {
			Code    string `xml:"Code"`
			Message string `xml:"Message"`
		}
		_ = xml.Unmarshal(b, &e)
		if e.Code != "" {
			return nil, &s3Error{resp.StatusCode, fmt.Sprintf("S3 %s: %s", e.Code, e.Message)}
		}
		return nil, &s3Error{resp.StatusCode, fmt.Sprintf("S3: HTTP %d", resp.StatusCode)}
	}
	return resp, nil
}

const (
	s3MaxPut   = 5 << 30 // S3's limit for one PUT
	s3MaxParts = 10000
)

// Variables so tests can use small parts.
var (
	s3MultipartMin int64 = 256 << 20 // bigger archives go in parts
	s3PartMin      int64 = 64 << 20
	s3RetryDelay         = 5 * time.Second
)

func (s *s3Remote) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	if ra, ok := r.(io.ReaderAt); ok && size > s3MultipartMin {
		return s.putMultipart(ctx, key, ra, size)
	}
	if size > s3MaxPut {
		return errors.New("archives over 5 GB need a file to upload in parts")
	}
	u, _ := s.objectURL(key, nil)
	if size == 0 {
		r = bytes.NewReader(nil)
	}
	resp, err := s.do(ctx, http.MethodPut, u, io.NopCloser(r), size)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// s3PartSize keeps the part count under S3's limit of 10 000.
func s3PartSize(size int64) int64 {
	ps := s3PartMin
	for (size+ps-1)/ps > s3MaxParts {
		ps *= 2
	}
	return ps
}

// putMultipart uploads in parts, each retried, and aborts the upload on
// failure so the storage does not keep (and bill) the orphaned parts.
func (s *s3Remote) putMultipart(ctx context.Context, key string, r io.ReaderAt, size int64) error {
	u, _ := s.objectURL(key, url.Values{"uploads": {""}})
	resp, err := s.do(ctx, http.MethodPost, u, nil, 0)
	if err != nil {
		return err
	}
	var init struct {
		UploadID string `xml:"UploadId"`
	}
	err = xml.NewDecoder(resp.Body).Decode(&init)
	resp.Body.Close()
	if err != nil || init.UploadID == "" {
		return errors.New("S3: the multipart upload did not start")
	}
	abort := func() {
		actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		au, _ := s.objectURL(key, url.Values{"uploadId": {init.UploadID}})
		if resp, err := s.do(actx, http.MethodDelete, au, nil, 0); err == nil {
			resp.Body.Close()
		}
	}

	type part struct {
		Number int    `xml:"PartNumber"`
		ETag   string `xml:"ETag"`
	}
	var parts []part
	ps := s3PartSize(size)
	for n, off := 1, int64(0); off < size; n, off = n+1, off+ps {
		ln := min(ps, size-off)
		pu, _ := s.objectURL(key, url.Values{"partNumber": {strconv.Itoa(n)}, "uploadId": {init.UploadID}})
		var etag string
		var err error
		for try := 0; try < 3; try++ {
			if try > 0 {
				select {
				case <-ctx.Done():
					abort()
					return ctx.Err()
				case <-time.After(time.Duration(try) * s3RetryDelay):
				}
			}
			var resp *http.Response
			resp, err = s.do(ctx, http.MethodPut, pu, io.NopCloser(io.NewSectionReader(r, off, ln)), ln)
			if err == nil {
				etag = resp.Header.Get("ETag")
				resp.Body.Close()
				if etag != "" {
					break
				}
				err = errors.New("S3: no ETag for a part")
			}
		}
		if err != nil {
			abort()
			return fmt.Errorf("part %d: %w", n, err)
		}
		parts = append(parts, part{n, etag})
	}

	var body bytes.Buffer
	_ = xml.NewEncoder(&body).Encode(struct {
		XMLName xml.Name `xml:"CompleteMultipartUpload"`
		Parts   []part   `xml:"Part"`
	}{Parts: parts})
	cu, _ := s.objectURL(key, url.Values{"uploadId": {init.UploadID}})
	resp, err = s.do(ctx, http.MethodPost, cu, bytes.NewReader(body.Bytes()), int64(body.Len()))
	if err != nil {
		abort()
		return err
	}
	// S3 may answer 200 and still report an error in the body: only a whole
	// CompleteMultipartUploadResult counts as done.
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	if err != nil {
		abort()
		return fmt.Errorf("completing the upload: %w", err)
	}
	var res struct {
		XMLName xml.Name
		Code    string `xml:"Code"`
		Message string `xml:"Message"`
		ETag    string `xml:"ETag"`
	}
	if err := xml.Unmarshal(b, &res); err != nil {
		abort()
		return fmt.Errorf("completing the upload: unreadable answer: %w", err)
	}
	if res.XMLName.Local == "Error" {
		abort()
		return fmt.Errorf("S3 %s: %s", res.Code, res.Message)
	}
	if res.XMLName.Local != "CompleteMultipartUploadResult" {
		abort()
		return fmt.Errorf("completing the upload: unexpected answer <%s>", res.XMLName.Local)
	}
	return nil
}

func (s *s3Remote) Get(ctx context.Context, key string, w io.Writer) error {
	u, _ := s.objectURL(key, nil)
	resp, err := s.do(ctx, http.MethodGet, u, nil, 0)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, err = io.Copy(w, resp.Body)
	return err
}

func (s *s3Remote) DeleteRun(ctx context.Context, run string) error {
	list, err := s.list(ctx, run)
	if err != nil {
		return err
	}
	for _, x := range list {
		if err := s.Remove(ctx, run+"/"+x.Name); err != nil {
			return err
		}
	}
	return nil
}

// list is everything under a folder, by names relative to it.
func (s *s3Remote) list(ctx context.Context, dir string) ([]blob, error) {
	_, prefix := s.objectURL(dir+"/", nil)
	prefix = strings.TrimSuffix(prefix, "/") + "/"
	// Every page of the listing: a folder may hold more than one page of objects.
	var out []blob
	token := ""
	for page := 0; ; page++ {
		if page > 5000 {
			return nil, errors.New("S3 listing does not end")
		}
		q := url.Values{"list-type": {"2"}, "prefix": {prefix}}
		if token != "" {
			q.Set("continuation-token", token)
		}
		// Of the bucket, not of the folder in it: that one goes in prefix.
		bucket := &s3Remote{t: s.t, host: s.host, scheme: s.scheme}
		bucket.t.Prefix = ""
		u, _ := bucket.objectURL("", q)
		resp, err := s.do(ctx, http.MethodGet, u, nil, 0)
		if err != nil {
			return nil, err
		}
		var list struct {
			Contents []struct {
				Key  string `xml:"Key"`
				Size int64  `xml:"Size"`
			} `xml:"Contents"`
			IsTruncated bool   `xml:"IsTruncated"`
			NextToken   string `xml:"NextContinuationToken"`
		}
		err = xml.NewDecoder(resp.Body).Decode(&list)
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		for _, c := range list.Contents {
			if name, ok := strings.CutPrefix(c.Key, prefix); ok && name != "" {
				out = append(out, blob{name, c.Size})
			}
		}
		if !list.IsTruncated || list.NextToken == "" {
			return out, nil
		}
		token = list.NextToken
	}
}

func (s *s3Remote) Close() error { return nil }
