package agent

import (
	"reflect"
	"strings"
	"testing"
)

func TestReadClamScan(t *testing.T) {
	out := `/var/www/o/data/www/a.com/index.php: OK
/var/www/o/data/www/a.com/x: y.php: Php.Webshell-1 FOUND
/var/www/o/data/www/a.com/x: y.php: Php.Webshell-1 FOUND
/etc/passwd: Fake FOUND
/var/www/o/data/../../other/data/a: Fake FOUND
Scanned files: 99
/var/www/o/data/www/a.com/b.txt: Empty file

----------- SCAN SUMMARY -----------
Known viruses: 3627860
Scanned files: 3
Infected files: 1
`
	n := 0
	res, whole := readClamScan(strings.NewReader(out), "/var/www/o/data", func() { n++ })
	if !whole || res.Files != 3 || n != 6 || !reflect.DeepEqual(res.Hits, []VirusHit{{"www/a.com/x: y.php", "Php.Webshell-1"}}) {
		t.Error(res, whole, n)
	}
	if _, whole := readClamScan(strings.NewReader(out[:300]), "/var/www/o/data", func() {}); whole {
		t.Error("a cut off check passes for a whole one")
	}
}
