package agent

import (
	"bufio"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestReadLineLimit(t *testing.T) {
	r := bufio.NewReaderSize(strings.NewReader(strings.Repeat("a", 100)+"\nrest"), 16)
	line, err := readLine(r, 200)
	if err != nil || len(line) != 101 {
		t.Fatalf("line %d, err %v", len(line), err)
	}
	rest, _ := io.ReadAll(r)
	if string(rest) != "rest" {
		t.Fatalf("reader lost the stream after the line: %q", rest)
	}
	r = bufio.NewReaderSize(strings.NewReader(strings.Repeat("a", 1000)+"\n"), 16)
	if _, err := readLine(r, 200); !errors.Is(err, errLineTooLong) {
		t.Fatalf("want errLineTooLong, got %v", err)
	}
}

func TestDecodeStrict(t *testing.T) {
	var p struct {
		Name string `json:"name"`
	}
	if err := decode([]byte(`{"name":"a"}`), &p); err != nil || p.Name != "a" {
		t.Fatal(err)
	}
	if err := decode([]byte(`{"name":"a","extra":1}`), &p); err == nil {
		t.Fatal("unknown field accepted")
	}
	if err := decode([]byte(`{"name":"a"} {}`), &p); err == nil {
		t.Fatal("trailing data accepted")
	}
	if err := decode([]byte(`null`), &p); err != nil {
		t.Fatal("null params must stay valid:", err)
	}
}
