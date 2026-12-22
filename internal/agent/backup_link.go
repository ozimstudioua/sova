package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A link is a connection between the agents of two servers, laid by their
// panels: one keeps incremental copies, the other has what is copied. Over it
// restic on that other server reads and fills the repository here, so only
// what is new travels. The side with the copies always answers and decides
// what may be done (backup_take.go); the other one only asks.

const linkTarget = "link" // BackupTarget.Type; Path is the link's id

var linkIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

type link struct {
	net.Conn
	once  sync.Once
	gone  chan struct{}
	taken chan struct{}
}

func (l *link) Close() error {
	err := l.Conn.Close()
	l.once.Do(func() { close(l.gone) })
	return err
}

// Read closes the link when the other side is gone: whoever waits learns.
func (l *link) Read(p []byte) (int, error) {
	n, err := l.Conn.Read(p)
	if err != nil {
		_ = l.Close()
	}
	return n, err
}

type bufferedConn struct {
	net.Conn
	r io.Reader
}

func (c bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }

var links = struct {
	sync.Mutex
	m map[string]chan *link
}{m: map[string]chan *link{}}

func linkSlot(id string) chan *link {
	links.Lock()
	defer links.Unlock()
	c := links.m[id]
	if c == nil {
		c = make(chan *link, 1)
		links.m[id] = c
	}
	return c
}

func dropLink(id string) {
	links.Lock()
	defer links.Unlock()
	delete(links.m, id)
}

// linkWait is how long the two calls that meet on a link wait for each other.
var linkWait = 2 * time.Minute

func takeLink(ctx context.Context, id string) (*link, error) {
	if !linkIDRe.MatchString(id) {
		return nil, errors.New("invalid link")
	}
	defer dropLink(id)
	t := time.NewTimer(linkWait)
	defer t.Stop()
	select {
	case l := <-linkSlot(id):
		close(l.taken)
		return l, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-t.C:
		return nil, errors.New("the other server did not connect")
	}
}

// streamLink hands a connection laid by the panel to the call that waits for
// it, and keeps it until that is done.
func streamLink(ctx context.Context, params json.RawMessage, in io.Reader, out io.Writer) error {
	var p struct {
		ID string `json:"id"`
	}
	if err := decode(params, &p); err != nil {
		return err
	}
	c, ok := out.(net.Conn)
	if !ok || !linkIDRe.MatchString(p.ID) {
		return errors.New("invalid link")
	}
	_ = c.SetDeadline(time.Time{})
	l := &link{Conn: bufferedConn{c, in}, gone: make(chan struct{}), taken: make(chan struct{})}
	select {
	case linkSlot(p.ID) <- l:
	default:
		return errors.New("the link is taken")
	}
	defer l.Close()
	select {
	case <-l.taken:
	case <-ctx.Done():
		return nil
	case <-time.After(linkWait):
		dropLink(p.ID)
		return errors.New("nobody waits for the link")
	}
	select {
	case <-l.gone:
	case <-ctx.Done():
	case <-time.After(24 * time.Hour):
	}
	return nil
}

// ---- the side that has what is copied

// linkBlobs is a repository on the other end of a link.
type linkBlobs struct {
	l  *link
	tr *http.Transport
}

var linkStores = struct {
	sync.Mutex
	m map[string]*linkBlobs
}{m: map[string]*linkBlobs{}}

// withLink makes a link ready for one call with this target. The context ends
// with the link; done ends the link. Other targets need nothing.
func withLink(ctx context.Context, t BackupTarget) (context.Context, func(), error) {
	if t.Type != linkTarget {
		return ctx, func() {}, nil
	}
	l, err := takeLink(ctx, t.Path)
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	go func() {
		<-l.gone
		cancel(errLinkGone)
	}()
	protos := new(http.Protocols)
	protos.SetUnencryptedHTTP2(true)
	var once sync.Once
	b := &linkBlobs{l: l, tr: &http.Transport{
		Protocols: protos,
		HTTP2:     &http.HTTP2Config{SendPingTimeout: 30 * time.Second, PingTimeout: 60 * time.Second, MaxReceiveBufferPerConnection: 16 << 20, MaxReceiveBufferPerStream: 4 << 20},
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			var c net.Conn
			once.Do(func() { c = l })
			if c == nil {
				return nil, errLinkGone
			}
			return c, nil
		},
	}}
	linkStores.Lock()
	linkStores.m[t.Path] = b
	linkStores.Unlock()
	return ctx, func() {
		linkStores.Lock()
		delete(linkStores.m, t.Path)
		linkStores.Unlock()
		_ = l.Close()
		b.tr.CloseIdleConnections()
	}, nil
}

var errLinkGone = errors.New("the connection between the servers broke")

// linkErr says what ended a call when it was the link.
func linkErr(ctx context.Context, err error) error {
	if err != nil && errors.Is(context.Cause(ctx), errLinkGone) {
		return errLinkGone
	}
	return err
}

