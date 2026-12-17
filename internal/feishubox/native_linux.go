package feishubox

import (
	"context"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// bwrap only sees the sealed, reverified bytes. It never reopens a path
// supplied by the deployment or bind-mounts a directory from the host.
func nativeRun(ctx context.Context, binary string, input []byte) ([]byte, error) {
	const launcher = "/usr/bin/bwrap"
	if trustedUnixPath(launcher, false) != nil {
		return nil, errNative
	}
	if trustedUnixPath(binary, true) != nil {
		return nil, errBinary
	}
	srcFD, err := unix.Open(binary, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, errBinary
	}
	source := os.NewFile(uintptr(srcFD), binary)
	defer source.Close()
	if st, err := source.Stat(); err != nil || !st.Mode().IsRegular() || st.Size() > maxBinary {
		return nil, errBinary
	}
	fd, err := unix.MemfdCreate("loopforge-lark", unix.MFD_ALLOW_SEALING|unix.MFD_CLOEXEC)
	if err != nil {
		return nil, errExecution
	}
	snapshot := os.NewFile(uintptr(fd), "lark-cli")
	defer snapshot.Close()
	if n, err := io.Copy(snapshot, io.LimitReader(source, maxBinary+1)); err != nil || n > maxBinary {
		return nil, errBinary
	}
	if _, err := unix.FcntlInt(snapshot.Fd(), unix.F_ADD_SEALS, unix.F_SEAL_SEAL|unix.F_SEAL_WRITE|unix.F_SEAL_GROW|unix.F_SEAL_SHRINK); err != nil {
		return nil, errExecution
	}
	if verifyCLIHash(io.NewSectionReader(snapshot, 0, maxBinary)) != nil {
		return nil, errBinary
	}
	if _, err := snapshot.Seek(0, io.SeekStart); err != nil {
		return nil, errExecution
	}
	args := []string{
		"--unshare-user", "--uid", "65534", "--gid", "65534",
		"--unshare-net", "--unshare-pid", "--unshare-ipc", "--unshare-uts",
		"--disable-userns", "--cap-drop", "ALL", "--new-session", "--die-with-parent",
		"--clearenv", "--setenv", "HOME", "/home", "--setenv", "GOMAXPROCS", "2",
		"--dir", "/home", "--chdir", "/home",
		"--perms", "0555", "--ro-bind-data", "3", containerCLI,
		"--remount-ro", "/", "--", containerCLI,
	}
	return runCommand(ctx, launcher, append(args, cliArgs()...), nil, input, snapshot)
}
