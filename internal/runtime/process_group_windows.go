package runtime

import (
	"errors"
	"fmt"
	"os/exec"
	"syscall"
)

// A CREATE_NEW_PROCESS_GROUP flag alone cannot contain or tear down a
// whole process tree. Refuse these commands until a verified Job Object
// launcher and a separately authorized ConPTY implementation are available.
const hostProcessGroupsAvailable = false

func configureProcessGroup(*exec.Cmd, bool) error {
	return fmt.Errorf("Windows 进程树隔离尚不可用：%w", errors.ErrUnsupported)
}

// Group launches fail before Start. Never signal a PID read from a host
// browser registration on a platform without ownership checks.
func cleanupProcessGroup(*exec.Cmd)                {}
func probeHostProcess(int) error                   { return errors.ErrUnsupported }
func signalProcessGroup(int, syscall.Signal) error { return errors.ErrUnsupported }
func (s *workspaceTerminal) stopPTY()              { _ = s.file.Close() }
