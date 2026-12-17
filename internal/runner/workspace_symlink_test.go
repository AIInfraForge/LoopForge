package runner

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestRunnerWorkspaceReadRejectsIntermediateSymlink(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".git", "config"), []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".git", filepath.Join(root, "visible")); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlinks unavailable: %v", err)
		}
		t.Fatal(err)
	}
	if content, size, err := runnerReadWorkspaceFile(root, "visible/config"); err == nil || content != "" || size != 0 {
		t.Fatalf("preview through directory symlink returned size %d, error %v", size, err)
	}
}
