package runtime

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// OpenWorkspacePreviewFile opens a policy-checked, slash-separated path.
// The configured root may itself be a link. Below it, pin each directory
// and verify its identity before descending so a link cannot redirect a
// preview to a hidden subtree between the check and the open.
func OpenWorkspacePreviewFile(root, rel string) (*os.File, os.FileInfo, error) {
	base, err := os.OpenRoot(root)
	if err != nil {
		return nil, nil, err
	}
	defer func() { base.Close() }()

	for {
		part, rest, more := strings.Cut(rel, "/")
		if part == "" || part == "." || part == ".." || filepath.Base(part) != part {
			return nil, nil, errors.New("invalid workspace path")
		}
		expected, err := base.Lstat(part)
		if err != nil {
			return nil, nil, err
		}
		if expected.Mode()&os.ModeSymlink != 0 {
			return nil, nil, errors.New("symbolic links are not accessible")
		}
		if !more {
			if !expected.Mode().IsRegular() {
				return nil, nil, errors.New("workspace path is not a regular file")
			}
			file, err := openCheckpointFile(base, part)
			if err != nil {
				return nil, nil, err
			}
			info, err := file.Stat()
			if err == nil && !os.SameFile(expected, info) {
				err = errors.New("workspace path changed while opening")
			}
			if err != nil {
				file.Close()
				return nil, nil, err
			}
			return file, info, nil
		}
		next, err := base.OpenRoot(part)
		if err != nil {
			return nil, nil, err
		}
		base.Close()
		base = next
		info, err := base.Stat(".")
		if err != nil {
			return nil, nil, err
		}
		if !os.SameFile(expected, info) {
			return nil, nil, errors.New("workspace path changed while opening")
		}
		rel = rest
	}
}
