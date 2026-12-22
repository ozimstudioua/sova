package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path"
	"strconv"
	"strings"
	"syscall"
	"time"

	"sova/internal/fsop"
)

// File manager: every operation runs in "sova fsop", a child process with
// the owner's uid/gid confined (os.Root) to /var/www/<owner>/data.

type FSParams struct {
	Owner string `json:"owner"`
	// Within confines the operation to this folder under data/.
	Within string  `json:"within,omitempty"`
	Op     fsop.Op `json:"op"`
}

var fsOps = map[string]bool{"list": true, "stat": true, "read": true, "mkdir": true, "rename": true,
	"copy": true, "delete": true, "chmod": true, "extract": true, "compress": true, "du": true, "usage": true, "trash": true, "untrash": true, "grep": true}

// ownerAccount returns a site owner's ids, refusing anything that is not one.
func ownerAccount(name string) (uid, gid int, home string, err error) {
	if !ValidSysUser(name) {
		return 0, 0, "", errors.New("invalid owner")
	}
	u, err := user.Lookup(name)
	if err != nil {
		return 0, 0, "", errors.New("no such owner")
	}
	uid, _ = strconv.Atoi(u.Uid)
	gid, _ = strconv.Atoi(u.Gid)
	home = WWWRoot + "/" + name
	if uid < 1000 || !ownerHome(name, u.HomeDir) {
		return 0, 0, "", errors.New("not a site owner")
	}
	return uid, gid, home, nil
}

func fsCommand(ctx context.Context, p FSParams) (*exec.Cmd, error) {
	uid, gid, home, err := ownerAccount(p.Owner)
	if err != nil {
		return nil, err
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	root, op, err := fileCommandArgs(home, p)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, exe, "fsop", root, string(op))
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C.UTF-8", "HOME=" + home}
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid), Groups: []uint32{uint32(gid)}}}
	return cmd, nil
}

func fileCommandArgs(home string, p FSParams) (string, []byte, error) {
	root := home + "/data"
	if p.Within != "" {
		if !ValidDataDir(p.Within) || !strings.HasPrefix(p.Within, "www/") {
			return "", nil, errors.New("invalid path")
		}
		if p.Op.Op == "usage" {
			// Include the shared folder in the scanner's no-follow component
			// walk instead of opening that path as the initial root.
			rel, err := fsop.Clean(p.Op.Path)
			if err != nil {
				return "", nil, err
			}
			p.Op.Path = path.Join(p.Within, rel)
		} else {
			root += "/" + p.Within
		}
	}
	op, err := json.Marshal(p.Op)
	return root, op, err
}

func fsError(stderr []byte, err error) error {
	msg := strings.TrimSpace(string(stderr))
	if msg == "" {
		msg = err.Error()
	}
	return errors.New(msg)
}

