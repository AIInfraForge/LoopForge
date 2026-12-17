package runtime

import (
	"errors"
	"os"
	"syscall"

	"golang.org/x/sys/windows"
)

// A POSIX owner cannot be inferred from Windows mode bits. Keep features
// that require a private UID-owned cache or lock disabled without ACL checks.
func fileOwnerID(os.FileInfo) (uint32, bool) { return 0, false }

// Windows FileInfo has no POSIX ctime. Compare creation time alongside the
// file ID, size and last-write time. In-place changes preserving all of those
// fields are conservatively treated as stale artifacts.
func artifactChangeTime(info os.FileInfo) syscall.Filetime {
	return info.Sys().(*syscall.Win32FileAttributeData).CreationTime
}

func workspaceDirectoryID(workspace string) (uint64, uint64, error) {
	f, err := os.OpenFile(workspace, os.O_RDONLY|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return 0, 0, err
	}
	defer f.Close()
	info, err := runtimeFileInfo(f)
	if err != nil {
		return 0, 0, err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return 0, 0, errors.New("workspace is not a directory")
	}
	return uint64(info.VolumeSerialNumber), uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow), nil
}

func openCodexMetadata(path string) (*os.File, error) {
	return checkedRuntimeFile(os.OpenFile(path, os.O_RDONLY|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0))
}

func openCheckpointFile(base *os.Root, path string) (*os.File, error) {
	return checkedRuntimeFile(base.OpenFile(path, os.O_RDONLY|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0))
}

func openLockFile(path string, flag int, perm os.FileMode) (*os.File, error) {
	return checkedRuntimeFile(os.OpenFile(path, flag|windows.FILE_FLAG_OPEN_REPARSE_POINT, perm))
}

// Check the opened handle, not the name, to reject a replaced symlink or
// junction before reading metadata or taking a lock on the wrong file.
func runtimeFileInfo(f *os.File) (windows.ByHandleFileInformation, error) {
	var info windows.ByHandleFileInformation
	err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info)
	if err == nil && info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		err = errors.New("runtime file cannot be a reparse point")
	}
	return info, err
}

func checkedRuntimeFile(f *os.File, err error) (*os.File, error) {
	if err != nil {
		return nil, err
	}
	if _, err := runtimeFileInfo(f); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// Shared readers and exclusive writers use the same byte, including for
// empty lock files. The caller owns cancellation and retry timing.
func tryFileLock(f *os.File, mode fileLockMode) (bool, error) {
	flags := uint32(windows.LOCKFILE_FAIL_IMMEDIATELY)
	if mode == fileLockExclusive {
		flags |= windows.LOCKFILE_EXCLUSIVE_LOCK
	}
	err := windows.LockFileEx(windows.Handle(f.Fd()), flags, 0, 1, 0, &windows.Overlapped{})
	if err == windows.ERROR_LOCK_VIOLATION {
		return false, nil
	}
	return err == nil, err
}

func releaseFileLock(f *os.File) {
	_ = windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, &windows.Overlapped{})
}
