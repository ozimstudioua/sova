package agent

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"syscall"
	"time"
)

type DBExportParams struct {
	Engine string `json:"engine"`
	Name   string `json:"name"`
}

// streamDBExport sends a database as a gzipped SQL dump, made while it is
// sent: nothing is kept on the disk. The bytes go in frames (frames.go).
func streamDBExport(ctx context.Context, params json.RawMessage, _ io.Reader, out io.Writer) error {
	sent := false
	err := dbExport(ctx, params, out, &sent)
	if err != nil && !sent {
		writeResponse(out, nil, err)
	}
	return err
}

func dbExport(ctx context.Context, params json.RawMessage, out io.Writer, sent *bool) error {
	var p DBExportParams
	if err := decode(params, &p); err != nil {
		return err
	}
	if !ValidEngine(p.Engine) || !ValidDBName(p.Name) {
		return errors.New("invalid database")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if here, err := dbExists(ctx, p.Engine, p.Name); err != nil {
		return err
	} else if !here {
		return errors.New("the database does not exist")
	}
	var dump *exec.Cmd
	if p.Engine == "mysql" {
		dump = mysqlDumper(ctx, p.Name, "--events", "--no-tablespaces")
	} else {
		// Without owners and grants it loads under any user.
		dump = exec.CommandContext(ctx, "runuser", "-u", "postgres", "--", "pg_dump", "--format=plain", "--no-owner", "--no-privileges", "--", p.Name)
		dump.Dir = "/"
	}
	// Stopped as a whole group: pg_dump is a child of runuser, and one left
	// behind would hold on to the database.
	dump.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	dump.Cancel = func() error { return syscall.Kill(-dump.Process.Pid, syscall.SIGKILL) }
	dump.WaitDelay = 10 * time.Second
	stderr := &tailBuffer{max: 4 << 10}
	dump.Stderr = stderr
	pipe, err := dump.StdoutPipe()
	if err != nil {
		return err
	}
	if err := dump.Start(); err != nil {
		return err
	}
	failed := func(err error) error {
		cancel()
		_ = dump.Wait()
		return err
	}
	r := bufio.NewReaderSize(pipe, 256<<10)
	// Nothing at all: it failed at once, and can still be said so.
	head, err := r.Peek(1)
	if len(head) == 0 {
		if werr := dump.Wait(); werr != nil || err != nil {
			return fmt.Errorf("dump: %s", stderr.String())
		}
	}
	// MariaDB's first line is a command older clients stumble over.
	if b, _ := r.Peek(64); bytes.HasPrefix(b, []byte(`/*M!999999\-`)) {
		if _, err := r.ReadBytes('\n'); err != nil {
			return failed(err)
		}
	}
	writeResponse(out, nil, nil)
	*sent = true
	fw := frameWriter{out}
	bw := bufio.NewWriterSize(fw, frameMax)
	gz := gzip.NewWriter(bw)
	if _, err := io.Copy(gz, r); err != nil {
		return failed(err)
	}
	if err := dump.Wait(); err != nil {
		return fmt.Errorf("dump: %v: %s", err, stderr.String()) // no end: the panel breaks off too
	}
	if err := gz.Close(); err != nil {
		return err
	}
	if err := bw.Flush(); err != nil {
		return err
	}
	return fw.Close()
}