// handleFS runs a short operation and returns its JSON output.
func handleFS(ctx context.Context, params json.RawMessage) (any, error) {
	var p FSParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if !fsOps[p.Op.Op] {
		return nil, errors.New("unknown file operation")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	if p.Op.Op == "usage" {
		select {
		case ownerScans <- struct{}{}:
			defer func() { <-ownerScans }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	cmd, err := fsCommand(ctx, p)
	if err != nil {
		return nil, err
	}
	if p.Within != "" && (p.Op.Op == "trash" || p.Op.Op == "untrash") {
		return nil, errors.New("the trash is outside")
	}
	if p.Op.Op == "trash" && !KeptOwner(p.Owner) {
		// data/ is root's, so the owner cannot make the folder in it.
		uid, gid, home, err := ownerAccount(p.Owner)
		if err != nil {
			return nil, err
		}
		if err := ensureRealDir(home+"/data/"+fsop.TrashDir, uid, gid, 0o700); err != nil {
			return nil, err
		}
	}
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fsError(stderr.Bytes(), err)
	}
	if out.Len() == 0 {
		return map[string]bool{"ok": true}, nil
	}
	return json.RawMessage(bytes.TrimSpace(out.Bytes())), nil
}

// FSWriteParams saves a text file from the editor.
type FSWriteParams struct {
	Owner   string `json:"owner"`
	Within  string `json:"within,omitempty"`
	Path    string `json:"path"`
	Content string `json:"content"`
	Create  bool   `json:"create"`         // a new file: refuse to overwrite
	Dirs    bool   `json:"dirs,omitempty"` // make the folders of its path
}

func handleFSWrite(ctx context.Context, params json.RawMessage) (any, error) {
	var p FSWriteParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if len(p.Content) > fsop.MaxEdit {
		return nil, errors.New("file too large to edit")
	}
	cmd, err := fsCommand(ctx, FSParams{Owner: p.Owner, Within: p.Within, Op: fsop.Op{Op: "write", Path: p.Path, Overwrite: !p.Create, Dirs: p.Dirs}})
	if err != nil {
		return nil, err
	}
	cmd.Stdin = strings.NewReader(p.Content)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fsError(stderr.Bytes(), err)
	}
	return nil, nil
}

// ---------------------------------------------------------------- streams

// A stream action writes its own response line, then (for downloads) raw
// bytes; uploads send raw bytes after the request line.
type streamHandler func(ctx context.Context, params json.RawMessage, in io.Reader, out io.Writer) error

func writeResponse(w io.Writer, data any, err error) {
	resp := Response{OK: err == nil}
	if err != nil {
		resp.Error = err.Error()
	} else if data != nil {
		resp.Data, _ = json.Marshal(data)
	}
	b, _ := json.Marshal(resp)
	_, _ = w.Write(append(b, '\n'))
}

// streamFSUpload stores the request body as a file.
func streamFSUpload(ctx context.Context, params json.RawMessage, in io.Reader, out io.Writer) error {
	var p FSParams
	if err := decode(params, &p); err != nil {
		writeResponse(out, nil, err)
		return err
	}
	if p.Op.Size == nil || *p.Op.Size < 0 {
		err := errors.New("the upload size is missing")
		writeResponse(out, nil, err)
		return err
	}
	p.Op = fsop.Op{Op: "upload", Path: p.Op.Path, Overwrite: p.Op.Overwrite, Size: p.Op.Size}
	cmd, err := fsCommand(ctx, p)
	if err != nil {
		writeResponse(out, nil, err)
		return err
	}
	cmd.Stdin = in
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		err = fsError(stderr.Bytes(), err)
		writeResponse(out, nil, err)
		return err
	}
	writeResponse(out, nil, nil)
	return nil
}

// streamFSDownload answers with the file's details, then its bytes.
func streamFSDownload(ctx context.Context, params json.RawMessage, _ io.Reader, out io.Writer) error {
	var p FSParams
	if err := decode(params, &p); err != nil {
		writeResponse(out, nil, err)
		return err
	}
	st, err := handleFS(ctx, mustJSON(FSParams{Owner: p.Owner, Within: p.Within, Op: fsop.Op{Op: "stat", Path: p.Op.Path}}))
	if err != nil {
		writeResponse(out, nil, err)
		return err
	}
	var e fsop.Entry
	_ = json.Unmarshal(st.(json.RawMessage), &e)
	if e.Type != "file" {
		err := errors.New("not a regular file")
		writeResponse(out, nil, err)
		return err
	}
	cmd, err := fsCommand(ctx, FSParams{Owner: p.Owner, Within: p.Within, Op: fsop.Op{Op: "download", Path: p.Op.Path}})
	if err != nil {
		writeResponse(out, nil, err)
		return err
	}
	writeResponse(out, e, nil)
	bw := bufio.NewWriterSize(out, 256<<10)
	cmd.Stdout = bw
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("download: %w", err)
	}
	return bw.Flush()
}
