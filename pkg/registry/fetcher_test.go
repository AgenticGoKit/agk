package registry

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalFetcher_CopiesRegularTree(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src")
	if err := os.MkdirAll(filepath.Join(src, "sub"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "sub", "a.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	dest := filepath.Join(root, "dest")
	if err := (&LocalFetcher{}).Fetch(context.Background(), src, "", dest); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(dest, "sub", "a.txt"))
	if err != nil || string(b) != "hello" {
		t.Fatalf("copied file = %q, %v", b, err)
	}
}

// Caches written by vulnerable versions (~/.agk/templates) must not be reused.
func TestNewCacheManager_DefaultDirIsVersioned(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // os.UserHomeDir on Windows

	cm, err := NewCacheManager("")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, ".agk", DefaultCacheDirName); cm.BaseDir != want {
		t.Fatalf("BaseDir = %q, want %q", cm.BaseDir, want)
	}
	if DefaultCacheDirName == "templates" {
		t.Fatal("default cache dir must differ from the pre-fix ~/.agk/templates")
	}
}

// Regression test for GHSA-q9vx-7r85-wr99: a symlink in a local template must
// not be dereferenced into the cache.
func TestLocalFetcher_RejectsSymlink(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "outside-secret"), []byte("TOP-SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(root, "src")
	if err := os.MkdirAll(src, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "outside-secret"), filepath.Join(src, "notes.txt")); err != nil {
		t.Skipf("cannot create symlinks on this platform: %v", err)
	}

	dest := filepath.Join(root, "dest")
	err := (&LocalFetcher{}).Fetch(context.Background(), src, "", dest)
	if err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("Fetch error = %v, want a symlink rejection", err)
	}
	if b, err := os.ReadFile(filepath.Join(dest, "notes.txt")); err == nil {
		t.Fatalf("symlink target was copied into the cache: %q", b)
	}
}
