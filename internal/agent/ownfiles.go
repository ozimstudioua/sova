package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
)

// What the administrator puts on the server past the panel, such as a release
// script over SSH, they can call theirs: "sova mine PATH…" as root. Each file
// is remembered as it is at that moment; changed later, it is news again.

type OwnFilesParams struct {
	Paths []string `json:"paths"` // files or folders under /var/www
}

const maxOwnFiles = 20000

// ownFiles lists the regular files at the paths. A path with a symlink in it
// is refused: an owner could point it elsewhere.
func ownFiles(ctx context.Context, root string, paths []string) ([]string, error) {
	var out []string
	for _, p := range paths {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p || !strings.HasPrefix(p, root+"/") {
			return nil, fmt.Errorf("%s: a full path under %s is needed", p, root)
		}
		real, err := filepath.EvalSymlinks(p)
		if err != nil {
			return nil, err
		}
		if real != p {
			return nil, fmt.Errorf("%s: there is a symlink in this path", p)
		}
		err = filepath.WalkDir(p, func(path string, d fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				return err
			}
			if d.Type().IsRegular() {
				if len(out) >= maxOwnFiles {
					return errors.New("too many files at once")
				}
				out = append(out, path)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func handleOwnFiles(ctx context.Context, raw json.RawMessage) (any, error) {
	var p OwnFilesParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	files, err := ownFiles(ctx, WWWRoot, p.Paths)
	if err != nil {
		return nil, err
	}
	markOwn(files...)
	return map[string]int{"files": len(files)}, nil
}
