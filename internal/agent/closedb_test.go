package agent

import (
	"reflect"
	"testing"
)

func TestGrantsOn(t *testing.T) {
	show := "GRANT USAGE ON *.* TO `shop`@`localhost` IDENTIFIED BY PASSWORD '*AB'\n" +
		"GRANT ALL PRIVILEGES ON `my\\_shop`.* TO `shop`@`localhost`\n" +
		"GRANT SELECT ON `other`.* TO `shop`@`localhost`\n" +
		"GRANT SELECT ON `my\\_shop`.`t` TO `shop`@`localhost`\n"
	want := []string{"GRANT ALL PRIVILEGES ON `my\\_shop`.* TO `shop`@`localhost`"}
	if got := grantsOn(show, `my\_shop`); !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	// The second try finds only what the first left; both are remembered.
	if got := mergeLines("A\n", []string{"B", "A"}); got != "A\nB\n" {
		t.Fatalf("%q", got)
	}
}
