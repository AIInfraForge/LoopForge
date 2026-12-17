package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/feishu"
	"agentflow/internal/feishucli"
	"github.com/gin-gonic/gin"
)

// Explicit user input only. Do not accept a prompt, identity or link generated
// by a document, shared conversation, CLI invocation or model tool call.
type feishuAnalysis struct {
	URL            string   `json:"url"`
	Question       string   `json:"question"`
	ProjectID      string   `json:"projectId"`
	RunnerID       string   `json:"runnerId"`
	Sandbox        string   `json:"sandbox"`
	Model          string   `json:"model"`
	Version        int64    `json:"version"`
	IncludeMedia   bool     `json:"includeMedia"`
	WorkspaceRunID string   `json:"workspaceRunId"`
	Paths          []string `json:"paths"`
}

type feishuAnswer struct {
	Answer         string   `json:"answer"`
	Model          string   `json:"model"`
	Driver         string   `json:"driver"`
	RequestID      string   `json:"requestId"`
	Partial        bool     `json:"partial"`
	Warnings       []string `json:"warnings"`
	ResourceDigest string   `json:"resourceDigest,omitempty"` // encrypted private schedules only
}

type feishuOriginKey struct{}
type feishuOrigin struct{ source, instance string }

func withFeishuOrigin(ctx context.Context, source, instance string) context.Context {
	return context.WithValue(ctx, feishuOriginKey{}, feishuOrigin{source, instance})
}

var (
	errFSChanged     = errors.New("账号、授权、任务或执行环境已变更，请重新确认。")
	errFSProject     = errors.New("请在有权访问的项目内使用私有分析。")
	errFSIsolation   = errors.New("受管飞书 CLI 未就绪或隔离校验失败，请到执行机器查看检查结果。")
	errFSCredentials = errors.New("无法使用本人的飞书应用，请检查启用状态和密钥。")
	errFSSource      = errors.New("文档内容、附件或权限已变化，请重新读取。")
	errFSBusy        = errors.New("飞书分析请求较多，请稍后重试。")
)

func (h *feishuHandlers) analyze(c *gin.Context) {
	actor, ok := h.authorize(c)
	if !ok {
		return
	}
	var input struct {
		feishuOwner
		feishuAnalysis
	}
	if !feishuBoundedInput(c, actor, &input, &input.feishuOwner, 40<<10) {
		return
	}
	req := c.Request
	live := func() bool {
		if req.Context().Err() != nil {
			return false
		}
		current, valid := h.feishuBrowser(req)
		if !valid || current != actor {
			return false
		}
		revoked, err := h.repo.FeishuSessionRevoked(actor.session)
		return err == nil && !revoked
	}
	ctx := withFeishuOrigin(req.Context(), "browser", actor.session)
	answer, err := h.analyzePrivate(ctx, actor.id, input.feishuAnalysis, live)
	if _, ok := h.authorize(c); !ok {
		return
	}
	if err != nil {
		status, code := http.StatusForbidden, "feishu_analysis"
		switch {
		case errors.Is(err, errFSBusy):
			status, code = 429, "feishu_busy"
		case errors.Is(err, errFSChanged):
			status, code = 409, "feishu_version"
		case errors.Is(err, errFSIsolation):
			status, code = 503, "feishu_isolation"
		case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
			feishuError(c, 408, "feishu_timeout", "分析已取消或超时，请重新发起。")
			return
		}
		feishuError(c, status, code, err.Error())
		return
	}
	app, found, dbErr := h.repo.FeishuAppByOwner(actor.id)
	if dbErr != nil || !found || !app.Enabled || app.Version != input.Version {
		feishuError(c, 409, "feishu_version", errFSChanged.Error())
		return
	}
	answer.ResourceDigest = ""
	c.JSON(200, struct {
		Owner   int64  `json:"ownerUserId"`
		AppID   string `json:"appId"`
		Version int64  `json:"version"`
		feishuAnswer
	}{actor.id, app.AppID, app.Version, answer})
}

