package feishubox

import (
	"bytes"
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"agentflow/internal/feishucli"
)

func TestDeploymentProbeAndLease(t *testing.T) {
	mode := os.Getenv("LOOPFORGE_TEST_LARK_MODE")
	if mode == "" {
		t.Skip("set LOOPFORGE_TEST_LARK_MODE to test a deployed sandbox")
	}
	t.Setenv("FEISHU_APP_SECRET", "fixture")
	t.Setenv("LARKSUITE_CLI_CONFIG_DIR", "/untrusted")
	t.Setenv("AGENTFLOW_CREDENTIAL_KEYS", "fixture")
	t.Setenv("PATH", t.TempDir())
	if err := Check(mode); err != nil {
		t.Fatal(err)
	}
	scope := []byte("test-only")
	lease, request := feishucli.Issue(scope, true)
	out, err := Run(t.Context(), mode, request)
	if err != nil || lease.Redeem(out, scope) != nil {
		t.Fatalf("signed read failed: %v", err)
	}
	if out, err := Run(t.Context(), mode, []byte(`{"invalid":"fixture"}`)); err == nil || len(out) != 0 {
		t.Fatal("invalid request produced a result")
	}
}

func TestRejectUnsafeInput(t *testing.T) {
	for _, data := range [][]byte{nil, []byte(probeRequest), []byte("[]"), []byte("{}{}"), []byte("{"), []byte("{" + strings.Repeat(" ", maxMessage-2) + "}")} {
		if _, err := Run(t.Context(), "native", data); !errors.Is(err, errProtocol) {
			t.Fatal("frame accepted")
		}
	}
	if err := Check("local"); err == nil {
		t.Fatal("unexpected local fallback")
	}
	t.Setenv("LOOPFORGE_LARK_CLI_PATH", "lark-cli")
	if err := Check("native"); err == nil {
		t.Fatal("relative binary accepted")
	}
	for _, image := range []string{"", "example/latest:prod", "--privileged@sha256:" + strings.Repeat("a", 64), "abc@sha256:1234"} {
		t.Setenv("LOOPFORGE_LARK_DOCKER_IMAGE", image)
		if CheckReason(Check("docker")) != "docker_unavailable" {
			t.Error("accepted mutable/invalid image")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Run(ctx, "native", []byte(probeRequest)); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation ignored")
	}
	if CheckReason(errors.New("private details")) != "isolation_failed" {
		t.Fatal("unexpected diagnostic exposure")
	}
}

func TestBoundedOutput(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	w := &limitedOutput{cancel: cancel}
	if _, err := w.Write(make([]byte, maxMessage)); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("x")); err == nil || ctx.Err() == nil || w.buf.Len() != maxMessage {
		t.Fatal("oversize response accepted")
	}
}

func TestDockerBoundaries(t *testing.T) {
	image := "example.org:5000/tools/lark@sha256:" + strings.Repeat("a", 64)
	id := strings.Repeat("d", 64)
	valid := `{"Platform":"linux","Mounts":[],"Config":{"Image":"` + image + `","User":"65534:65534","OpenStdin":true,"Cmd":["docs","+fetch","--as","bot"],"Entrypoint":["/opt/loopforge/bin/lark-cli"],"Env":["HOME=/nonexistent","GOMAXPROCS=2"]},"Host":{"NetworkMode":"none","ReadonlyRootfs":true,"IpcMode":"private","SecurityOpt":["no-new-privileges"],"CapDrop":["ALL"],"Memory":134217728,"PidsLimit":32,"LogConfig":{"Type":"none"}}}`
	if !pinnedImage.MatchString(image) || !validContainer([]byte(valid), image) {
		t.Fatal("synthetic locked image rejected")
	}
	for _, replace := range [][2]string{{"linux", "windows"}, {"65534:65534", "root"}, {"none", "host"}, {`"Mounts":[]`, `"Mounts":[{}]`}, {"HOME=/nonexistent", "LARKSUITE_CLI_APP_SECRET=fixture"}, {"bot", "user"}, {"no-new-privileges", "unconfined"}, {"ALL", "SYS_ADMIN"}} {
		if validContainer([]byte(strings.Replace(valid, replace[0], replace[1], 1)), image) {
			t.Errorf("unsafe setting accepted: %s", replace[0])
		}
	}

	for _, scenario := range []string{"ok", "unsafe", "cancel", "cleanup-error"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			started, removed := false, false
			payload := []byte(`{"input":"fixture"}`)
			call := func(ctx context.Context, args []string, stdin []byte) ([]byte, error) {
				if args[0] != "start" && len(stdin) > 0 || strings.Contains(strings.Join(args, " "), "fixture") {
					t.Fatal("payload exposed")
				}
				switch args[0] {
				case "create":
					for _, item := range []string{"--pull=never", "--network=none", "--cap-drop=ALL", "--read-only", "--no-healthcheck", "--entrypoint=" + containerCLI, image} {
						if !slices.Contains(args, item) {
							t.Errorf("missing %s", item)
						}
					}
					if !slices.Equal(args[len(args)-4:], cliArgs()) {
						t.Fatal("wrong CLI command")
					}
					return []byte(id), nil
				case "inspect":
					if scenario == "unsafe" {
						return []byte("{}"), nil
					}
					return []byte(valid), nil
				case "start":
					started = true
					if !bytes.Equal(stdin, payload) || args[len(args)-1] != id {
						t.Fatal("wrong destination")
					}
					if scenario == "cancel" {
						cancel()
						return nil, ctx.Err()
					}
					return []byte("{}"), nil
				case "rm":
					removed = ctx.Err() == nil && args[len(args)-1] == id
					if scenario == "cleanup-error" {
						return nil, errors.New("cleanup")
					}
					return nil, nil
				}
				t.Fatal("unexpected docker command")
				return nil, nil
			}
			out, err := runContainer(ctx, image, payload, call)
			if !removed || started != (scenario != "unsafe") || (err == nil) != (scenario == "ok") || (len(out) > 0) != (scenario == "ok") {
				t.Fatalf("unexpected lifecycle: %v %v %v", started, removed, err)
			}
		})
	}
}
