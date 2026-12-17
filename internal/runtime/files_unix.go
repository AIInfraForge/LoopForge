//go:build unix

package runtime

import (
	"errors"
	"os"
	"syscall"
)

func fileOwnerID(info os.FileInfo) (uint32, bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return stat.Uid, true
}

func workspaceDirectoryID(workspace string) (uint64, uint64, error) {
	info, err := os.Stat(workspace)
	if err != nil {
		return 0, 0, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, errors.New("workspace filesystem identity unavailable")
	}
	return uint64(stat.Dev), uint64(stat.Ino), nil
}

func openCodexMetadata(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}

func openCheckpointFile(base *os.Root, path string) (*os.File, error) {
	return base.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}

func openLockFile(path string, flag int, perm os.FileMode) (*os.File, error) {
	return os.OpenFile(path, flag, perm)
}

func tryFileLock(f *os.File, mode fileLockMode) (bool, error) {
	op := syscall.LOCK_EX
	if mode == fileLockShared {
		op = syscall.LOCK_SH
	}
	err := syscall.Flock(int(f.Fd()), op|syscall.LOCK_NB)
	if err == syscall.EWOULDBLOCK || err == syscall.EAGAIN {
		return false, nil
	}
	return err == nil, err
}

func releaseFileLock(f *os.File) {
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
}
