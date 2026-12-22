package agent

import (
	"archive/tar"
	"bytes"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestTarFill(t *testing.T) {
	if _, err := exec.LookPath("tar"); err != nil {
		t.Skip("no tar")
	}
	src, out := t.TempDir(), t.TempDir()
	long := strings.Repeat("a long name ", 15)
	for name, size := range map[string]int{"empty": 0, "one": 1, "b511": 511, "b512": 512, "b513": 513, "імʼя 😀": 2000, long: 700, "zeros": 200000} {
		data := bytes.Repeat([]byte{byte(size%7 + 1)}, size)
		if err := os.WriteFile(src+"/"+name, data, 0o640); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.MkdirAll(src+"/dir/"+strings.Repeat("d", 120)+"/x", 0o750)
	_ = os.Symlink("one", src+"/link")
	_ = os.Symlink(strings.Repeat("t", 150), src+"/longlink")
	_ = os.Link(src+"/b513", src+"/hard")
	plain, err := exec.Command("tar", "--create", "--format=gnu", "--directory", src, ".").Output()
	if err != nil {
		t.Fatal(err)
	}
	var filled, again bytes.Buffer
	if err := tarFill(&filled, bytes.NewReader(plain)); err != nil {
		t.Fatal(err)
	}
	_ = tarFill(&again, bytes.NewReader(plain))
	if filled.Len() != len(plain) || !bytes.Equal(filled.Bytes(), again.Bytes()) {
		t.Fatal("the size changed, or it is not the same twice")
	}
	// No 64 zeros in a row but in the files themselves and at the end.
	body := filled.Bytes()[:bytes.LastIndexFunc(filled.Bytes(), func(r rune) bool { return r != 0 })]
	if i := bytes.Index(body, make([]byte, 64)); i >= 0 {
		t.Error("zeros left at", i, "in block", i/512, "byte", i%512)
	}
	// GNU tar and Go read the same out of both.
	list := func(b []byte) string {
		cmd := exec.Command("tar", "--list", "--verbose", "--full-time", "--numeric-owner")
		cmd.Stdin = bytes.NewReader(b)
		o, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatal(err, string(o))
		}
		return string(o)
	}
	if a, b := list(plain), list(filled.Bytes()); a != b {
		t.Fatalf("%s\n---\n%s", a, b)
	}
	a, b := tar.NewReader(bytes.NewReader(plain)), tar.NewReader(bytes.NewReader(filled.Bytes()))
	for {
		ha, ea := a.Next()
		hb, eb := b.Next()
		if ea != eb {
			t.Fatal(ea, eb)
		}
		if ea == io.EOF {
			break
		}
		if ha.Name != hb.Name || ha.Linkname != hb.Linkname || ha.Size != hb.Size || ha.Mode != hb.Mode || ha.Uname != hb.Uname || !ha.ModTime.Equal(hb.ModTime) {
			t.Error(ha, hb)
		}
	}
	cmd := exec.Command("tar", "--extract", "--directory", out)
	cmd.Stdin = bytes.NewReader(filled.Bytes())
	if o, err := cmd.CombinedOutput(); err != nil {
		t.Fatal(err, string(o))
	}
	if o, err := exec.Command("diff", "-r", "--no-dereference", src, out).CombinedOutput(); err != nil {
		t.Fatal(string(o))
	}
	// Damaged or cut: refused.
	if tarFill(io.Discard, bytes.NewReader(plain[:len(plain)/2])) == nil {
		t.Error("a cut archive passed")
	}
	bad := bytes.Clone(plain)
	bad[3]++
	if tarFill(io.Discard, bytes.NewReader(bad)) == nil {
		t.Error("a damaged header passed")
	}
	if tarFill(io.Discard, strings.NewReader("")) == nil {
		t.Error("nothing passed")
	}
}
