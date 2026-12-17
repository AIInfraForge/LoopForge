package runner

import (
	"errors"
	"fmt"
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// This job controls the lifetime of a host CLI and its descendants only.
// It does not provide a sandbox, a separate user, or a network boundary.
type hostProcessGroup struct {
	job windows.Handle
}

func startProcessGroup(cmd *exec.Cmd) (*hostProcessGroup, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("create runner job: %w", err)
	}
	group := &hostProcessGroup{job: job}
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		group.close()
		return nil, fmt.Errorf("configure runner job: %w", err)
	}

	// A running child could spawn outside the job between Start and Assign.
	// Keep its primary thread suspended until the assignment succeeds.
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_SUSPENDED
	if err := cmd.Start(); err != nil {
		group.close()
		return nil, err
	}
	var assignErr error
	err = cmd.Process.WithHandle(func(handle uintptr) {
		assignErr = windows.AssignProcessToJobObject(job, windows.Handle(handle))
	})
	if err == nil {
		err = assignErr
	}
	if err == nil {
		err = resumeRunnerThread(uint32(cmd.Process.Pid))
	}
	if err != nil {
		group.close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, fmt.Errorf("start CLI in runner job: %w", err)
	}
	return group, nil
}

// os/exec closes the primary thread handle. Find the suspended child thread
// and recheck its owning process on the live handle before resuming it.
func resumeRunnerThread(pid uint32) error {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(snapshot)
	var thread windows.ThreadEntry32
	thread.Size = uint32(unsafe.Sizeof(thread))
	err = windows.Thread32First(snapshot, &thread)
	for err == nil && thread.OwnerProcessID != pid {
		thread.Size = uint32(unsafe.Sizeof(thread))
		err = windows.Thread32Next(snapshot, &thread)
	}
	if err != nil {
		return err
	}
	handle, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME|windows.THREAD_QUERY_LIMITED_INFORMATION, false, thread.ThreadID)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(handle)
	getOwner := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetProcessIdOfThread")
	if err := getOwner.Find(); err != nil {
		return err
	}
	owner, _, _ := getOwner.Call(uintptr(handle))
	if uint32(owner) != pid {
		return errors.New("runner thread ownership changed")
	}
	count, err := windows.ResumeThread(handle)
	if err != nil {
		return err
	}
	if count != 1 {
		return errors.New("unexpected runner thread suspend count")
	}
	return nil
}

func (group *hostProcessGroup) close() {
	if group.job != 0 {
		_ = windows.CloseHandle(group.job)
		group.job = 0
	}
}

// Give canceled commands a nonzero status. Closing the only job handle
// also enforces cleanup if termination fails. The launcher owns Wait.
func (group *hostProcessGroup) terminate(_ <-chan struct{}) {
	if group.job != 0 {
		_ = windows.TerminateJobObject(group.job, 1)
		group.close()
	}
}
