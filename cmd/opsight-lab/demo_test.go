package main

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestCastIsAValidAsciicast(t *testing.T) {
	path := filepath.Join(t.TempDir(), "demo.cast")
	c, err := newCast(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write([]byte("hello\nworld\n")); err != nil {
		t.Fatal(err)
	}
	_ = c.file.Close()

	f, err := os.Open(path) //nolint:gosec // path created by the test
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	lines := bufio.NewScanner(f)
	lines.Scan()
	var header struct{ Version, Width, Height int }
	if err := json.Unmarshal(lines.Bytes(), &header); err != nil || header.Version != 2 || header.Width == 0 || header.Height == 0 {
		t.Fatalf("header = %s (%v)", lines.Bytes(), err)
	}
	lines.Scan()
	var event []any
	if err := json.Unmarshal(lines.Bytes(), &event); err != nil || len(event) != 3 || event[1] != "o" || event[2] != "hello\r\nworld\r\n" {
		t.Fatalf("event = %s (%v)", lines.Bytes(), err)
	}
}
