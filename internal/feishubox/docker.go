package feishubox

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
)

const containerCLI = "/opt/loopforge/bin/lark-cli"

var (
	pinnedImage = regexp.MustCompile(`^([a-z0-9][a-z0-9._:/-]{0,230}@)?sha256:[a-f0-9]{64}$`)
	containerID = regexp.MustCompile(`^[a-f0-9]{64}$`)
	errDocker   = errors.New("受管飞书 Docker 镜像或引擎不可用")
)

// The digest pins the complete Linux image, including the executable. No
// host binary, Docker configuration, login, volume or socket is mounted.
func dockerRun(ctx context.Context, input []byte) ([]byte, error) {
	image := os.Getenv("LOOPFORGE_LARK_DOCKER_IMAGE")
	if !pinnedImage.MatchString(image) {
		return nil, errDocker
	}
	docker, err := dockerBinary()
	if err != nil {
		return nil, errDocker
	}
	config, err := os.MkdirTemp("", "loopforge-lark-docker-")
	if err != nil {
		return nil, errDocker
	}
	defer os.RemoveAll(config)
	host := "unix:///var/run/docker.sock"
	if runtime.GOOS == "windows" {
		host = "npipe:////./pipe/docker_engine"
	}
	env := []string{"HOME=" + config, "DOCKER_CONFIG=" + config, "DOCKER_HOST=" + host}
	return runContainer(ctx, image, input, func(ctx context.Context, args []string, stdin []byte) ([]byte, error) {
		return runCommand(ctx, docker, args, env, stdin)
	})
}

type dockerCall func(context.Context, []string, []byte) ([]byte, error)

func runContainer(ctx context.Context, image string, input []byte, call dockerCall) (result []byte, err error) {
	name := "loopforge-lark-" + strings.ToLower(rand.Text())
	args := []string{"create", "--name", name, "--pull=never", "--interactive", "--network=none",
		"--read-only", "--user=65534:65534", "--cap-drop=ALL", "--security-opt=no-new-privileges",
		"--ipc=private", "--pids-limit=32", "--memory=128m", "--cpus=0.5", "--log-driver=none",
		"--no-healthcheck", "--workdir=/", "--env=HOME=/nonexistent", "--env=GOMAXPROCS=2",
		"--entrypoint=" + containerCLI, image}
	out, e := call(ctx, append(args, cliArgs()...), nil)
	id := strings.TrimSpace(string(out))
	if e != nil || !containerID.MatchString(id) {
		// A timeout can interrupt the client after daemon-side creation.
		if ctx.Err() != nil {
			_ = removeContainer(call, name)
		}
		return nil, errDocker
	}
	defer func() {
		if cleanup := removeContainer(call, id); cleanup != nil && err == nil {
			result, err = nil, errDocker
		}
	}()
	// Only select fields we validate. Do not send request bytes until
	// Docker's effective isolation parameters have been checked.
	const format = `{"Platform":{{json .Platform}},"Mounts":{{json .Mounts}},"Config":{{json .Config}},"Host":{{json .HostConfig}}}`
	out, e = call(ctx, []string{"inspect", "--type=container", "--format", format, id}, nil)
	if e != nil || !validContainer(out, image) {
		return nil, errExecution
	}
	return call(ctx, []string{"start", "--attach", "--interactive", id}, input)
}

func removeContainer(call dockerCall, id string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := call(ctx, []string{"rm", "--force", "--volumes", id}, nil)
	return err
}

func validContainer(raw []byte, image string) bool {
	var c struct {
		Platform string
		Mounts   []json.RawMessage
		Config   struct {
			Image, User          string
			Env, Cmd, Entrypoint []string
			Volumes              map[string]json.RawMessage
			OpenStdin            bool
		}
		Host struct {
			Privileged, ReadonlyRootfs          bool
			NetworkMode, PidMode, IpcMode       string
			SecurityOpt, CapDrop, CapAdd, Binds []string
			Devices                             []json.RawMessage
			PidsLimit, Memory                   int64
			LogConfig                           struct{ Type string }
		}
	}
	if json.Unmarshal(raw, &c) != nil {
		return false
	}
	cfg, h := c.Config, c.Host
	if c.Platform != "linux" || cfg.Image != image || cfg.User != "65534:65534" || !cfg.OpenStdin ||
		len(c.Mounts)+len(cfg.Volumes)+len(h.Binds)+len(h.Devices)+len(h.CapAdd) != 0 ||
		h.Privileged || !h.ReadonlyRootfs || h.NetworkMode != "none" || h.PidMode != "" || h.IpcMode != "private" ||
		h.LogConfig.Type != "none" || h.PidsLimit != 32 || h.Memory != 128<<20 ||
		!slices.Equal(cfg.Entrypoint, []string{containerCLI}) || !slices.Equal(cfg.Cmd, cliArgs()) ||
		!slices.Contains(h.CapDrop, "ALL") || !slices.Contains(h.SecurityOpt, "no-new-privileges") {
		return false
	}
	for _, entry := range cfg.Env {
		if entry != "HOME=/nonexistent" && entry != "GOMAXPROCS=2" && !strings.HasPrefix(entry, "PATH=") {
			return false
		}
	}
	return true
}
