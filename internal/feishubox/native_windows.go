package feishubox

import (
	"context"
	"errors"
	"io"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// These attributes are specific to the managed, single-request CLI. They do
// not enable host execution or the general conversation sandbox on Windows.
const (
	attrSecurityCapabilities         = 0x00020009
	attrJobList                      = 0x0002000d
	attrAllApplicationPackagesPolicy = 0x0002000f
	// Win32k and extension point disable, local images only, no low-integrity
	// images and prefer System32. No host PATH or task directory DLLs.
	cliMitigations uint64 = 1<<28 | 1<<32 | 1<<52 | 1<<56 | 1<<60
)

type securityCapabilities struct {
	sid             *windows.SID
	capabilities    *windows.SIDAndAttributes
	count, reserved uint32
}

var errLaunch = errors.New("无法在 Windows 受限 AppContainer 中启动受管飞书 CLI")

func nativeCheck() error { return probe("native") }

func nativeRun(ctx context.Context, binary string, input []byte) (out []byte, err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(input) >= maxMessage || !jsonMessage(input) {
		return nil, errProtocol
	}
	if err := checkService(); err != nil {
		return nil, err
	}
	release, err := pinWindowsBinary(binary, managedCLIPath)
	if err != nil {
		return nil, err
	}
	defer release()
	profile, err := newProfile()
	if err != nil {
		return nil, err
	}
	defer func() {
		if e := profile.remove(); e != nil {
			out, err = nil, e
		}
	}()
	job, err := newCLIJob()
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(job)
	pipes := &cliPipes{}
	defer pipes.close()
	if err := pipes.open(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	proc, err := profile.createSuspended(binary, job, pipes)
	if err != nil {
		return nil, err
	}
	defer func() {
		// On cancellation, validation failure or malformed output, no reader or
		// child may outlive the job. The profile is removed only after teardown.
		_ = windows.TerminateJobObject(job, 1)
		// If job membership itself could not be verified, also terminate
		// the exact suspended child using its non-reusable process handle.
		if status, e := windows.WaitForSingleObject(proc.Process, 100); e != nil || status != windows.WAIT_OBJECT_0 {
			_ = windows.TerminateProcess(proc.Process, 1)
		}
		if status, e := windows.WaitForSingleObject(proc.Process, 3000); e != nil || status != windows.WAIT_OBJECT_0 {
			out, err = nil, errCleanup
		}
		windows.CloseHandle(proc.Thread)
		windows.CloseHandle(proc.Process)
	}()
	if err := profile.checkChild(proc.Process, job, binary); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if previous, err := windows.ResumeThread(proc.Thread); err != nil || previous != 1 {
		return nil, errLaunch
	}
	return pipes.exchange(ctx, proc.Process, input)
}

func newCLIJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, errLaunch
	}
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE | windows.JOB_OBJECT_LIMIT_ACTIVE_PROCESS
	limits.BasicLimitInformation.ActiveProcessLimit = 1
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		windows.CloseHandle(job)
		return 0, errLaunch
	}
	ui := windows.JOBOBJECT_BASIC_UI_RESTRICTIONS{UIRestrictionsClass: 0xff}
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectBasicUIRestrictions, uintptr(unsafe.Pointer(&ui)), uint32(unsafe.Sizeof(ui))); err != nil {
		windows.CloseHandle(job)
		return 0, errLaunch
	}
	return job, nil
}

func cliEnvironment(dir string) ([]uint16, error) {
	system, err := windows.GetSystemDirectory()
	if err != nil || !localWindowsPath(system) {
		return nil, errLaunch
	}
	root, err := windows.GetSystemWindowsDirectory()
	if err != nil || !localWindowsPath(root) || !localWindowsPath(dir) {
		return nil, errLaunch
	}
	var env []uint16
	for _, entry := range []string{
		"APPDATA=" + dir, "HOME=" + dir, "LARKSUITE_CLI_CONFIG_DIR=" + dir,
		"LOCALAPPDATA=" + dir, "PATH=" + system, "SystemRoot=" + root,
		"TEMP=" + dir, "TMP=" + dir, "USERPROFILE=" + dir,
	} {
		value, err := windows.UTF16FromString(entry)
		if err != nil {
			return nil, errLaunch
		}
		env = append(env, value...)
	}
	return append(env, 0), nil
}