type analysisIdentity struct {
	user  domain.User
	app   domain.FeishuApp
	scope string
}

// A missing project never becomes a public project. Use the existing membership
// semantics (including viewers and open projects), but never a guest bypass.
func (h *feishuHandlers) analysisIdentity(owner int64, in feishuAnalysis) (analysisIdentity, error) {
	var empty analysisIdentity
	if owner <= 0 || in.ProjectID == "" || len(in.ProjectID) > 256 || in.ProjectID != strings.TrimSpace(in.ProjectID) {
		return empty, errFSProject
	}
	if len(in.RunnerID) > 256 || in.RunnerID != strings.TrimSpace(in.RunnerID) || (in.Sandbox != "native" && in.Sandbox != "docker") {
		return empty, errFSIsolation
	}
	if strings.TrimSpace(in.Question) == "" || len(in.Question) > 16<<10 || len(in.Model) > 256 || strings.ContainsRune(in.Question, 0) {
		return empty, errFeishuModelInput
	}
	if err := feishu.ValidateURL(in.URL); err != nil {
		return empty, errors.New(feishu.PublicError(err))
	}
	user, ok := h.repo.User(owner)
	if !ok || user.Disabled() || user.ID != owner {
		return empty, errFSChanged
	}
	projects, err := h.repo.ProjectMemberships([]string{in.ProjectID})
	p, found := projects[in.ProjectID]
	if err != nil || !found || (p.OwnerID != 0 || len(p.Members) > 0) && !p.HasMember(owner) && !h.repo.IsPlatformAdmin(user.LoginName) {
		return empty, errFSProject
	}
	app, found, err := h.repo.FeishuAppByOwner(owner)
	if err != nil || !found || !app.Enabled || app.Version != in.Version || app.OwnerUserID != owner {
		return empty, errFSChanged
	}
	modelHash, err := feishuModelScope(user, in.Model)
	if err != nil {
		return empty, err
	}
	var runnerIdentity string
	if in.RunnerID != "" {
		runner, exists := h.repo.Runner(in.RunnerID)
		if !exists || runner.OwnerUserID != owner || len(runner.SharedProjectIDs) > 0 || runner.SessionTokenHash == "" {
			return empty, errFSIsolation
		}
		runnerIdentity = feishuHash(runner.SessionTokenHash)
	}
	workspace, err := h.analysisWorkspace(owner, in)
	if err != nil {
		return empty, err
	}
	// Bind once to the user's actual app, provider endpoint/key, machine,
	// question and exact approved sources. Never serialize credentials.
	encoded, _ := json.Marshal([]any{feishucli.Version, owner, app.AppID, app.SecretVersion, modelHash, runnerIdentity, workspace.Generation, in})
	return analysisIdentity{user: user, app: app, scope: feishuHash(string(encoded))}, nil
}

func (h *feishuHandlers) analysisScope(owner int64, in feishuAnalysis) (string, error) {
	id, err := h.analysisIdentity(owner, in)
	return id.scope, err
}
func (h *feishuHandlers) validateAnalysis(owner int64, in feishuAnalysis) error {
	_, err := h.analysisScope(owner, in)
	return err
}

