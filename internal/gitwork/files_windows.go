package gitwork

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

func openRepositoryCacheLock(name string) (*os.File, error) {
	return checkGitHandle(os.OpenFile(name, os.O_CREATE|os.O_RDWR|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0o600))
}

// Lock the first byte even when the lock file is empty. Never block here:
// lockRepositoryCache owns the polling interval and cancellation deadline.
func tryRepositoryCacheLock(f *os.File) (bool, error) {
	err := windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{})
	if err == windows.ERROR_LOCK_VIOLATION {
		return false, nil
	}
	return err == nil, err
}

func unlockRepositoryCache(f *os.File) {
	_ = windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, &windows.Overlapped{})
}

func openGitMetadata(workspace *os.Root, name string) (*os.File, error) {
	return checkGitHandle(workspace.OpenFile(name, os.O_RDONLY|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0))
}

// os.Root confines parent traversal. Open the leaf itself and check its
// handle before reading, listing or locking it, even for in-root junctions.
func checkGitHandle(f *os.File, err error) (*os.File, error) {
	if err != nil {
		return nil, err
	}
	var info windows.ByHandleFileInformation
	if err = windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info); err != nil {
		f.Close()
		return nil, err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		f.Close()
		return nil, errors.New("Git metadata cannot be a reparse point")
	}
	return f, nil
}

// CreateHardLink would resolve the untrusted source path again. Use the
// bounded copy from the validated handle instead.
func tryLinkReviewObject(*os.File, string) bool { return false }
