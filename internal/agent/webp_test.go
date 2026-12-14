package agent

import (
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWebPScript(t *testing.T) {
	if _, err := exec.LookPath("cwebp"); err != nil {
		t.Skip("no cwebp")
	}
	src, dst := t.TempDir(), t.TempDir()
	picture := func(name string) {
		t.Helper()
		m := image.NewRGBA(image.Rect(0, 0, 400, 300))
		for x := range 400 {
			for y := range 300 {
				m.Set(x, y, color.RGBA{uint8(x/2 + rand.Intn(30)), uint8(y/2 + rand.Intn(30)), uint8(x * y / 500), 255})
			}
		}
		path := filepath.Join(src, name)
		os.MkdirAll(filepath.Dir(path), 0o755)
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if strings.HasSuffix(strings.ToLower(name), "png") {
			png.Encode(f, m)
		} else {
			jpeg.Encode(f, m, &jpeg.Options{Quality: 95})
		}
	}
	run := func(limit, want string) {
		t.Helper()
		c := exec.Command("bash", "-s", "--", src, dst, limit)
		c.Stdin = strings.NewReader(webpScript)
		out, err := c.CombinedOutput()
		f := strings.Fields(string(out))
		if err != nil || len(f) != 3 || f[0]+" "+f[2] != want {
			t.Fatalf("%v %q, want %q", err, out, want)
		}
	}
	has := func(name string) bool { _, err := os.Stat(filepath.Join(dst, name)); return err == nil }
	picture("a b/photo 'x'.JPG")
	picture("logo.png")
	picture(".hidden/no.jpg")
	os.WriteFile(filepath.Join(src, "broken.jpg"), make([]byte, 9000), 0o644)
	run("0", "0 3")
	run("60", "2 0")
	if !has("a b/photo 'x'.JPG.webp") || !has("logo.png.webp") || !has("broken.jpg.webp.no") || has(".hidden") {
		t.Fatal("copies")
	}
	c := exec.Command("bash", "-s", "--", src, dst, "10")
	c.Stdin = strings.NewReader(webpListScript)
	out, err := c.CombinedOutput()
	list := parseWebPList(string(out))
	if err != nil || len(list) != 2 {
		t.Fatalf("list: %v %q", err, out)
	}
	for _, x := range list {
		if (x.Path != "a b/photo 'x'.JPG" && x.Path != "logo.png") || x.Now <= 0 || x.Was <= x.Now || time.Now().Unix()-x.At > 60 {
			t.Fatalf("list: %+v", x)
		}
	}
	// Replaced within the same second, and by one that kept the old date.
	logo := filepath.Join(src, "logo.png")
	day := time.Now().Add(-48 * time.Hour).Truncate(time.Second)
	for _, at := range []time.Duration{100, 900, 900} {
		picture("logo.png")
		os.Chtimes(logo, time.Time{}, day.Add(at*time.Millisecond))
		run("0", "1 1")
		run("60", "2 0")
		run("0", "2 0")
	}
	// Replaced by an older image, and one removed.
	old := time.Now().Add(-72 * time.Hour)
	os.Chtimes(filepath.Join(src, "logo.png"), old, old)
	os.Remove(filepath.Join(src, "a b/photo 'x'.JPG"))
	run("0", "0 1")
	if has("a b") {
		t.Fatal("a copy without its image")
	}
	run("60", "1 0")
}
