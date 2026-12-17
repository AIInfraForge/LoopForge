package runtime

import (
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

func TestFeishuEnvironmentRemovedAfterTaskOverrides(t *testing.T) {
	host := []string{"PATH=/bin", "LARKSUITE_CLI_AUTH_PROXY=fixture", "LOOPFORGE_OAUTH_FEISHU_CLIENT_SECRET=fixture", "AGENTFLOW_CREDENTIAL_KEYS=fixture",
		"LOOPFORGE_LARK_CLI_PATH=fixture", "LOOPFORGE_FEISHU_RUNNER_KEY=fixture"}
	if got := controlledBaseEnvironment(host); !slices.Equal(got, []string{"PATH=/bin"}) {
		t.Fatal("base environment included host Feishu settings")
	}
	if got := FilterTaskEnvironment(host[1:]); got == nil || len(got) != 0 {
		t.Fatal("filtered environment must be explicitly empty to prevent os/exec fallback")
	}
	workspace := t.TempDir()
	profile := map[string]string{"LARKSUITE_CLI_TENANT_ACCESS_TOKEN": "fixture", "agentflow_credential_keys": "fixture", "BUILD_FLAG": "on"}
	command := CommandSpec{
		Argv:                 []string{"true"},
		environment:          map[string]string{"feishu_app_secret": "fixture", "LARKSUITE_CLI_CONFIG_DIR": "fixture"},
		projectCredentialEnv: map[string]string{"LARK_APP_ID": "fixture", "CI_CREDENTIAL": "bound"},
	}
	local := &localSandbox{workspace: workspace, environment: profile}
	proc := &processSandbox{workspace: workspace, driver: "seatbelt", binary: "sandbox-exec", profile: domain.SandboxProfile{Environment: profile}}
	for _, sb := range []Sandbox{local, proc} {
		cmd, err := sandboxTerminalCommandBound(t.Context(), sb, command, host, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.Join(cmd.Env, "\n"), "fixture") || !slices.Contains(cmd.Env, "BUILD_FLAG=on") || !slices.Contains(cmd.Env, "CI_CREDENTIAL=bound") {
			t.Errorf("wrong environment after %T overlays", sb)
		}
	}
	if host[1] != "LARKSUITE_CLI_AUTH_PROXY=fixture" || profile["LARKSUITE_CLI_TENANT_ACCESS_TOKEN"] != "fixture" {
		t.Fatal("filter modified host or shared profile")
	}
}

func TestLarkHostPathsMaskedInNativeSandbox(t *testing.T) {
	home, workspace := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	custom := filepath.Join(workspace, "custom")
	actual := filepath.Join(workspace, "actual")
	if err := os.Symlink(actual, custom); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LARKSUITE_CLI_CONFIG_DIR", custom)
	t.Setenv("LARKSUITE_CLI_DATA_DIR", filepath.Join(workspace, "data"))
	protected := []string{
		filepath.Join(home, ".lark-cli"),
		filepath.Join(home, "Library", "Application Support", "lark-cli"),
		filepath.Join(home, ".local", "share", "lark-cli"),
		filepath.Join(workspace, "data", "lark-cli"), actual,
	}
	for _, dir := range protected {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "marker"), []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	key := filepath.Join(workspace, "runner.key")
	if err := os.WriteFile(key, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LOOPFORGE_FEISHU_RUNNER_KEY", key)
	if checkDockerLarkMounts(workspace) == nil || checkDockerLarkMounts(key) == nil {
		t.Fatal("Runner key exposed in Docker mounts")
	}
	profile, err := seatbeltProfileCommand(workspace, SandboxRequirements{})
	if err != nil {
		t.Fatal(err)
	}
	allow := strings.LastIndex(profile, "(allow file-write*")
	for _, dir := range append(protected, custom, key) {
		rule := "(deny file-read* file-write* (subpath " + strconv.Quote(dir) + "))"
		if strings.LastIndex(profile, rule) <= allow {
			t.Errorf("missing final denial for %s", dir)
		}
	}
	command := CommandSpec{Argv: []string{"/bin/sh", "-c", "exit 0"}}
	linux := &processSandbox{workspace: workspace, driver: "bwrap", binary: "bwrap"}
	cmd, err := linux.command(t.Context(), command, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(cmd.Args, "\x00"), "--ro-bind\x00/dev/null\x00"+seatbeltResolvePath(key)+"\x00") {
		t.Fatal("missing bwrap mask for Runner key")
	}
	for _, dir := range protected {
		target, err := filepath.EvalSymlinks(dir)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(strings.Join(cmd.Args, "\x00"), "--tmpfs\x00"+target+"\x00--remount-ro\x00"+target+"\x00") {
			t.Errorf("missing bwrap mask for %s", dir)
		}
	}

	// Use synthetic markers only. Never open the workstation's actual state.
	if goruntime.GOOS == "darwin" {
		native := &processSandbox{workspace: workspace, driver: "seatbelt", binary: "/usr/bin/sandbox-exec"}
		command.Argv = append([]string{"/bin/sh", "-c", `
			for dir do
				if cat "$dir/marker" >/dev/null 2>&1; then exit 1; fi
			done
			echo ok > normal-workspace-file
		`, "probe"}, append(protected, custom)...)
		if _, err := native.Exec(t.Context(), command, nil); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDockerGuardsHostLarkMountsAndEnvironment(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("LARKSUITE_CLI_CONFIG_DIR", filepath.Join(home, "custom", "account"))
	t.Setenv("LARKSUITE_CLI_DATA_DIR", "")
	state := filepath.Join(home, ".lark-cli")
	if err := os.MkdirAll(state, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(state, filepath.Join(home, ".agent")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".lark-cli", ".agent", "custom"} {
		if _, err := dockerAgentStateMountRequirements(SandboxRequirements{CLIStates: []CLIStateRequirement{{Directory: name}}}); err == nil {
			t.Errorf("Docker accepted host state mount %s", name)
		}
	}
	if err := checkDockerLarkMounts(filepath.Join(home, ".lark-cli-example"), filepath.Join(home, "src")); err != nil {
		t.Fatal(err)
	}
	if err := checkDockerLarkMounts(filepath.Join(state, "config.json")); err == nil {
		t.Fatal("exposed a nested credential file")
	}
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "home"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(state, filepath.Join(root, "home", ".cursor")); err != nil {
		t.Fatal(err)
	}
	unsafe := &dockerSandbox{workspace: t.TempDir(), requirements: SandboxRequirements{ConversationRoot: root}}
	if err := unsafe.ensureStarted(t.Context()); err == nil || !strings.Contains(err.Error(), "lark-cli") {
		t.Fatalf("expected rejection of symlinked conversation bind before Docker startup, got %v", err)
	}
	profile := domain.SandboxProfile{Environment: map[string]string{"LARKSUITE_CLI_APP_SECRET": "fixture", "AGENTFLOW_CREDENTIAL_KEYS": "fixture", "BUILD_FLAG": "on"}}
	command := CommandSpec{Argv: []string{"true"}, environment: map[string]string{"FEISHU_APP_ID": "fixture"}}
	docker := &dockerSandbox{name: "test", workspace: t.TempDir(), profile: profile}
	for _, args := range [][]string{docker.terminalCommand(command).Args, dockerNetworkIsolatedRunArgs("gate", docker.workspace, "img", profile, dockerSandboxLimits{}, false, "", command)} {
		if strings.Contains(strings.Join(args, "\x00"), "fixture") || !slices.Contains(args, "BUILD_FLAG=on") {
			t.Fatal("Docker environment failed filtering")
		}
	}

	// Verify Docker exec's name-only -e path as well as its client environment.
	t.Setenv("LARKSUITE_CLI_APP_SECRET", "fixture")
	t.Setenv("AGENTFLOW_CREDENTIAL_KEYS", "fixture")
	bin := t.TempDir()
	script := `#!/bin/sh
[ -z "$LARKSUITE_CLI_APP_SECRET$LARK_BOT_SECRET$AGENTFLOW_CREDENTIAL_KEYS" ] || exit 31
case "$*" in *LARK*|*FEISHU*|*fixture*) exit 32;; esac
case "$*" in *BUILD_FLAG=on*) exit 0;; *) exit 33;; esac
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	ctx := WithProjectCredentialEnv(t.Context(), map[string]string{"LARK_BOT_SECRET": "fixture"})
	if _, err := docker.execOnce(ctx, command, nil); err != nil {
		t.Fatal(err)
	}
}
