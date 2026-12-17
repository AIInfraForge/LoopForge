package gitwork

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsGitMetadataPaths(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if RepositoryCachePath(dir, "NUL") != "" {
		t.Fatal("accepted a Windows device name")
	}
	if err := root.WriteFile("gitdir", []byte("/workspace/repo/.git"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := recordedWorkspacePath(root, "gitdir", ""); err != nil || got != filepath.Join("repo", ".git") {
		t.Fatalf("mounted checkout = %q, %v", got, err)
	}
	if _, err := readMetadataFile(root, "gitdir::$DATA", 256); err == nil {
		t.Fatal("read NTFS stream metadata")
	}
}

func TestWindowsGitRejectsLocalReparsePoints(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.WriteFile("source", []byte("oid"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A relative link contained within root would normally be followed.
	if err := os.Symlink("source", filepath.Join(dir, "HEAD")); err != nil {
		if errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) {
			t.Skip("test user lacks the symlink privilege")
		}
		t.Fatal(err)
	}
	if _, err := readMetadataFile(root, "HEAD", 80); err == nil {
		t.Fatal("followed a workspace-local reparse point")
	}
}
