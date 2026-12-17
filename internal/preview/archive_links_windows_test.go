package preview

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestWindowsArchiveRejectsNewHardlinkAfterWalk(t *testing.T) {
	workspace := t.TempDir()
	root := filepath.Join(workspace, "dist")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	index := filepath.Join(root, "index.html")
	if err := os.WriteFile(index, []byte("html"), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, _, err := collectRegularFiles(workspace, root, Limits{})
	if err != nil || len(entries) != 1 {
		t.Fatalf("walk: %v, %v", entries, err)
	}
	if err := os.Link(index, filepath.Join(workspace, "second")); err != nil {
		t.Fatal(err)
	}
	if f, err := openArchiveFile(entries[0]); !errors.Is(err, ErrUnsupportedEntry) {
		if f != nil {
			f.Close()
		}
		t.Fatalf("hardlink after walk: %v", err)
	}
	if _, _, err := collectRegularFiles(workspace, root, Limits{}); !errors.Is(err, ErrUnsupportedEntry) {
		t.Fatalf("hardlink during walk: %v", err)
	}
}
