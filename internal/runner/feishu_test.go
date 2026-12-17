package runner

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/feishucli"
	"github.com/gorilla/websocket"
)

func TestFeishuWorkspaceOnlyBoundGrantOnce(t *testing.T) {
	t.Setenv("LOOPFORGE_LARK_CLI_PATH", "")
	d := &Daemon{}
	ctx := newFeishuSession(t.Context(), "https://lf.example")
	lease, frame := feishucli.Issue([]byte("scope"), false)
	req := domain.RunnerFeishuRequest{
		Session: feishuSession(ctx), Nonce: lease.ID(), Expires: time.Now().Add(20 * time.Second).Unix(), Mode: "native", Input: frame,
	}
	call := func(ctx context.Context, r domain.RunnerFeishuRequest) domain.RunnerWorkspaceResponse {
		return d.readRunnerWorkspace(ctx, domain.RunnerWorkspaceRequest{Operation: domain.RunnerWorkspaceOperationFeishuCLI, Feishu: &r})
	}
	for _, change := range []func(*domain.RunnerFeishuRequest){
		func(r *domain.RunnerFeishuRequest) { r.Mode = "process" },
		func(r *domain.RunnerFeishuRequest) { r.Session = "other" },
		func(r *domain.RunnerFeishuRequest) { r.Expires = 0 },
		func(r *domain.RunnerFeishuRequest) { r.Nonce = rand.Text() },
		func(r *domain.RunnerFeishuRequest) { r.Check = true },
		func(r *domain.RunnerFeishuRequest) { r.Input = []byte(`{"probe":true}`) },
		func(r *domain.RunnerFeishuRequest) { r.Input = bytes.Repeat([]byte("x"), feishucli.MaxFrame+1) },
		func(r *domain.RunnerFeishuRequest) { r.Input = []byte(`{"url":"https://example.feishu.cn/wiki/foo"}`) },
	} {
		bad := req
		change(&bad)
		if call(ctx, bad).Status != http.StatusForbidden {
			t.Fatal("invalid request accepted")
		}
	}
	if call(t.Context(), req).Status != http.StatusForbidden {
		t.Fatal("accepted outside a bound control connection")
	}
	// Missing executable cannot fall back to another CLI or sandbox.
	if got := call(ctx, req); got.Status != http.StatusBadGateway || got.Error != "" || len(got.Payload) != 0 {
		t.Fatal("unexpected result for an unavailable launcher")
	}
	if call(ctx, req).Status != http.StatusForbidden {
		t.Fatal("nonce replayed on same socket")
	}
	reconnected := newFeishuSession(t.Context(), "https://lf.example")
	req.Session = feishuSession(reconnected)
	if call(reconnected, req).Status != http.StatusForbidden {
		t.Fatal("nonce replayed after reconnect")
	}
}

func TestFeishuRunnerChecksRequireNoInput(t *testing.T) {
	t.Setenv("LOOPFORGE_LARK_CLI_PATH", "")
	ctx := newFeishuSession(t.Context(), "https://lf.example")
	d := &Daemon{}
	req := &domain.RunnerFeishuRequest{Session: feishuSession(ctx), Nonce: rand.Text(), Mode: "native", Check: true, Expires: time.Now().Add(20 * time.Second).Unix()}
	out := d.feishuCLI(ctx, req)
	var info domain.RunnerFeishuCheck
	if out.Status != 200 || json.Unmarshal(out.Payload, &info) != nil || info.Ready || info.Version != feishucli.Version || info.Reason == "" {
		t.Fatal("failed probe was not reported safely")
	}
	if d.feishuCLI(ctx, req).Status != http.StatusForbidden {
		t.Fatal("probe was replayed")
	}
}

func TestFeishuControlRequiresTrustedEndpoint(t *testing.T) {
	for _, endpoint := range []string{"http://lf.example", "http://proxy.local", "http://localhost.example", "http://user@127.0.0.1"} {
		if feishuSession(newFeishuSession(t.Context(), endpoint)) != "" {
			t.Fatal("insecure control endpoint offered CLI capability")
		}
	}
	for _, endpoint := range []string{"https://lf.example", "http://localhost:8080", "http://[::1]:8080"} {
		if feishuSession(newFeishuSession(t.Context(), endpoint)) == "" {
			t.Fatal("trusted control endpoint lacks CLI capability")
		}
	}
}

