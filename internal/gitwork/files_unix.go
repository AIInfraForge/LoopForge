//go:build unix

package gitwork

import (
	"os"
	"runtime"
	"strconv"

	"golang.org/x/sys/unix"
)

func openRepositoryCacheLock(name string) (*os.File, error) {
	// Separate creation from reopening to avoid O_CREAT|O_NOFOLLOW racing
	// another creator on macOS.
	const flags = os.O_RDWR | unix.O_NOFOLLOW
	f, err := os.OpenFile(name, flags|os.O_CREATE|os.O_EXCL, 0o600)
	if os.IsExist(err) {
		return os.OpenFile(name, flags, 0)
	}
	return f, err
}

func tryRepositoryCacheLock(f *os.File) (bool, error) {
	err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if err == unix.EWOULDBLOCK || err == unix.EAGAIN {
		return false, nil
	}
	return err == nil, err
}

func unlockRepositoryCache(f *os.File) {
	_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
}

func openGitMetadata(workspace *os.Root, name string) (*os.File, error) {
	return workspace.OpenFile(name, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
}

func tryLinkReviewObject(file *os.File, target string) bool {
	if runtime.GOOS != "linux" {
		return false
	}
	fdPath := "/proc/self/fd/" + strconv.FormatUint(uint64(file.Fd()), 10)
	return unix.Linkat(unix.AT_FDCWD, fdPath, unix.AT_FDCWD, target, unix.AT_SYMLINK_FOLLOW) == nil
}
