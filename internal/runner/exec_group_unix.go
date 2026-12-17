//go:build unix

package runner

import (
	"os/exec"
	"syscall"
	"time"
)

type hostProcessGroup struct{ cmd *exec.Cmd }

// startProcessGroup puts the CLI and all of its children into a new process
// group so a cancel cannot leave orphaned shells or MCP servers behind.
func startProcessGroup(cmd *exec.Cmd) (*hostProcessGroup, error) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &hostProcessGroup{cmd: cmd}, nil
}

func (*hostProcessGroup) close() {}

// terminate sends SIGTERM to the whole group, waits a grace
// period, then escalates to SIGKILL.
// processDone belongs to the single Wait caller; termination must not reap it.
func (group *hostProcessGroup) terminate(processDone <-chan struct{}) {
	cmd := group.cmd
	select {
	case <-processDone:
		return
	default:
	}
	if cmd.Process == nil {
		return
	}
	pgid := -cmd.Process.Pid
	_ = syscall.Kill(pgid, syscall.SIGTERM)
	timer := time.NewTimer(cancelGrace)
	defer timer.Stop()
	select {
	case <-processDone:
	case <-timer.C:
		_ = syscall.Kill(pgid, syscall.SIGKILL)
	}
}
