package harness_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crqch/rodent/internal/harness"
)

func TestPrepareWorkspaceCopiesAndIsolates(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "fixture")
	if err := os.MkdirAll(filepath.Join(src, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "sub", "b.txt"), []byte("nested"), 0o644); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(root, "runs")

	got, err := harness.PrepareWorkspace(true, src, outDir, "run-1")
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	want := filepath.Join(outDir, "workspaces", "run-1", "workspace")
	absWant, _ := filepath.Abs(want)
	if got != absWant {
		t.Fatalf("workspace = %q, want %q", got, absWant)
	}
	data, err := os.ReadFile(filepath.Join(got, "sub", "b.txt"))
	if err != nil || string(data) != "nested" {
		t.Fatalf("copied nested file = %q err=%v", data, err)
	}
	// Mutating the copy must not modify the fixture.
	if err := os.WriteFile(filepath.Join(got, "a.txt"), []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	orig, _ := os.ReadFile(filepath.Join(src, "a.txt"))
	if string(orig) != "original" {
		t.Fatalf("fixture was modified: %q", orig)
	}
	// Same run id cannot be prepared twice.
	if _, err := harness.PrepareWorkspace(true, src, outDir, "run-1"); err == nil {
		t.Fatal("expected error preparing duplicate workspace")
	}
	// Non-ephemeral returns the source unchanged.
	same, err := harness.PrepareWorkspace(false, src, outDir, "run-2")
	if err != nil || same != src {
		t.Fatalf("non-ephemeral = %q err=%v", same, err)
	}
	// Ephemeral without a source errors.
	if _, err := harness.PrepareWorkspace(true, "", outDir, "run-3"); err == nil {
		t.Fatal("expected error for missing source")
	}
}

func TestPrepareWorkspaceRejectsSymlinks(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "fixture")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "outside.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(src, "link.txt")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	_, err := harness.PrepareWorkspace(true, src, filepath.Join(root, "runs"), "run-symlink")
	if err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected symlink rejection, got %v", err)
	}
}

func TestPrepareWorkspaceResolvesSymlinkedSource(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "real-fixture")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(real, "file.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "fixture-link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	ws, err := harness.PrepareWorkspace(true, link, filepath.Join(root, "runs"), "run-link")
	if err != nil {
		t.Fatalf("prepare from symlinked workspace: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(ws, "file.txt"))
	if err != nil || string(data) != "hello" {
		t.Fatalf("copied file = %q err=%v", data, err)
	}
}
