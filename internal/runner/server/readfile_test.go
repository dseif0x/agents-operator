package server

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadFileRelative(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "report.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	c := &Chat{Roots: []string{ws}}
	f, err := c.readFileMax("report.txt", 25<<20)
	if err != nil || f.Name != "report.txt" || string(f.Data) != "hello" || f.ContentType != "text/plain; charset=utf-8" {
		t.Fatalf("file = %+v, %v", f, err)
	}
	if _, err := c.readFileMax("../outside.txt", 25<<20); err == nil {
		t.Fatal("a file outside the workspace was read")
	}

	// An agent that runs in a repository names files from there; the
	// workspace above it stays the limit.
	repo := filepath.Join(ws, "app")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "notes.txt"), []byte("from the repo"), 0o644); err != nil {
		t.Fatal(err)
	}
	c = &Chat{Dir: repo, Roots: []string{ws}}
	if f, err := c.readFileMax("notes.txt", 25<<20); err != nil || string(f.Data) != "from the repo" {
		t.Fatalf("file = %+v, %v", f, err)
	}
	if f, err := c.readFileMax("../report.txt", 25<<20); err != nil || string(f.Data) != "hello" {
		t.Fatalf("file = %+v, %v", f, err)
	}
	if _, err := c.readFileMax("../../outside.txt", 25<<20); err == nil {
		t.Fatal("a file outside the workspace was read")
	}
}
