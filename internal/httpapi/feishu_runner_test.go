package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/feishucli"
	"github.com/gin-gonic/gin"
)

func TestFeishuRunnerChannelRequiresDirectTLSOrLoopback(t *testing.T) {
	session := feishucli.Version + " " + rand.Text()
	req := httptest.NewRequest(http.MethodGet, "http://localhost/runners/connect", nil)
	req.Header.Set(domain.RunnerFeishuHeader, session)
	req.RemoteAddr = "192.0.2.1:4311"
	req.Header.Set("X-Forwarded-Proto", "https")
	if feishuControlSession(req) != "" {
		t.Fatal("trusted forwarded TLS")
	}
	req.RemoteAddr = "[::1]:4311"
	if feishuControlSession(req) != "" {
		t.Fatal("trusted proxy on loopback")
	}
	req.Header.Del("X-Forwarded-Proto")
	if feishuControlSession(req) != session {
		t.Fatal("local control rejected")
	}
	req.Host = "lf.example"
	if feishuControlSession(req) != "" {
		t.Fatal("accepted remote authority without TLS")
	}
	req.TLS = &tls.ConnectionState{HandshakeComplete: true, Version: tls.VersionTLS13}
	if feishuControlSession(req) != session {
		t.Fatal("TLS control rejected")
	}
	req.Header.Set(domain.RunnerFeishuHeader, "old-version")
	if feishuControlSession(req) != "" {
		t.Fatal("allowed downgrade")
	}
}

func TestFeishuRunnerCheckAPIAuthorization(t *testing.T) {
	f := newFSTest(t)
	t.Setenv("LOOPFORGE_LARK_CLI_PATH", "")
	const path = "/runner-check"
	f.call(0, "POST", path, gin.H{"mode": "native"}, 401)
	f.call(42, "POST", path, gin.H{"mode": "process"}, 400)
	f.call(42, "POST", path, gin.H{"mode": "native", "ownerUserId": 43}, 403)
	f.call(42, "POST", path, gin.H{"mode": "native", "appSecret": "private-secret"}, 400)
	got := f.json(42, "POST", path, gin.H{"mode": "native", "runnerId": ""}, 200)
	if got["version"] != feishucli.Version || got["ready"] != false || got["reason"] == "" {
		t.Fatal("an unconfigured launcher was not identified")
	}
	got = f.json(42, "POST", path, gin.H{"mode": "docker", "runnerId": "unknown"}, 200)
	if got["ready"] != false || got["reason"] != "runner_unavailable" {
		t.Fatal("missing target fell back to cloud")
	}
}

