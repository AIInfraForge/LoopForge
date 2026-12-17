package runtime

import (
	"context"
	"os"
	"path/filepath"
	"time"
)

const sandboxLockDir = ".locks"

type fileLockMode uint8

const (
	fileLockShared fileLockMode = iota
	fileLockExclusive
)

func (m *Manager) lockPath(id string) string {
	return filepath.Join(m.root, sandboxLockDir, safeID(id)+".lock")
}

func (m *Manager) acquireLock(ctx context.Context, id string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Join(m.root, sandboxLockDir), 0o700); err != nil {
		return nil, err
	}
	f, err := openLockFile(m.lockPath(id), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := flockExclusive(ctx, f); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func flockExclusive(ctx context.Context, f *os.File) error {
	return flock(ctx, f, fileLockExclusive, 50*time.Millisecond)
}

func flock(ctx context.Context, f *os.File, mode fileLockMode, interval time.Duration) error {
	for {
		locked, err := tryFileLock(f, mode)
		if locked || err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
	}
}

func unlockFile(f *os.File) error {
	if f == nil {
		return nil
	}
	releaseFileLock(f)
	return f.Close()
}

func (m *Manager) workspaceInUse(name string) bool {
	if m == nil || name == "" || name == sandboxLockDir {
		return false
	}
	path := m.lockPath(name)
	f, err := openLockFile(path, os.O_RDWR, 0o600)
	if err != nil {
		return false
	}
	defer f.Close()
	locked, err := tryFileLock(f, fileLockExclusive)
	if err != nil || !locked {
		return true
	}
	releaseFileLock(f)
	return false
}

// TryLockSessionFile acquires a nonblocking exclusive lock on a shared
// conversation. A busy session returns (nil, false, nil). Only the owner
// receives a handle, which must be released with UnlockSessionFile.
func TryLockSessionFile(path string) (*os.File, bool, error) {
	file, err := openLockFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, NewConversationStateError("打开共享会话锁", filepath.Base(path), err)
	}
	locked, err := tryFileLock(file, fileLockExclusive)
	if err != nil || !locked {
		_ = file.Close()
		if err != nil {
			return nil, false, NewConversationStateError("获取共享会话锁", filepath.Base(path), err)
		}
		return nil, false, nil
	}
	return file, true, nil
}

// UnlockSessionFile releases a shared conversation lock and closes the file.
func UnlockSessionFile(file *os.File) error { return unlockFile(file) }
