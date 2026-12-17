package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/feishubox"
	"agentflow/internal/feishucli"
	"github.com/gin-gonic/gin"
)

var (
	errFeishuMachine   = errors.New("需要本人绑定、在线且未共享的执行机器")
	errFeishuChannel   = errors.New("执行机器没有可用的安全直连通道，请检查 TLS 和 Runner 版本")
	errFeishuExecution = errors.New("飞书隔离执行失败，请检查机器环境")
)

// Do not infer TLS from proxy headers. A cleartext socket is acceptable only
// for a direct loopback connection to a loopback authority.
func feishuControlSession(r *http.Request) string {
	session := r.Header.Get(domain.RunnerFeishuHeader)
	prefix := feishucli.Version + " "
	if !strings.HasPrefix(session, prefix) || len(session) != len(prefix)+26 {
		return ""
	}
	if r.TLS != nil {
		if r.TLS.HandshakeComplete && r.TLS.Version >= tls.VersionTLS12 {
			return session
		}
		return ""
	}
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || !net.ParseIP(peer).IsLoopback() {
		return ""
	}
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if !strings.EqualFold(host, "localhost") && !net.ParseIP(strings.Trim(host, "[]")).IsLoopback() {
		return ""
	}
	for _, header := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Real-Ip"} {
		if r.Header.Get(header) != "" {
			return ""
		}
	}
	return session
}

func (h *feishuHandlers) checkFeishuRunner(owner int64, runnerID string) error {
	if owner <= 0 {
		return errFeishuMachine
	}
	if runnerID == "" {
		return nil
	}
	_, _, err := h.feishuConnection(owner, runnerID)
	return err
}

func (h *feishuHandlers) feishuConnection(owner int64, runnerID string) (*runnerControlConn, string, error) {
	if owner <= 0 || runnerID == "" || len(runnerID) > 256 {
		return nil, "", errFeishuMachine
	}
	r, ok := h.repo.Runner(runnerID)
	now := time.Now()
	if !ok || r.ID != runnerID || r.OwnerUserID != owner || len(r.SharedProjectIDs) != 0 ||
		r.Status != domain.RunnerStatusOnline || r.LastSeenAt == nil || now.Sub(*r.LastSeenAt) > runnerOfflineThreshold ||
		r.SessionTokenHash == "" || (r.SessionExpiresAt != nil && !now.Before(*r.SessionExpiresAt)) {
		return nil, "", errFeishuMachine
	}
	hub := h.controls
	if hub == nil {
		return nil, "", errFeishuChannel
	}
	hub.mu.Lock()
	defer hub.mu.Unlock()
	conn := hub.conns[runnerID]
	if hub.handedOver.Load() || conn == nil || conn.runnerID != r.ID || conn.ownerUserID != owner ||
		conn.feishuSessionHash != r.SessionTokenHash || conn.feishuSession == "" ||
		(!conn.feishuCertExpiresAt.IsZero() && !now.Before(conn.feishuCertExpiresAt)) {
		return nil, "", errFeishuChannel
	}
	select {
	case <-conn.done:
		return nil, "", errFeishuChannel
	default:
		return conn, conn.feishuSession, nil
	}
}

// Send only once over the pinned live socket. The generic workspace dispatcher
// can relay or switch sockets during handover and may not carry these frames.
func (h *feishuHandlers) feishuRPC(ctx context.Context, owner int64, runnerID string, request domain.RunnerFeishuRequest) ([]byte, error) {
	conn, session, err := h.feishuConnection(owner, runnerID)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	request.Session = session
	request.Expires = time.Now().Add(30 * time.Second).Unix()
	response, sent, err := h.controls.send(ctx, conn, domain.RunnerWorkspaceRequest{
		Operation: domain.RunnerWorkspaceOperationFeishuCLI, Feishu: &request,
	})
	if err != nil || !sent || ctx.Err() != nil || response.Status != http.StatusOK || response.Error != "" ||
		len(response.Payload) > feishucli.MaxFrame || !json.Valid(response.Payload) {
		return nil, errFeishuExecution
	}
	current, challenge, err := h.feishuConnection(owner, runnerID)
	if err != nil || current != conn || challenge != session {
		return nil, errFeishuChannel
	}
	return response.Payload, nil
}

