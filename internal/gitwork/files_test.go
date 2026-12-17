package gitwork

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestRepositoryCacheLockContentionAndRelease(t *testing.T) {
	dir := RepositoryCachePath(t.TempDir(), "app")
	unlock, err := lockRepositoryCache(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	timed, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	second, err := lockRepositoryCache(timed, dir)
	unlock()
	if err == nil {
		second()
		t.Fatal("second handle acquired the held cache lock")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("lock contention: %v", err)
	}
	retry, stop := context.WithTimeout(t.Context(), 2*time.Second)
	defer stop()
	unlock, err = lockRepositoryCache(retry, dir)
	if err != nil {
		t.Fatalf("reacquire after release: %v", err)
	}
	unlock()
}

func TestReviewHEADUsesGitPathSyntax(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	ref := "refs/heads/topic/test"
	oid := strings.Repeat("a", 40)
	if err := root.MkdirAll(filepath.Dir(filepath.FromSlash(ref)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(filepath.FromSlash(ref), []byte(oid+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeHead := func(name string) {
		t.Helper()
		if err := root.WriteFile("HEAD", []byte("ref: "+name+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeHead(ref)
	if got, err := reviewHEAD(root, ".", "."); err != nil || got != oid {
		t.Fatalf("symbolic HEAD = %q, %v", got, err)
	}
	for _, invalid := range []string{"refs/heads/../heads/topic/test", "refs/heads/topic\\test", "refs/heads//topic/test"} {
		writeHead(invalid)
		if _, err := reviewHEAD(root, ".", "."); err == nil {
			t.Fatalf("accepted malformed ref %q", invalid)
		}
	}
}

func TestGitFilesRejectLinksOutsideWorkspace(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	source := filepath.Join(outside, "object")
	if err := os.WriteFile(source, []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"object": source, "objects": outside, "app.git.lock": source} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("symlink privilege unavailable: %v", err)
			}
			t.Fatal(err)
		}
	}
	if _, err := readReviewObjectDir(root, "objects"); err == nil {
		t.Fatal("listed an external directory")
	}
	for _, name := range []string{"object", filepath.Join("objects", "object")} {
		if _, err := readMetadataFile(root, name, 8); err == nil {
			t.Fatalf("read external metadata through %q", name)
		}
		budget := int64(8)
		if err := snapshotReviewObject(root, name, filepath.Join(dir, "copy"), &budget); err == nil {
			t.Fatalf("copied external object through %q", name)
		}
	}
	if unlock, err := lockRepositoryCache(t.Context(), RepositoryCachePath(dir, "app")); err == nil {
		unlock()
		t.Fatal("locked an external file")
	}
}
