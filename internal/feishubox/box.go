// Package feishubox runs a single managed lark-cli request in a fresh sandbox.
// No workspace, platform secret or host CLI login is part of the protocol.
package feishubox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"agentflow/internal/feishucli"
)

const (
	maxMessage   = feishucli.MaxFrame
	maxBinary    = 64 << 20
	runTimeout   = 10 * time.Second
	probeRequest = `{"probe":true}`
)

var (
	errBinary    = errors.New("受管飞书 CLI 路径、权限或摘要校验失败")
	errNative    = errors.New("受管飞书 CLI 本机隔离不可用")
	errMode      = errors.New("不支持该飞书隔离方式")
	errProtocol  = errors.New("受管飞书 CLI 消息无效或超出限制")
	errExecution = errors.New("受管飞书 CLI 隔离执行失败")
)

func cliArgs() []string { return []string{"docs", "+fetch", "--as", "bot"} }

// Check exercises the same command and isolation as a real request. An
// installed binary or a responsive Docker daemon alone is not sufficient.
func Check(mode string) error {
	switch mode {
	case "native":
		return nativeCheck()
	case "docker":
		return probe(mode)
	default:
		return errMode
	}
}

func probe(mode string) error {
	out, err := runOnce(context.Background(), mode, []byte(probeRequest))
	if err != nil {
		return err
	}
	if string(out) != `{"ready":true}` {
		return errProtocol
	}
	return nil
}

func jsonMessage(data []byte) bool {
	trimmed := bytes.TrimSpace(data)
	return len(trimmed) > 0 && trimmed[0] == '{' && utf8.Valid(data) && json.Valid(data)
}

// Run only accepts a canonical, unexpired grant. Readiness probes cannot
// be supplied through this API. The caller must still redeem the signed
// response against the original scope and single-use lease.
func Run(ctx context.Context, mode string, input []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(input) >= maxMessage {
		return nil, errProtocol
	}
	nonce := feishucli.GrantID(input)
	if nonce == "" {
		return nil, errProtocol
	}
	out, err := runOnce(ctx, mode, input)
	if err != nil {
		return nil, err
	}
	if !feishucli.ValidReply(out, nonce) {
		return nil, errProtocol
	}
	return out, nil
}

func runOnce(ctx context.Context, mode string, input []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()
	var out []byte
	var err error
	switch mode {
	case "native":
		// Never touch a network path before the platform can pin and
		// validate the local executable. No PATH lookup is permitted.
		binary := os.Getenv("LOOPFORGE_LARK_CLI_PATH")
		if !filepath.IsAbs(binary) || filepath.Clean(binary) != binary ||
			(runtime.GOOS == "windows" && (len(filepath.VolumeName(binary)) != 2 || strings.Contains(binary[2:], ":"))) {
			return nil, errBinary
		}
		out, err = nativeRun(ctx, binary, input)
	case "docker":
		out, err = dockerRun(ctx, input)
	default:
		return nil, errMode
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	if len(out) > maxMessage || !jsonMessage(out) {
		return nil, errProtocol
	}
	return bytes.TrimSpace(out), nil
}

func verifyCLIHash(r io.Reader) error {
	digest, err := hex.DecodeString(os.Getenv("LOOPFORGE_LARK_CLI_SHA256"))
	if err != nil || len(digest) != sha256.Size {
		return errBinary
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(r, maxBinary+1))
	if err != nil || n == 0 || n > maxBinary || !bytes.Equal(digest, h.Sum(nil)) {
		return errBinary
	}
	return nil
}

type limitedOutput struct {
	buf    bytes.Buffer
	cancel context.CancelFunc
}

// Use a named writer rather than embedding a ReaderFrom on the output pipe.
func (w *limitedOutput) Write(b []byte) (int, error) {
	if len(b) > maxMessage-w.buf.Len() {
		w.cancel()
		return 0, errProtocol
	}
	return w.buf.Write(b)
}

// runCommand deliberately sets an empty environment even when no entries
// are requested: a nil Cmd.Env would inherit every secret of the server.
func runCommand(ctx context.Context, path string, args, env []string, input []byte, files ...*os.File) ([]byte, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = append([]string{}, env...)
	cmd.ExtraFiles = files
	cmd.Dir = filepath.VolumeName(path) + string(os.PathSeparator)
	cmd.Stdin = bytes.NewReader(input)
	cmd.WaitDelay = 500 * time.Millisecond
	out := &limitedOutput{cancel: cancel}
	cmd.Stdout = out
	// Never reflect raw diagnostics from the CLI, deployment or Docker.
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil || ctx.Err() != nil {
		return nil, errExecution
	}
	return out.buf.Bytes(), nil
}

// CheckReason exposes a closed vocabulary across the runner boundary.
func CheckReason(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, errBinary):
		return "cli_unavailable"
	case errors.Is(err, errDocker):
		return "docker_unavailable"
	case errors.Is(err, errNative):
		return "native_unavailable"
	default:
		return "isolation_failed"
	}
}
