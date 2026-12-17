package preview

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/windows"
)

func checkArchiveLinks(path string, info os.FileInfo) error {
	attrs, ok := info.Sys().(*syscall.Win32FileAttributeData)
	if !ok || attrs.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("%w: reparse point %s", ErrUnsupportedEntry, path)
	}
	if info.IsDir() {
		return nil
	}
	// Directory listings do not include a link count on Windows.
	f, err := openArchiveFile(fileEntry{abs: path})
	if err != nil {
		return err
	}
	return f.Close()
}

// Recheck the actual input handle in case a file was swapped after the walk.
// os.Root also keeps a replaced parent from redirecting reads outside the workspace.
func openArchiveFile(item fileEntry) (*os.File, error) {
	workspace := item.workspace
	if workspace == "" {
		workspace = filepath.Dir(item.abs)
	}
	name, err := filepath.Rel(workspace, item.abs)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.OpenFile(name, os.O_RDONLY|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info); err != nil {
		f.Close()
		return nil, err
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != 0 || info.NumberOfLinks != 1 {
		f.Close()
		return nil, fmt.Errorf("%w: expected a single-link regular file %s", ErrUnsupportedEntry, item.abs)
	}
	return f, nil
}
