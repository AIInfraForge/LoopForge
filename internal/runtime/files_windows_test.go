package runtime

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"agentflow/internal/domain"
	"golang.org/x/sys/windows"
)

func TestWindowsRuntimeRejectsReparsePoints(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.WriteFile("target", []byte("target"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink("target", link); err != nil {
		if errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) {
			t.Skip("test user lacks the symlink privilege")
		}
		t.Fatal(err)
	}
	if file, err := openCodexMetadata(link); err == nil {
		file.Close()
		t.Error("followed metadata link")
	}
	if file, err := openCheckpointFile(root, "link"); err == nil {
		file.Close()
		t.Error("followed checkpoint link")
	}
	if file, err := openLockFile(link, os.O_RDWR|os.O_CREATE, 0o600); err == nil {
		file.Close()
		t.Error("followed lock link")
	}
}

func TestWindowsRuntimeUnsupportedLaunches(t *testing.T) {
	if err := configureProcessGroup(&exec.Cmd{}, true); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("process group: %v", err)
	}
	if _, err := ensureHostBrowser(t.Context(), t.TempDir(), "win"); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("host browser: %v", err)
	}
	pool := &TerminalPool{}
	if _, err := pool.Handle("", "", domain.WorkspaceTerminalRequest{Operation: "open"}, nil); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("terminal: %v", err)
	}
}
