//go:build !windows

package feishubox

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
)

func nativeCheck() error { return probe("native") }

// Require root-owned system launchers. Linux can also use a read-only CLI
// installed by the daemon user because nativeRun seals and rehashes a
// private snapshot. On macOS require administrator ownership throughout.
func trustedUnixPath(path string, allowServiceOwner bool) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errBinary
	}
	for current := path; ; current = filepath.Dir(current) {
		stat, err := os.Lstat(current)
		if err != nil {
			return errBinary
		}
		st, ok := stat.Sys().(*syscall.Stat_t)
		if !ok || st.Uid != 0 && (!allowServiceOwner || int(st.Uid) != os.Geteuid()) {
			return errBinary
		}
		mode := stat.Mode()
		// A sticky, root-owned temp parent cannot replace a child owned by
		// the service. The child's own permissions are checked separately.
		sticky := mode.IsDir() && st.Uid == 0 && mode&os.ModeSticky != 0
		if (current != path && !mode.IsDir()) || mode&os.ModeSymlink != 0 || (!sticky && mode.Perm()&0022 != 0) {
			return errBinary
		}
		if current == path && (!mode.IsRegular() || mode.Perm()&0111 == 0 || mode&(os.ModeSetgid|os.ModeSetuid) != 0 || allowServiceOwner && mode.Perm()&0222 != 0) {
			return errBinary
		}
		if current == filepath.Dir(current) {
			break
		}
	}
	return nil
}

func dockerBinary() (string, error) {
	paths := []string{"/usr/bin/docker", "/usr/local/bin/docker"}
	if runtime.GOOS == "darwin" {
		paths = []string{"/Applications/Docker.app/Contents/Resources/bin/docker", "/usr/local/bin/docker"}
	}
	for _, path := range paths {
		if trustedUnixPath(path, false) == nil {
			return path, nil
		}
	}
	return "", errors.New("未安装可信的 Docker 客户端")
}
