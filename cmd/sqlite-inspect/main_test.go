package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// runCaptured runs the CLI and captures stdout.
func runCaptured(t *testing.T, args []string) (int, string) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	code := run(args)
	_ = w.Close()
	os.Stdout = old
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, r); err != nil {
		t.Fatal(err)
	}
	return code, buf.String()
}

func TestCLIInfoAndTables(t *testing.T) {
	db := filepath.Join("..", "..", "testdata", "basic.db")
	if code, out := runCaptured(t, []string{"info", db}); code != 0 {
		t.Fatalf("info exited %d: %s", code, out)
	} else if !strings.Contains(out, "Page size") || !strings.Contains(out, "4096") {
		t.Errorf("info output missing page size:\n%s", out)
	}
	if code, out := runCaptured(t, []string{"tables", db}); code != 0 {
		t.Fatalf("tables exited %d: %s", code, out)
	} else if !strings.Contains(out, "users") || !strings.Contains(out, "5") {
		t.Errorf("tables output missing users/5:\n%s", out)
	}
}

func TestCLIDumpJSON(t *testing.T) {
	db := filepath.Join("..", "..", "testdata", "basic.db")
	code, out := runCaptured(t, []string{"dump", "--json", db, "users"})
	if code != 0 {
		t.Fatalf("dump --json exited %d: %s", code, out)
	}
	if !strings.Contains(out, "Ada Lovelace") || !strings.Contains(out, `"rowid": 1`) {
		t.Errorf("dump --json output unexpected:\n%s", out)
	}
}

func TestCLICheck(t *testing.T) {
	db := filepath.Join("..", "..", "testdata", "big.db")
	code, out := runCaptured(t, []string{"check", db})
	if code != 0 {
		t.Fatalf("check exited %d: %s", code, out)
	}
	if !strings.Contains(out, "OK") {
		t.Errorf("check output missing OK:\n%s", out)
	}
}

func TestCLIUsageErrors(t *testing.T) {
	if code, _ := runCaptured(t, []string{}); code == 0 {
		t.Error("no args should exit non-zero")
	}
	if code, _ := runCaptured(t, []string{"bogus", "x"}); code == 0 {
		t.Error("unknown command should exit non-zero")
	}
	if code, _ := runCaptured(t, []string{"dump", filepath.Join("..", "..", "testdata", "basic.db"), "nope"}); code == 0 {
		t.Error("missing table should exit non-zero")
	}
	if code, _ := runCaptured(t, []string{"info", "/nonexistent.db"}); code == 0 {
		t.Error("missing file should exit non-zero")
	}
}