func (p *appProfile) createSuspended(binary string, job windows.Handle, pipes *cliPipes) (windows.ProcessInformation, error) {
	var proc windows.ProcessInformation
	env, err := cliEnvironment(p.dir)
	if err != nil {
		return proc, err
	}
	image, err := windows.UTF16PtrFromString(binary)
	if err != nil {
		return proc, errLaunch
	}
	cmd, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(append([]string{binary}, cliArgs()...)))
	if err != nil {
		return proc, errLaunch
	}
	cwd, err := windows.UTF16PtrFromString(p.dir)
	if err != nil {
		return proc, errLaunch
	}
	attrs, err := windows.NewProcThreadAttributeList(5)
	if err != nil {
		return proc, errLaunch
	}
	defer attrs.Delete()
	caps := securityCapabilities{sid: p.sid}
	optOut := uint32(1) // Exclude ACLs for ALL APPLICATION PACKAGES (LPAC).
	mitigation := cliMitigations
	handles := [3]windows.Handle{}
	for i, f := range pipes.child {
		handles[i] = windows.Handle(f.Fd())
		if windows.SetHandleInformation(handles[i], windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT) != nil {
			return proc, errLaunch
		}
	}
	// The handle list restricts inheritance to three anonymous pipe ends.
	// The job is attached by Windows as part of creation, never inherited.
	if attrs.Update(attrSecurityCapabilities, unsafe.Pointer(&caps), unsafe.Sizeof(caps)) != nil ||
		attrs.Update(attrAllApplicationPackagesPolicy, unsafe.Pointer(&optOut), unsafe.Sizeof(optOut)) != nil ||
		attrs.Update(attrJobList, unsafe.Pointer(&job), unsafe.Sizeof(job)) != nil ||
		attrs.Update(windows.PROC_THREAD_ATTRIBUTE_MITIGATION_POLICY, unsafe.Pointer(&mitigation), unsafe.Sizeof(mitigation)) != nil ||
		attrs.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&handles[0]), unsafe.Sizeof(handles)) != nil {
		return proc, errLaunch
	}
	si := windows.StartupInfoEx{
		StartupInfo: windows.StartupInfo{Cb: uint32(unsafe.Sizeof(windows.StartupInfoEx{})), Flags: windows.STARTF_USESTDHANDLES,
			StdInput: handles[0], StdOutput: handles[1], StdErr: handles[2]},
		ProcThreadAttributeList: attrs.List(),
	}
	const flags = windows.CREATE_SUSPENDED | windows.CREATE_NO_WINDOW | windows.CREATE_UNICODE_ENVIRONMENT | windows.EXTENDED_STARTUPINFO_PRESENT
	err = windows.CreateProcess(image, cmd, nil, nil, true, flags, &env[0], cwd, &si.StartupInfo, &proc)
	pipes.closeChild()
	if err != nil {
		return proc, errLaunch
	}
	return proc, nil
}

type cliPipes struct {
	parent, child [3]*os.File
}

func (p *cliPipes) open() error {
	for i := range p.parent {
		r, w, err := os.Pipe()
		if err != nil {
			return errLaunch
		}
		if i == 0 {
			p.child[i], p.parent[i] = r, w
		} else {
			p.parent[i], p.child[i] = r, w
		}
	}
	return nil
}

func (p *cliPipes) closeChild() {
	for i, f := range p.child {
		if f != nil {
			f.Close()
			p.child[i] = nil
		}
	}
}
func (p *cliPipes) close() {
	p.closeChild()
	for _, f := range p.parent {
		if f != nil {
			f.Close()
		}
	}
}

func (p *cliPipes) exchange(ctx context.Context, process windows.Handle, input []byte) ([]byte, error) {
	type result struct {
		data []byte
		err  error
	}
	// Send only the signed JSON request. A diagnostic byte, an oversized
	// message, or a nonzero exit discards all output without echoing it.
	done := make(chan result, 3)
	go func(f *os.File) {
		n, err := f.Write(input)
		if f.Close() != nil || n != len(input) || err != nil {
			err = errProtocol
		}
		done <- result{err: err}
	}(p.parent[0])
	go func(f *os.File) {
		data, err := io.ReadAll(io.LimitReader(f, maxMessage))
		if err != nil || len(data) >= maxMessage || !jsonMessage(data) {
			err = errProtocol
		}
		done <- result{data: data, err: err}
	}(p.parent[1])
	go func(f *os.File) {
		var b [1]byte
		n, err := f.Read(b[:])
		if n != 0 || err != io.EOF {
			done <- result{err: errProtocol}
			return
		}
		done <- result{}
	}(p.parent[2])
	var out []byte
	for range 3 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case r := <-done:
			if r.err != nil {
				return nil, errProtocol
			}
			if r.data != nil {
				out = r.data
			}
		}
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		status, err := windows.WaitForSingleObject(process, 25)
		if err != nil {
			return nil, errExecution
		}
		if status == uint32(windows.WAIT_TIMEOUT) {
			continue
		}
		var exit uint32
		if status != windows.WAIT_OBJECT_0 || windows.GetExitCodeProcess(process, &exit) != nil || exit != 0 {
			return nil, errExecution
		}
		return out, nil
	}
}