// No prompt, link, file name, text, provider errors or credentials in audit logs.
func (h *feishuHandlers) analyzePrivate(parent context.Context, owner int64, in feishuAnalysis, live func() bool) (answer feishuAnswer, err error) {
	origin, _ := parent.Value(feishuOriginKey{}).(feishuOrigin)
	if live == nil || origin.instance == "" || (origin.source != "browser" && origin.source != "loop") {
		return answer, errFSChanged
	}
	if origin.source == "loop" && (in.IncludeMedia || len(in.Paths) != 0 || in.WorkspaceRunID != "") {
		return answer, errFSChanged
	}
	event := newFeishuAudit(owner, "analyze")
	auditAnalysis(&event, in)
	event.Source = origin.source
	requestID := event.ID
	stage := "authorize"
	defer func() {
		event.Stage, event.Success = stage, err == nil && answer.RequestID == requestID
		h.recordAudit(event)
		log.Printf("feishu analysis request=%s actor=%d source=%s context=%s project=%s resource=%s runner=%s version=%d stage=%s success=%t",
			requestID, owner, origin.source, feishuHash(origin.instance)[:16], feishuHash(in.ProjectID)[:16], feishuHash(in.URL)[:16], feishuHash(in.RunnerID)[:16], in.Version, stage, event.Success)
	}()
	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	default:
		return answer, errFSBusy
	}
	ctx, cancel := context.WithTimeout(parent, 120*time.Second)
	defer cancel()
	if !live() {
		return answer, errFSChanged
	}
	id, err := h.analysisIdentity(owner, in)
	if err != nil {
		return answer, err
	}
	event.AppHash = feishuAuditHash(id.app.AppID)
	stage = "isolation"
	var pinned *runnerControlConn
	var session string
	if in.RunnerID != "" {
		pinned, session, err = h.feishuConnection(owner, in.RunnerID)
		if err != nil {
			return answer, errFSIsolation
		}
	}
	current := func() bool {
		if ctx.Err() != nil || !live() {
			return false
		}
		if pinned != nil {
			conn, active, e := h.feishuConnection(owner, in.RunnerID)
			if e != nil || conn != pinned || active != session {
				return false
			}
		}
		scope, e := h.analysisScope(owner, in)
		return e == nil && scope == id.scope
	}
	scope := []byte(fmt.Sprintf("%s/%s/%s/%s", requestID, origin.source, feishuHash(origin.instance), id.scope))
	lease, frame := feishucli.Issue(scope, in.IncludeMedia)
	defer clear(frame)
	reply, err := h.launch(ctx, owner, in.RunnerID, in.Sandbox, frame)
	if err != nil || lease.Redeem(reply, scope) != nil {
		return answer, errFSIsolation
	}
	if !current() {
		return answer, errFSChanged
	}
	stage = "read"
	code, err := h.analysisCode(ctx, owner, in)
	if err != nil {
		return answer, err
	}
	material, digest, warnings, err := h.analysisMaterial(ctx, id.app, in, current)
	if err != nil {
		return answer, err
	}
	defer material.clearFiles()
	material.Code = code
	if !current() {
		return answer, errFSChanged
	}
	stage = "model"
	text, notes, err := h.privateModelCall(ctx, id.user, in.Model, material, current)
	if err != nil {
		return answer, err
	}
	if len(text) > 256<<10 || strings.TrimSpace(text) == "" {
		return answer, errFeishuModelFailure
	}
	stage = "delivery"
	if !current() {
		return answer, errFSChanged
	}
	if err = h.verifyResource(ctx, owner, in, digest); err != nil {
		return answer, err
	}
	if !current() {
		return answer, errFSChanged
	}
	warnings = append(warnings, notes...)
	return feishuAnswer{Answer: text, RequestID: requestID, Model: in.Model, Driver: in.Sandbox, Warnings: warnings, Partial: len(warnings) > 0, ResourceDigest: digest}, nil
}

// Cancel slow upstream model calls when a browser logs out or an authorization
// is revoked on a different API replica. No streaming token escapes rechecking.
func (h *feishuHandlers) privateModelCall(ctx context.Context, user domain.User, model string, input feishuModelInput, current func() bool) (string, []string, error) {
	call, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(2 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-call.Done():
				return
			case <-tick.C:
				if !current() {
					cancel()
					return
				}
			}
		}
	}()
	text, warnings, err := h.model(call, user, model, input)
	cancel()
	<-done
	if ctx.Err() != nil {
		return "", nil, ctx.Err()
	}
	if !current() {
		return "", nil, errFSChanged
	}
	return text, warnings, err
}
