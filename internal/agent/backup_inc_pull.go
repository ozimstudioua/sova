package agent

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// Incremental copies of another server. It is read whole each time, as for an
// ordinary copy, and the repository here keeps what is new. That server knows
// nothing of the repository: whoever breaks into it cannot reach the copies.

type IncPullParams struct {
	IncRepo
	Source   BackupTarget `json:"source"`
	Path     string       `json:"path,omitempty"` // a folder, or:
	Excludes []string     `json:"excludes,omitempty"`
	Engine   string       `json:"engine,omitempty"`
	Name     string       `json:"name,omitempty"`
}

func handleIncPullPath(ctx context.Context, params json.RawMessage) (any, error) {
	var p IncPullParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	cmd, err := pullTar(p.Source, p.Path, p.Excludes, "--format=gnu")
	if err != nil {
		return nil, err
	}
	// Exit 1: files changed while read; the archive is still good.
	return incPull(ctx, p, pullFile(p.Path), cmd, "", tarFill, 1)
}

func handleIncPullDB(ctx context.Context, params json.RawMessage) (any, error) {
	var p IncPullParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	// Without the date, and packed only for the way: a packed dump is
	// different all through after any change.
	file, cmd, in, err := pullDump(p.Source, p.Engine, p.Name, true)
	if err != nil {
		return nil, err
	}
	return incPull(ctx, p, file, cmd, in, copyAll)
}

// incPull copies what cmd gives, packed with gzip, on the other server.
func incPull(ctx context.Context, p IncPullParams, file, cmd, stdin string, pass passer, okCodes ...int) (any, error) {
	feed := func(w io.Writer) error {
		c, err := sshDial(ctx, p.Source)
		if err != nil {
			return err
		}
		defer c.Close()
		return unpackFrom(w, pass, func(ctx context.Context, out io.Writer) (string, int, error) {
			return remoteRunIn(ctx, c, cmd, stdin, out)
		}, ctx, okCodes...)
	}
	return incCopy(ctx, p.IncRepo, file, incRun{args: []string{"--stdin", "--stdin-filename", incDumpFile}, feed: feed})
}

// passer writes on what it reads, to the end.
type passer func(w io.Writer, r io.Reader) error

func copyAll(w io.Writer, r io.Reader) error {
	_, err := io.Copy(w, r)
	return err
}

// unpackFrom writes to w what run gives packed. It fails unless run ended
// well and the packed stream came to its end.
func unpackFrom(w io.Writer, pass passer, run func(context.Context, io.Writer) (string, int, error), ctx context.Context, okCodes ...int) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	pr, pw := io.Pipe()
	unpacked := make(chan error, 1)
	go func() {
		err := func() error {
			gz, err := gzip.NewReader(bufio.NewReaderSize(pr, 1<<20))
			if err != nil {
				return err
			}
			return pass(w, gz)
		}()
		pr.CloseWithError(err)
		if err != nil {
			cancel() // the other side would wait for a reader for ever
		}
		unpacked <- err
	}()
	msg, code, err := run(ctx, pw)
	_ = pw.CloseWithError(err)
	uerr := <-unpacked
	ok := code == 0
	for _, x := range okCodes {
		ok = ok || code == x
	}
	switch {
	case code > 0 && !ok: // why it stopped is told by itself, not by the cut stream
		return fmt.Errorf("exit %d: %s", code, firstLine(msg))
	case err != nil && !errors.Is(err, context.Canceled):
		return err
	case uerr != nil:
		return fmt.Errorf("the data came incomplete: %w", uerr)
	}
	return err
}