func TestFeishuControlLoopNegotiatesAndDispatches(t *testing.T) {
	t.Setenv("LOOPFORGE_LARK_CLI_PATH", "private-invalid-binary")
	testFeishuControlSocket(t, "native", false)
}

func TestFeishuRunnerLiveIsolation(t *testing.T) {
	mode := os.Getenv("LOOPFORGE_TEST_LARK_MODE")
	if mode == "" {
		t.Skip("set LOOPFORGE_TEST_LARK_MODE to test a deployed sandbox")
	}
	if !domain.ValidFeishuMode(mode) {
		t.Fatal("expected native or docker")
	}
	testFeishuControlSocket(t, mode, true)
}

// Exercise the real dial, hello, authenticated capability header, dispatch,
// cancellation context and response framing. No hand-made daemon context.
func testFeishuControlSocket(t *testing.T, mode string, live bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	type handshake struct {
		conn                *websocket.Conn
		session, auth, path string
	}
	opened := make(chan handshake, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upgrader := websocket.Upgrader{}
		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		opened <- handshake{ws, r.Header.Get(domain.RunnerFeishuHeader), r.Header.Get("Authorization"), r.URL.Path}
	}))
	defer server.Close()
	d := &Daemon{client: NewClient(server.URL)}
	d.client.SetSession("test-session")
	stopped := make(chan struct{})
	go func() { defer close(stopped); d.controlLoop(ctx) }()
	var socket handshake
	select {
	case socket = <-opened:
	case <-ctx.Done():
		t.Fatal("control handshake timed out")
	}
	defer func() {
		cancel()
		_ = socket.conn.Close()
		select {
		case <-stopped:
		case <-time.After(3 * time.Second):
			t.Error("control did not stop")
		}
	}()
	if !strings.HasPrefix(socket.session, feishucli.Version+" ") || socket.auth != "Bearer test-session" || socket.path != "/runners/connect" {
		t.Fatal("control handshake missing session or CLI capability")
	}
	_ = socket.conn.SetReadDeadline(time.Now().Add(35 * time.Second))
	var hello controlMessage
	if err := socket.conn.ReadJSON(&hello); err != nil || hello.Type != "hello" {
		t.Fatal("missing runner hello")
	}
	call := func(id string, req domain.RunnerFeishuRequest) domain.RunnerWorkspaceResponse {
		t.Helper()
		msg := controlMessage{Type: "workspace.request", RequestID: id, WorkspaceRequest: &domain.RunnerWorkspaceRequest{Operation: domain.RunnerWorkspaceOperationFeishuCLI, Feishu: &req}}
		if err := socket.conn.WriteJSON(msg); err != nil {
			t.Fatal(err)
		}
		var reply controlMessage
		if err := socket.conn.ReadJSON(&reply); err != nil || reply.Type != "workspace.response" || reply.RequestID != id || reply.WorkspaceResponse == nil {
			t.Fatal("missing correlated CLI response")
		}
		raw, _ := json.Marshal(reply)
		for _, marker := range []string{"private-invalid-binary", "test-session", socket.session, "private-document", "https://", "grant"} {
			if bytes.Contains(raw, []byte(marker)) {
				t.Fatal("private input appeared in runner response")
			}
		}
		return *reply.WorkspaceResponse
	}
	probe := domain.RunnerFeishuRequest{Session: socket.session, Nonce: rand.Text(), Mode: mode, Check: true, Expires: time.Now().Add(30 * time.Second).Unix()}
	res := call("probe", probe)
	var report domain.RunnerFeishuCheck
	if res.Status != 200 || json.Unmarshal(res.Payload, &report) != nil || report.Version != feishucli.Version || report.Ready != live || (report.Reason == "") != live {
		t.Fatalf("unexpected isolation check result for %s (ready=%v)", mode, report.Ready)
	}
	scope := []byte("https://school.feishu.cn/wiki/private-document")
	lease, frame := feishucli.Issue(scope, false)
	run := domain.RunnerFeishuRequest{Session: socket.session, Nonce: lease.ID(), Mode: mode, Input: frame, Expires: probe.Expires}
	receipt := call("run", run)
	if live {
		if receipt.Status != http.StatusOK || lease.Redeem(receipt.Payload, scope) != nil {
			t.Fatal("the runner did not return an authentic CLI receipt")
		}
	} else if receipt.Status != http.StatusBadGateway {
		t.Fatal("valid grant did not reach the missing-binary check")
	}
	if call("replay", run).Status != http.StatusForbidden {
		t.Fatal("accepted replay via the control socket")
	}
}