func TestFeishuRunnerRPCIsPinnedAndNeverRelayed(t *testing.T) {
	f := newFSTest(t)
	h := newFeishuHandlers(&deps{repo: f.db})
	h.controls = quietRunnerHub()
	now := time.Now().UTC()
	expires := now.Add(time.Hour)
	r := domain.Runner{ID: "private-machine", OwnerUserID: 42, Status: "online", SessionTokenHash: strings.Repeat("a", 64), LastSeenAt: &now, SessionExpiresAt: &expires}
	if err := f.db.PutRunner(r); err != nil {
		t.Fatal(err)
	}
	conn := testRunnerConn(r.ID)
	conn.ownerUserID = r.OwnerUserID
	conn.feishuSessionHash = r.SessionTokenHash
	conn.feishuSession = feishucli.Version + " " + rand.Text()
	registerTestConn(h.controls, conn)
	defer conn.close()
	if err := h.checkFeishuRunner(43, r.ID); err == nil {
		t.Fatal("accepted another user's machine")
	}
	conn.ownerUserID = 43
	if err := h.checkFeishuRunner(42, r.ID); err == nil {
		t.Fatal("accepted stale socket owner")
	}
	conn.ownerUserID = 42
	conn.feishuSessionHash = "revoked"
	if err := h.checkFeishuRunner(42, r.ID); err == nil {
		t.Fatal("accepted stale socket token")
	}
	conn.feishuSessionHash = r.SessionTokenHash
	if err := h.checkFeishuRunner(42, r.ID); err != nil {
		t.Fatal(err)
	}
	lease, frame := feishucli.Issue([]byte("private link"), false)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var out bytes.Buffer
	if err := feishucli.Execute([]string{"docs", "+fetch", "--as", "bot"}, bytes.NewReader(frame), &out); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		got, err := h.runFeishuCLI(ctx, 42, r.ID, "docker", frame)
		if err == nil {
			err = lease.Redeem(got, []byte("private link"))
		}
		done <- err
	}()
	req := answerOnce(t, h.controls, conn, domain.RunnerWorkspaceResponse{Status: 200, Payload: out.Bytes()})
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if req.Operation != domain.RunnerWorkspaceOperationFeishuCLI || req.Feishu == nil || req.Feishu.Session != conn.feishuSession ||
		req.Feishu.Mode != "docker" || req.Feishu.Nonce != lease.ID() || !bytes.Equal(req.Feishu.Input, frame) ||
		req.RunID != "" || req.Sandbox != nil || !req.CancelWithCaller() {
		t.Fatal("unexpected workspace envelope")
	}

	h.controls.successor = func(context.Context, string, domain.RunnerWorkspaceRequest) (domain.RunnerWorkspaceResponse, error) {
		t.Fatal("relayed a private frame")
		return domain.RunnerWorkspaceResponse{}, nil
	}
	h.controls.handedOver.Store(true)
	if _, err := h.controls.requestWorkspace(ctx, r.ID, req); err == nil {
		t.Fatal("generic RPC accepted private request")
	}
	if _, err := h.runFeishuCLI(ctx, 42, r.ID, "docker", frame); err == nil {
		t.Fatal("runner used after handover")
	}
	h.controls.handedOver.Store(false)
	if err := f.db.DB.Table("runners").Where("id = ?", r.ID).Update("shared_project_ids", json.RawMessage(`["project"]`)).Error; err != nil {
		t.Fatal(err)
	}
	if err := h.checkFeishuRunner(42, r.ID); err == nil {
		t.Fatal("allowed a shared machine")
	}
}

func TestFeishuAnalyzeCancelsDeliveryOnRunnerChange(t *testing.T) {
	for _, change := range []string{"disconnect", "replaced", "expired"} {
		t.Run(change, func(t *testing.T) {
			f, input := analysisFixture(t)
			h := f.handler
			h.controls = quietRunnerHub()
			now := time.Now().UTC()
			expires := now.Add(time.Hour)
			r := domain.Runner{ID: "isolated-runner", OwnerUserID: 42, Status: "online", SessionTokenHash: strings.Repeat("a", 64), LastSeenAt: &now, SessionExpiresAt: &expires}
			if err := f.db.PutRunner(r); err != nil {
				t.Fatal(err)
			}
			input["runnerId"] = r.ID
			conn := testRunnerConn(r.ID)
			conn.ownerUserID = r.OwnerUserID
			conn.feishuSessionHash = r.SessionTokenHash
			conn.feishuSession = feishucli.Version + " " + rand.Text()
			conn.feishuCertExpiresAt = expires
			registerTestConn(h.controls, conn)
			defer conn.close()
			launch := h.launch
			h.launch = func(ctx context.Context, owner int64, runner, mode string, b []byte) ([]byte, error) {
				if runner != r.ID {
					t.Fatal("machine not pinned")
				}
				return launch(ctx, owner, "", mode, b)
			}
			called := false
			h.model = func(context.Context, domain.User, string, feishuModelInput) (string, []string, error) {
				called = true
				h.controls.mu.Lock()
				defer h.controls.mu.Unlock()
				switch change {
				case "disconnect":
					conn.close()
				case "replaced":
					conn.feishuSession = feishucli.Version + " " + rand.Text()
				case "expired":
					conn.feishuCertExpiresAt = now.Add(-time.Second)
				}
				return "blocked analysis output", nil, nil
			}
			resp := f.call(42, "POST", "/analyze", input, 409)
			if !called || strings.Contains(resp.Body.String(), "blocked analysis output") {
				t.Fatal("result escaped revoked runner session")
			}
		})
	}
}