func openLink(t BackupTarget) (blobs, error) {
	linkStores.Lock()
	defer linkStores.Unlock()
	if b := linkStores.m[t.Path]; b != nil {
		return b, nil
	}
	return nil, errLinkGone
}

// linkPath: the other side knows its repository; only the rest is told.
func linkPath(key string) string {
	_, rest, _ := strings.Cut(key, "/")
	if kind, name, ok := strings.Cut(rest, "/"); ok && kind == "data" && len(name) > 3 {
		rest = "data/" + name[3:]
	}
	return "http://link/" + rest
}

func (b *linkBlobs) do(ctx context.Context, method, key, rng string, body io.Reader, size int64) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, linkPath(key), body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.ContentLength = size
	}
	if rng != "" {
		req.Header.Set("Range", rng)
	}
	resp, err := b.tr.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 == 2 {
		return resp, nil
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, errNoBlob
	}
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 500))
	return nil, fmt.Errorf("the backup server: %d %s", resp.StatusCode, strings.TrimSpace(string(msg)))
}

func (b *linkBlobs) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	resp, err := b.do(ctx, http.MethodPost, key, "", r, size)
	if err == nil {
		resp.Body.Close()
	}
	return err
}

func (b *linkBlobs) Read(ctx context.Context, key string, off, n int64) ([]byte, error) {
	if n == 0 {
		return nil, nil
	}
	rng := ""
	switch {
	case n > 0:
		rng = fmt.Sprintf("bytes=%d-%d", off, off+n-1)
	case off > 0:
		rng = fmt.Sprintf("bytes=%d-", off)
	}
	resp, err := b.do(ctx, http.MethodGet, key, rng, nil, 0)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return readBlob(resp.Body)
}

func (b *linkBlobs) Stat(ctx context.Context, key string) (int64, error) {
	resp, err := b.do(ctx, http.MethodHead, key, "", nil, 0)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	return resp.ContentLength, nil
}

func (b *linkBlobs) Files(ctx context.Context, dir string) ([]blob, error) {
	resp, err := b.do(ctx, http.MethodGet, dir, "", nil, 0)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := readBlob(resp.Body)
	if err != nil {
		return nil, err
	}
	var list []blob
	return list, json.Unmarshal(body, &list)
}

func (b *linkBlobs) Remove(ctx context.Context, key string) error {
	resp, err := b.do(ctx, http.MethodDelete, key, "", nil, 0)
	if err == nil {
		resp.Body.Close()
	}
	return err
}

func (b *linkBlobs) Drop(context.Context, string) error {
	return errors.New("not allowed")
}

func (b *linkBlobs) Close() error { return nil } // the call that took the link ends it

// ---- the side with the copies

// serveLink answers on a link until it closes.
func serveLink(l *link, h http.Handler) {
	protos := new(http.Protocols)
	protos.SetUnencryptedHTTP2(true)
	srv := &http.Server{Handler: h, Protocols: protos, MaxHeaderBytes: 16 << 10,
		HTTP2: &http.HTTP2Config{MaxConcurrentStreams: 8, SendPingTimeout: 30 * time.Second, PingTimeout: 60 * time.Second,
			MaxReceiveBufferPerConnection: 16 << 20, MaxReceiveBufferPerStream: 4 << 20}}
	_ = srv.Serve(&oneConn{l: l})
	_ = srv.Close()
	_ = l.Close()
}

// oneConn is a listener with one connection; it ends when that does.
type oneConn struct {
	l     *link
	given bool
}

func (o *oneConn) Accept() (net.Conn, error) {
	if !o.given {
		o.given = true
		return o.l, nil
	}
	<-o.l.gone
	return nil, net.ErrClosed
}
func (o *oneConn) Close() error   { return nil }
func (o *oneConn) Addr() net.Addr { return o.l.LocalAddr() }

// Link connects this call's stream to the link id at the agent. What is
// written goes to the other server as it is.
func (c *Client) Link(ctx context.Context, id string) (net.Conn, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", c.Socket)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	b, _ := json.Marshal(Request{Action: "backup.link", Params: mustJSON(map[string]string{"id": id})})
	if _, err := conn.Write(append(b, '\n')); err != nil {
		conn.Close()
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	return conn, nil
}

// rangeOf reads a Range header: n < 0 is up to the end.
func rangeOf(h string) (off, n int64, ok bool) {
	if h == "" {
		return 0, -1, true
	}
	from, to, _ := strings.Cut(strings.TrimPrefix(h, "bytes="), "-")
	off, err := strconv.ParseInt(from, 10, 64)
	if err != nil || off < 0 {
		return 0, 0, false
	}
	if to == "" {
		return off, -1, true
	}
	end, err := strconv.ParseInt(to, 10, 64)
	if err != nil || end < off {
		return 0, 0, false
	}
	return off, end - off + 1, true
}
