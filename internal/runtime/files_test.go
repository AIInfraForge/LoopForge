package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestRuntimeFileLockModes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shared.lock")
	open := func() *os.File {
		t.Helper()
		f, err := openLockFile(path, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return f
	}
	reader1, reader2, writer := open(), open(), open()
	for _, f := range []*os.File{reader1, reader2} {
		if locked, err := tryFileLock(f, fileLockShared); err != nil || !locked {
			t.Fatalf("shared reader: locked=%v err=%v", locked, err)
		}
	}
	releaseFileLock(reader1)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := flockExclusive(ctx, writer); !errors.Is(err, context.Canceled) {
		t.Fatalf("exclusive waiter must respect cancellation while a reader holds the lock: %v", err)
	}
	releaseFileLock(reader2)
	if locked, err := tryFileLock(writer, fileLockExclusive); err != nil || !locked {
		t.Fatalf("writer after release: locked=%v err=%v", locked, err)
	}
	if locked, err := tryFileLock(reader1, fileLockShared); err != nil || locked {
		t.Fatalf("reader while writer holds lock: locked=%v err=%v", locked, err)
	}
	releaseFileLock(writer)
}

func TestSessionFileLockBusyAndReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.lock")
	first, locked, err := TryLockSessionFile(path)
	if err != nil || !locked || first == nil {
		t.Fatalf("initial session lock: locked=%v err=%v", locked, err)
	}
	second, locked, err := TryLockSessionFile(path)
	if closeErr := UnlockSessionFile(first); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil || locked || second != nil {
		_ = UnlockSessionFile(second)
		t.Fatalf("busy session lock: locked=%v err=%v", locked, err)
	}
	next, locked, err := TryLockSessionFile(path)
	if err != nil || !locked || next == nil {
		t.Fatalf("released session lock: locked=%v err=%v", locked, err)
	}
	if err := UnlockSessionFile(next); err != nil {
		t.Fatal(err)
	}
}