// Only an opaque grant goes to a runner. No credential, original link, text,
// workspace, model arguments or fallback runner participates in this call.
func (h *feishuHandlers) runFeishuCLI(ctx context.Context, owner int64, runnerID, mode string, input []byte) ([]byte, error) {
	if owner <= 0 || !domain.ValidFeishuMode(mode) || ctx.Err() != nil {
		return nil, errFeishuExecution
	}
	id := feishucli.GrantID(input)
	if id == "" {
		return nil, feishucli.ErrInvalid
	}
	var out []byte
	var err error
	if runnerID == "" {
		out, err = feishubox.Run(ctx, mode, input)
	} else {
		out, err = h.feishuRPC(ctx, owner, runnerID, domain.RunnerFeishuRequest{Mode: mode, Nonce: id, Input: input})
	}
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil || !feishucli.ValidReply(out, id) {
		return nil, feishucli.ErrInvalid
	}
	return out, nil
}

func (h *feishuHandlers) registerRunnerChecks(g gin.IRouter) {
	g.POST("/runner-check", h.runnerCheck)
}

func (h *feishuHandlers) runnerCheck(c *gin.Context) {
	actor, ok := h.authorize(c)
	if !ok {
		return
	}
	var input struct {
		feishuOwner
		RunnerID string `json:"runnerId"`
		Mode     string `json:"mode"`
	}
	if !feishuInput(c, actor, &input, &input.feishuOwner) {
		return
	}
	if !domain.ValidFeishuMode(input.Mode) || len(input.RunnerID) > 256 {
		feishuError(c, 400, "feishu_input", "请选择 Docker 或系统轻量隔离。")
		return
	}
	if !h.acquire(c) {
		return
	}
	defer func() { <-h.slots }()
	event := newFeishuAudit(actor.id, "runner-check")
	event.RunnerHash, event.Sandbox, event.Stage = feishuAuditHash(input.RunnerID), input.Mode, "isolation"
	defer func() { h.recordAudit(event) }()
	result := h.checkFeishuIsolation(c.Request.Context(), actor.id, input.RunnerID, input.Mode)
	live, ok := h.authorize(c)
	if !ok {
		return
	}
	if live != actor {
		feishuError(c, 403, "feishu_account_changed", "登录状态已变更。")
		return
	}
	event.Success = result.Ready
	c.JSON(http.StatusOK, gin.H{"ownerUserId": actor.id, "runnerId": input.RunnerID, "mode": input.Mode,
		"version": result.Version, "ready": result.Ready, "reason": result.Reason})
}

func (h *feishuHandlers) checkFeishuIsolation(ctx context.Context, owner int64, runnerID, mode string) domain.RunnerFeishuCheck {
	if runnerID == "" {
		err := feishubox.Check(mode)
		return domain.RunnerFeishuCheck{Version: feishucli.Version, Ready: err == nil, Reason: feishubox.CheckReason(err)}
	}
	payload, err := h.feishuRPC(ctx, owner, runnerID, domain.RunnerFeishuRequest{Mode: mode, Check: true, Nonce: rand.Text()})
	switch err {
	case errFeishuMachine:
		return domain.RunnerFeishuCheck{Reason: "runner_unavailable"}
	case errFeishuChannel:
		return domain.RunnerFeishuCheck{Reason: "channel_unavailable"}
	}
	var result domain.RunnerFeishuCheck
	if err != nil || json.Unmarshal(payload, &result) != nil || result.Version != feishucli.Version {
		return domain.RunnerFeishuCheck{Reason: "check_failed"}
	}
	// Never relay an arbitrary runner string to the browser.
	if result.Ready && result.Reason == "" {
		return result
	}
	if !result.Ready {
		switch result.Reason {
		case "cli_unavailable", "docker_unavailable", "native_unavailable", "isolation_failed":
			return result
		}
	}
	return domain.RunnerFeishuCheck{Reason: "check_failed"}
}
