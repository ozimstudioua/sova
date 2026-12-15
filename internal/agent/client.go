package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"time"
)

// Client talks to the agent. It is safe for concurrent use.
type Client struct {
	Socket  string
	Timeout time.Duration
}

// Call sends one action and decodes the answer into out (which may be nil).
func (c *Client) Call(ctx context.Context, action string, params, out any) error {
	timeout := c.Timeout
	if timeout == 0 {
		timeout = 60 * time.Second
	}
	return c.CallTimeout(ctx, timeout, action, params, out)
}

// CallTimeout is Call with an explicit limit, for slow actions such as
// installing packages.
func (c *Client) CallTimeout(ctx context.Context, timeout time.Duration, action string, params, out any) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", c.Socket)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}

	req := Request{Action: action}
	if params != nil {
		if req.Params, err = json.Marshal(params); err != nil {
			return err
		}
	}
	if req.usageScan() {
		stop := context.AfterFunc(ctx, func() { conn.Close() })
		defer stop()
	}
	b, _ := json.Marshal(req)
	if _, err := conn.Write(append(b, '\n')); err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil && len(line) == 0 {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	var resp Response
	if err := json.Unmarshal(line, &resp); err != nil {
		return fmt.Errorf("bad agent response: %w", err)
	}
	if !resp.OK {
		return errors.New(resp.Error)
	}
	if out != nil && len(resp.Data) > 0 {
		return json.Unmarshal(resp.Data, out)
	}
	return nil
}

// Upload sends params, then body, and waits for the answer.
func (c *Client) Upload(ctx context.Context, action string, params any, body io.Reader) error {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", c.Socket)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	b, _ := json.Marshal(Request{Action: action, Params: mustJSON(params)})
	if _, err := conn.Write(append(b, '\n')); err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	// The agent may refuse early and close; its answer still comes first.
	_, copyErr := io.Copy(conn, body)
	_ = conn.(*net.UnixConn).CloseWrite()
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil && len(line) == 0 {
		if copyErr != nil {
			return copyErr
		}
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	var resp Response
	if err := json.Unmarshal(line, &resp); err != nil {
		return fmt.Errorf("bad agent response: %w", err)
	}
	if !resp.OK {
		return errors.New(resp.Error)
	}
	return copyErr
}

// Download sends params; on success it decodes the header into out and
// returns the stream of bytes that follows. Close it when done.
func (c *Client) Download(ctx context.Context, action string, params, out any) (io.ReadCloser, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", c.Socket)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	b, _ := json.Marshal(Request{Action: action, Params: mustJSON(params)})
	if _, err := conn.Write(append(b, '\n')); err != nil {
		conn.Close()
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	br := bufio.NewReader(conn)
	line, err := br.ReadBytes('\n')
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	var resp Response
	if err := json.Unmarshal(line, &resp); err != nil {
		conn.Close()
		return nil, fmt.Errorf("bad agent response: %w", err)
	}
	if !resp.OK {
		conn.Close()
		return nil, errors.New(resp.Error)
	}
	if out != nil {
		_ = json.Unmarshal(resp.Data, out)
	}
	return struct {
		io.Reader
		io.Closer
	}{br, conn}, nil
}
