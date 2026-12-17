package httpapi

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestWorkspaceReadRejectsIntermediateSymlink(t *testing.T) {
	root := t.TempDir()
	private := filepath.Join(root, ".agentflow", "private-home")
	if err := os.MkdirAll(private, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(private, "token.txt"), []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(root, "src")
	if err := os.Mkdir(src, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", ".agentflow", "private-home"), filepath.Join(src, "visible")); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlinks unavailable: %v", err)
		}
		t.Fatal(err)
	}
	if content, size, err := readWorkspaceFile(root, "src/visible/token.txt"); err == nil || content != "" || size != 0 {
		t.Fatalf("preview through directory symlink returned size %d, error %v", size, err)
	}

	// The configured root may itself be a symlink.
	linkedRoot := filepath.Join(t.TempDir(), "workspace")
	if err := os.Symlink(root, linkedRoot); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "public.txt"), []byte("public"), 0600); err != nil {
		t.Fatal(err)
	}
	if content, size, err := readWorkspaceFile(linkedRoot, "src/public.txt"); err != nil || content != "public" || size != 6 {
		t.Fatalf("normal preview returned size %d, error %v", size, err)
	}
	if _, _, err := readWorkspaceFile(linkedRoot, "src/missing.txt"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing preview returned %v", err)
	}
}
