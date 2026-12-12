package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"

	"sova/internal/agent"
)

// backupDecryptCmd opens an encrypted backup archive without the panel:
// sova backup-decrypt FILE.age [OUT]. The password comes from
// SOVA_BACKUP_PASSWORD or is asked on the terminal.
func backupDecryptCmd(args []string) error {
	if len(args) < 1 || len(args) > 2 {
		return errors.New("usage: sova backup-decrypt FILE.age [OUT]")
	}
	in := args[0]
	out := strings.TrimSuffix(in, ".age")
	if len(args) == 2 {
		out = args[1]
	}
	if out == in {
		out = in + ".plain"
	}
	pw := os.Getenv("SOVA_BACKUP_PASSWORD")
	if pw == "" {
		tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
		if err != nil {
			return errors.New("no terminal: set SOVA_BACKUP_PASSWORD")
		}
		defer tty.Close()
		fmt.Fprint(tty, "Backup password: ")
		b, err := term.ReadPassword(int(tty.Fd()))
		fmt.Fprintln(tty)
		if err != nil {
			return err
		}
		pw = string(b)
	}
	f, err := os.Open(in)
	if err != nil {
		return err
	}
	defer f.Close()
	r, err := agent.DecryptStream(bufio.NewReaderSize(f, 1<<20), pw)
	if err != nil {
		return err
	}
	if _, err := os.Stat(out); err == nil {
		return fmt.Errorf("%s already exists", out)
	}
	o, err := os.OpenFile(out+".part", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	bw := bufio.NewWriterSize(o, 1<<20)
	_, err = io.Copy(bw, r)
	if err == nil {
		err = bw.Flush()
	}
	if cerr := o.Close(); err == nil {
		err = cerr
	}
	// A hard link fails when the name is taken: a file that appeared
	// meanwhile is never replaced, unlike rename.
	if err == nil {
		if err = os.Link(out+".part", out); err != nil && os.IsExist(err) {
			err = fmt.Errorf("%s already exists", out)
		}
	}
	_ = os.Remove(out + ".part")
	if err != nil {
		return err
	}
	fmt.Println(out)
	return nil
}
