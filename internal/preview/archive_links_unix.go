//go:build unix

package preview

import (
	"fmt"
	"os"
	"syscall"
)

func openArchiveFile(item fileEntry) (*os.File, error) { return os.Open(item.abs) }

func checkArchiveLinks(path string, info os.FileInfo) error {
	if info.IsDir() {
		return nil
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok && stat.Nlink > 1 {
		return fmt.Errorf("%w: hardlink %s", ErrUnsupportedEntry, path)
	}
	return nil
}
