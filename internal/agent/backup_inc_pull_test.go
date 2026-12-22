package agent

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func TestUnpackFrom(t *testing.T) {
	var packed bytes.Buffer
	gz := gzip.NewWriter(&packed)
	data := strings.Repeat("some data ", 100000)
	_, _ = io.WriteString(gz, data)
	_ = gz.Close()
	give := func(b []byte, msg string, code int) func(context.Context, io.Writer) (string, int, error) {
		return func(_ context.Context, w io.Writer) (string, int, error) {
			_, err := w.Write(b)
			return msg, code, err
		}
	}
	ctx := context.Background()
	var out bytes.Buffer
	if err := unpackFrom(&out, copyAll, give(packed.Bytes(), "", 0), ctx); err != nil || out.String() != data {
		t.Fatal("whole", err)
	}
	if err := unpackFrom(io.Discard, copyAll, give(packed.Bytes(), "file changed", 1), ctx, 1); err != nil {
		t.Fatal("tar's exit 1", err)
	}
	if err := unpackFrom(io.Discard, copyAll, give(packed.Bytes(), "mysqldump: gone away", 2), ctx, 1); err == nil || !strings.Contains(err.Error(), "gone away") {
		t.Fatal("a dump that died passed", err)
	}
	if err := unpackFrom(io.Discard, copyAll, give(packed.Bytes()[:packed.Len()/2], "", 0), ctx); err == nil {
		t.Fatal("a cut stream passed")
	}
	if err := unpackFrom(io.Discard, copyAll, give(nil, "", 0), ctx); err == nil {
		t.Fatal("nothing at all passed")
	}
	// The reader here dies: the other side must not be waited for for ever.
	done := make(chan error, 1)
	go func() {
		done <- unpackFrom(deadWriter{}, copyAll, func(ctx context.Context, w io.Writer) (string, int, error) {
			_, _ = w.Write(packed.Bytes())
			<-ctx.Done()
			return "", -1, ctx.Err()
		}, ctx)
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "restic is gone") {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("hangs")
	}
}

type deadWriter struct{}

func (deadWriter) Write([]byte) (int, error) { return 0, errors.New("restic is gone") }

func TestPullDump(t *testing.T) {
	_, plain, _, _ := pullDump(BackupTarget{User: "root"}, "mysql", "shop", false)
	if strings.Contains(plain, "skip-dump-date") {
		t.Error("ordinary copies changed:", plain)
	}
	file, cmd, in, err := pullDump(BackupTarget{User: "x", DBUser: "u", DBPassword: "secret"}, "mysql", "shop", true)
	if err != nil || file != "pull-mysql-shop.sql.gz" || strings.Contains(cmd, "secret") || !strings.Contains(in, "secret") || !strings.Contains(cmd, "--skip-dump-date --databases") {
		t.Error(file, cmd, err)
	}
	if _, cmd, _, _ := pullDump(BackupTarget{User: "root"}, "pgsql", "app", true); !strings.Contains(cmd, "-Z0") || !strings.Contains(cmd, "pipefail") {
		t.Error(cmd)
	}
	if _, _, _, err := pullDump(BackupTarget{}, "mysql", "a;b", true); err == nil {
		t.Error("bad name passed")
	}
}

func TestLookPulled(t *testing.T) {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, n := range []string{"var/www/a", "var/www/b"} {
		_ = tw.WriteHeader(&tar.Header{Name: n, Size: 3, Mode: 0o644, Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte("abc"))
	}
	_ = tw.Close()
	var res IncTryResult
	if err := res.look("pull-dir-x-abc.tar.gz", bytes.NewReader(b.Bytes())); err != nil || res.Files != 2 {
		t.Error(res, err)
	}
	if err := (&IncTryResult{}).look("pull-dir-x-abc.tar.gz", bytes.NewReader(b.Bytes()[:514])); err == nil {
		t.Error("a cut archive passed")
	}
	if err := (&IncTryResult{}).look("pull-mysql-x.sql.gz", strings.NewReader("CREATE TABLE `a` (\n);\n")); err == nil {
		t.Error("a cut dump passed")
	}
	if err := (&IncTryResult{}).look("pull-pgsql-x.dump", strings.NewReader("PGDMP and more")); err != nil {
		t.Error(err)
	}
}
