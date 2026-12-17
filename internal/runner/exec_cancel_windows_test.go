package runner

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestWindowsRunnerJobTree(t *testing.T) {
	// Run this test binary as a CLI and its child so no shell is required.
	const command = "-test.run=^TestWindowsRunnerJobTree$"
	switch os.Getenv("LOOPFORGE_TEST_JOB_STAGE") {
	case "child":
		if err := os.WriteFile(os.Getenv("LOOPFORGE_TEST_JOB_READY"), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(30 * time.Second)
		return
	case "parent":
		child := exec.Command(os.Args[0], command)
		child.Env = append(os.Environ(), "LOOPFORGE_TEST_JOB_STAGE=child")
		if err := child.Run(); err != nil {
			t.Fatal(err)
		}
		return
	}
	ready := filepath.Join(t.TempDir(), "pid")
	cmd := exec.Command(os.Args[0], command)
	cmd.Env = append(os.Environ(), "LOOPFORGE_TEST_JOB_STAGE=parent", "LOOPFORGE_TEST_JOB_READY="+ready)
	group, err := startProcessGroup(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer group.close()
	done := make(chan struct{})
	var waitErr error
	go func() { waitErr = cmd.Wait(); close(done) }()
	var pid uint64
	deadline := time.Now().Add(8 * time.Second)
	for pid == 0 {
		if data, err := os.ReadFile(ready); err == nil {
			pid, _ = strconv.ParseUint(string(data), 10, 32)
		}
		if pid == 0 {
			if time.Now().After(deadline) {
				t.Fatal("timed out waiting for runner child")
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	child, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(child)
	group.terminate(done)
	select {
	case <-done:
		if waitErr == nil {
			t.Fatal("CLI exited successfully after cancellation")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("CLI survived job cancellation")
	}
	if status, err := windows.WaitForSingleObject(child, 5000); err != nil || status != windows.WAIT_OBJECT_0 {
		t.Fatalf("child still running after cancellation: status=%d err=%v", status, err)
	}
}
