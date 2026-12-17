package feishubox

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestWindowsManagedPath(t *testing.T) {
	for _, path := range []string{"lark-cli.exe", "C:lark-cli.exe", "C:\\bin\\..\\lark-cli.exe", "C:\\bin\\lark-cli.exe:stream", "C:/bin/lark-cli.exe", "\\\\host\\share\\lark-cli.exe", "\\\\?\\C:\\lark-cli.exe", "\\\\.\\pipe\\lark"} {
		if localWindowsPath(path) {
			t.Errorf("accepted untrusted path %q", path)
		}
	}
	if !localWindowsPath("C:\\Program Files\\LoopForge\\bin\\lark-cli.exe") {
		t.Fatal("rejected canonical path")
	}
	path := filepath.Join(t.TempDir(), "lark-cli.exe")
	if err := os.WriteFile(path, []byte("untrusted"), 0600); err != nil {
		t.Fatal(err)
	}
	if release, err := pinWindowsBinary(path, managedCLIPath); err == nil {
		release()
		t.Fatal("accepted user-installed executable")
	}
}

func TestWindowsCLIEnvironmentDoesNotInherit(t *testing.T) {
	for _, key := range []string{"LARK_APP_SECRET", "FEISHU_APP_SECRET", "LOOPFORGE_LARK_CLI_SHA256", "LARKSUITE_CLI_CONFIG_DIR", "USERPROFILE", "HTTPS_PROXY"} {
		t.Setenv(key, "must-not-leak")
	}
	dir := t.TempDir()
	env, err := cliEnvironment(dir)
	if err != nil {
		t.Fatal(err)
	}
	block := string(utf16.Decode(env))
	if !strings.HasSuffix(block, "\x00\x00") || strings.Contains(block, "must-not-leak") {
		t.Fatal("invalid or inherited environment")
	}
	vars := map[string]bool{"APPDATA": true, "HOME": true, "LARKSUITE_CLI_CONFIG_DIR": true, "LOCALAPPDATA": true, "TEMP": true, "TMP": true, "USERPROFILE": true}
	for _, entry := range strings.Split(strings.TrimSuffix(block, "\x00\x00"), "\x00") {
		key, value, ok := strings.Cut(entry, "=")
		if !ok {
			t.Fatal("invalid environment entry")
		}
		if key == "SystemRoot" || key == "PATH" {
			continue
		}
		if !vars[key] || value != dir {
			t.Fatalf("unexpected setting %q", key)
		}
		delete(vars, key)
	}
	if len(vars) != 0 {
		t.Fatal("incomplete isolated environment")
	}
}

func TestWindowsCLIRejectsUntrustedOutput(t *testing.T) {
	for _, tc := range []struct{ name, stdout, stderr string }{
		{"invalid", "not json", ""},
		{"oversized", strings.Repeat("x", maxMessage), ""},
		{"diagnostics", probeRequest, "secret diagnostic"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var pipes cliPipes
			if err := pipes.open(); err != nil {
				t.Fatal(err)
			}
			defer pipes.close()
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			child := pipes.child
			go func() {
				_, _ = io.Copy(io.Discard, child[0])
				_, _ = io.WriteString(child[1], tc.stdout)
				_ = child[1].Close()
				_, _ = io.WriteString(child[2], tc.stderr)
				_ = child[2].Close()
			}()
			out, err := pipes.exchange(ctx, windows.InvalidHandle, []byte(probeRequest))
			if err != errProtocol || out != nil {
				t.Fatalf("did not discard CLI output: %v", err)
			}
		})
	}
}

func TestWindowsFeishuJobLimits(t *testing.T) {
	job, err := newCLIJob()
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(job)
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	if err := windows.QueryInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits)), nil); err != nil {
		t.Fatal(err)
	}
	basic := limits.BasicLimitInformation
	const need = windows.JOB_OBJECT_LIMIT_ACTIVE_PROCESS | windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if basic.ActiveProcessLimit != 1 || basic.LimitFlags&need != need || basic.LimitFlags&(windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK|windows.JOB_OBJECT_LIMIT_SILENT_BREAKAWAY_OK) != 0 {
		t.Fatal("unsafe CLI job")
	}
}

func TestWindowsFeishuCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	out, err := nativeRun(ctx, "", []byte(probeRequest))
	if out != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled launch: %v", err)
	}
}

func TestWindowsFeishuProbe(t *testing.T) {
	if err := checkService(); err != nil {
		if _, got := nativeRun(t.Context(), "", []byte(probeRequest)); got == nil || got.Error() != err.Error() {
			t.Fatal("ineligible launcher was not rejected")
		}
		return
	}
	if os.Getenv("LOOPFORGE_LARK_CLI_PATH") == "" {
		t.Skip("managed CLI is not configured on the service")
	}
	if err := nativeCheck(); err != nil {
		t.Fatal(err)
	}
}

func TestWindowsInstallerACL(t *testing.T) {
	for _, tc := range []struct {
		acl     string
		allowed bool
	}{
		{"O:BAD:(A;;FA;;;SY)(A;;FA;;;BA)(A;;FRFX;;;BU)", true},
		{"O:BAD:(A;;FA;;;SY)(A;;FA;;;WD)", false},
		{"O:BUD:(A;;FA;;;SY)(A;;FRFX;;;BU)", false},
		{"O:BAD:(A;;FA;;;BA)(A;;FW;;;AU)", false},
	} {
		sd, err := windows.SecurityDescriptorFromString(tc.acl)
		if err != nil {
			t.Fatal(err)
		}
		if protectedInstallation(sd) != tc.allowed {
			t.Fatalf("installation ACL %q", tc.acl)
		}
	}
}

func TestWindowsUniqueAppContainerProfiles(t *testing.T) {
	if err := checkService(); err != nil {
		t.Skip("requires the Windows service test account")
	}
	create := func() *appProfile {
		t.Helper()
		p, err := newProfile()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := p.remove(); err != nil {
				t.Error(err)
			}
		})
		if err := checkLoopback(p.sid); err != nil {
			t.Fatal(err)
		}
		return p
	}
	first, second := create(), create()
	if first.sid.Equals(second.sid) || strings.EqualFold(first.dir, second.dir) {
		t.Fatal("task profiles were reused")
	}
}
