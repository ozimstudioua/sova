package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"time"

	"sova/internal/fsop"
)

// A scan starting at / may take minutes. Serialize these independently of
// ordinary file manager calls and never pass a file operation from the caller.
var serverScan = make(chan struct{}, 1)

func handleServerUsage(ctx context.Context, params json.RawMessage) (any, error) {
	var dir string
	if err := decode(params, &dir); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	select {
	case serverScan <- struct{}{}:
		defer func() { <-serverScan }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	root, err := os.OpenRoot("/")
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var out bytes.Buffer
	if err := fsop.ServerUsage(ctx, root, dir, json.NewEncoder(&out)); err != nil {
		return nil, err
	}
	return json.RawMessage(out.Bytes()), nil
}

// A scan has no side effects and may be stopped when its reader leaves.
// Never cancel a write, restore or trash operation this way.
func (r Request) usageScan() bool {
	if r.Action == "disk.server" {
		return true
	}
	if r.Action != "fs" {
		return false
	}
	var p struct {
		Op struct {
			Op string `json:"op"`
		} `json:"op"`
	}
	return json.Unmarshal(r.Params, &p) == nil && p.Op.Op == "usage"
}

var ownerScans = make(chan struct{}, 4)
