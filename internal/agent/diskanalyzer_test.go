package agent

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestUsageCancellation(t *testing.T) {
	for _, action := range []string{"disk.server", "fs"} {
		t.Run(action, func(t *testing.T) {
			socket := filepath.Join(t.TempDir(), "a.sock")
			l, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			s := NewServer(socket, "", slog.Default())
			s.allowed[uint32(os.Getuid())] = true
			started, stopped := make(chan struct{}), make(chan struct{})
			s.handlers[action] = func(ctx context.Context, _ json.RawMessage) (any, error) {
				close(started)
				<-ctx.Done()
				close(stopped)
				return nil, ctx.Err()
			}
			go func() {
				if c, err := l.AcceptUnix(); err == nil {
					s.serve(t.Context(), c)
				}
			}()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var p any = "."
			if action == "fs" {
				p = map[string]any{"op": map[string]string{"op": "usage"}}
			}
			result := make(chan error, 1)
			go func() { result <- (&Client{Socket: socket}).Call(ctx, action, p, nil) }()
			select {
			case <-started:
			case err := <-result:
				t.Fatal(err)
			case <-time.After(3 * time.Second):
				t.Fatal("scan not started")
			}
			cancel()
			select {
			case <-stopped:
			case <-time.After(3 * time.Second):
				t.Fatal("orphaned scan")
			}
			if err := <-result; err == nil {
				t.Fatal("canceled scan succeeded")
			}
		})
	}
	for _, op := range []string{"delete", "trash", "untrash", "write"} {
		if (Request{Action: "fs", Params: mustJSON(map[string]any{"op": map[string]string{"op": op}})}).usageScan() {
			t.Fatal(op)
		}
	}
}

func TestUsageSharedRoot(t *testing.T) {
	for _, tc := range []struct{ op, dir, root, rel string }{
		{"usage", ".", "/data", "www/site"},
		{"usage", "img", "/data", "www/site/img"},
		{"usage", "../other", "/data", "www/site/other"},
		{"list", "img", "/data/www/site", "img"},
	} {
		p := FSParams{Within: "www/site"}
		p.Op.Op, p.Op.Path = tc.op, tc.dir
		root, b, err := fileCommandArgs("/owner", p)
		if err != nil || json.Unmarshal(b, &p.Op) != nil || root != "/owner"+tc.root || p.Op.Path != tc.rel {
			t.Fatal(root, string(b), err)
		}
	}
}
