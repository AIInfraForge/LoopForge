//go:build unix

package runtime

import (
	"os/exec"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const hostProcessGroupsAvailable = true

func configureProcessGroup(cmd *exec.Cmd, cancelOnContext bool) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if cancelOnContext {
		cmd.Cancel = func() error {
			if cmd.Process == nil {
				return nil
			}
			return signalProcessGroup(cmd.Process.Pid, syscall.SIGKILL)
		}
	}
	return nil
}

func cleanupProcessGroup(cmd *exec.Cmd) {
	if cmd.Process != nil && cmd.SysProcAttr != nil && cmd.SysProcAttr.Setpgid {
		_ = signalProcessGroup(cmd.Process.Pid, syscall.SIGKILL)
	}
}

func probeHostProcess(pid int) error { return syscall.Kill(pid, 0) }

func signalProcessGroup(pid int, signal syscall.Signal) error { return syscall.Kill(-pid, signal) }

func (s *workspaceTerminal) stopPTY() {
	fg, _ := unix.IoctlGetInt(int(s.file.Fd()), unix.TIOCGPGRP)
	// Closing the controlling PTY also hangs up the foreground process group.
	_ = signalProcessGroup(s.cmd.Process.Pid, syscall.SIGHUP)
	s.file.Close()
	time.Sleep(100 * time.Millisecond)
	if fg > 0 {
		_ = signalProcessGroup(fg, syscall.SIGKILL)
	}
	_ = signalProcessGroup(s.cmd.Process.Pid, syscall.SIGKILL)
}
