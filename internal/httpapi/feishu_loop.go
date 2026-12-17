package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"agentflow/internal/credcrypt"
	"agentflow/internal/domain"
	"agentflow/internal/feishu"
	"agentflow/internal/repo"

	"github.com/gin-gonic/gin"
)

// The scheduler uses the same personal analysis and provider checks as the
// interactive reader. No workflow ID, recipient or inherited grant is accepted.
type feishuLoopRuntime interface {
	analysisScope(int64, feishuAnalysis) (string, error)
	checkFeishuIsolation(context.Context, int64, string, string) domain.RunnerFeishuCheck
	analyzePrivate(context.Context, int64, feishuAnalysis, func() bool) (feishuAnswer, error)
	verifyResource(context.Context, int64, feishuAnalysis, ...string) error
}

func (h *feishuHandlers) registerLoops(g gin.IRouter) {
	h.registerLoopRoutes(g, h)
}

func (h *feishuHandlers) registerLoopRoutes(g gin.IRouter, runtime feishuLoopRuntime) {
	g.GET("/loops", func(c *gin.Context) { h.listLoops(c, runtime) })
	g.POST("/loops", func(c *gin.Context) { h.createLoop(c, runtime) })
	g.POST("/loops/:id/stop", h.loopAction(false))
	g.POST("/loops/:id/delete", h.loopAction(true))
	g.POST("/loops/:id/result", func(c *gin.Context) { h.loopResult(c, runtime) })
}

type feishuLoopGrant struct {
	Input feishuAnalysis
	Scope string
}

// Binding ciphertext to the owner, immutable schedule and application prevents
// moving a grant between jobs. A result is also tied to its exact run and input.
func loopGrantAAD(v domain.FeishuLoop) string {
	return fmt.Sprintf("feishu-loop/v1/%d/%s/%d/%d/%d", v.OwnerUserID, v.ID, v.AppVersion, v.IntervalMinutes, v.ExpiresAtUS)
}

func loopResultAAD(v domain.FeishuLoop) string {
	return fmt.Sprintf("%s/answer/%d/%s", loopGrantAAD(v), v.Revision, feishuHash(v.SealedInput))
}

func sealLoopData(keys *credcrypt.Keyring, data any, aad string) (string, error) {
	raw, err := json.Marshal(data)
	if err != nil {
		return "", err
	}
	defer clear(raw)
	return keys.Seal(raw, aad)
}

func openLoopData(keys *credcrypt.Keyring, sealed, aad string, dst any) bool {
	raw, err := keys.Open(sealed, aad)
	if err != nil {
		return false
	}
	defer clear(raw)
	return json.Unmarshal(raw, dst) == nil
}

func (grant feishuLoopGrant) valid(runtime feishuLoopRuntime, v domain.FeishuLoop) bool {
	in := grant.Input
	if grant.Scope == "" || in.Version != v.AppVersion || in.IncludeMedia || len(in.Paths) != 0 || in.WorkspaceRunID != "" || in.ProjectID == "" || in.Question == "" || in.Model == "" {
		return false
	}
	current, err := runtime.analysisScope(v.OwnerUserID, in)
	return err == nil && current == grant.Scope
}

func loopDenied(c *gin.Context) {
	feishuError(c, 403, "feishu_loop_denied", "任务已停止、授权已变化或原文不可用。请核对任务和文档权限。")
}

// The creation payload is a strict subset of interactive analysis. A recurring
// job can use one fixed document, never a changing checkout or attached files.
func (h *feishuHandlers) createLoop(c *gin.Context, runtime feishuLoopRuntime) {
	actor, ok := h.authorize(c)
	if !ok {
		return
	}
	var input struct {
		feishuOwner
		URL             string    `json:"url"`
		Question        string    `json:"question"`
		ProjectID       string    `json:"projectId"`
		RunnerID        string    `json:"runnerId"`
		Sandbox         string    `json:"sandbox"`
		Model           string    `json:"model"`
		Version         int64     `json:"version"`
		IntervalMinutes int       `json:"intervalMinutes"`
		ExpiresAt       time.Time `json:"expiresAt"`
	}
	if !feishuBoundedInput(c, actor, &input, &input.feishuOwner, 40<<10) {
		return
	}
	in := feishuAnalysis{URL: strings.TrimSpace(input.URL), Question: strings.TrimSpace(input.Question), ProjectID: strings.TrimSpace(input.ProjectID),
		RunnerID: strings.TrimSpace(input.RunnerID), Sandbox: strings.TrimSpace(input.Sandbox), Model: strings.TrimSpace(input.Model), Version: input.Version}
	if in.ProjectID == "" || in.Model == "" || in.Question == "" || in.Version <= 0 || feishu.ValidateURL(in.URL) != nil || (in.Sandbox != "docker" && in.Sandbox != "native") {
		feishuError(c, 400, "feishu_loop_input", "请选择项目、执行环境和个人模型，并填写固定飞书链接及问题。")
		return
	}
	event := newFeishuAudit(actor.id, "loop-create")
	auditAnalysis(&event, in)
	defer h.finishAudit(c, &event)
	v := domain.FeishuLoop{ID: rand.Text(), OwnerUserID: actor.id, AppVersion: in.Version, IntervalMinutes: input.IntervalMinutes, ExpiresAtUS: input.ExpiresAt.UnixMicro()}
	if !h.acquire(c) {
		return
	}
	defer func() { <-h.slots }()
	scope, err := runtime.analysisScope(actor.id, in)
	if err != nil || scope == "" {
		feishuError(c, 403, "feishu_loop_scope", "请检查当前项目、应用、本人执行机器和个人模型配置。")
		return
	}
	keys, err := credcrypt.FromEnv()
	if err != nil || keys == nil {
		feishuConfigError(c)
		return
	}
	grant := feishuLoopGrant{Input: in, Scope: scope}
	v.SealedInput, err = sealLoopData(keys, grant, loopGrantAAD(v))
	if err != nil {
		feishuConfigError(c)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), time.Minute)
	defer cancel()
	event.Stage = "isolation"
	if !runtime.checkFeishuIsolation(ctx, actor.id, in.RunnerID, in.Sandbox).Ready {
		feishuError(c, 503, "feishu_isolation", errFSIsolation.Error())
		return
	}
	if !h.live(c, actor, v.AppVersion) {
		return
	}
	event.Stage = "read"
	if runtime.verifyResource(ctx, actor.id, in) != nil || ctx.Err() != nil || !grant.valid(runtime, v) {
		loopDenied(c)
		return
	}
	if !h.live(c, actor, v.AppVersion) {
		return
	}
	err = h.repo.CreateFeishuLoop(v)
	switch {
	case errors.Is(err, repo.ErrFeishuLoopTime):
		feishuError(c, 400, "feishu_loop_time", "周期须为 15 分钟至 7 天。截止时间须在一个周期之后，且不超过 90 天。")
	case errors.Is(err, repo.ErrFeishuLoopLimit):
		feishuError(c, 409, "feishu_loop_limit", fmt.Sprintf("最多保留 %d 个私有任务，请先删除不需要的任务。", repo.FeishuLoopLimit))
	case err != nil:
		feishuStoreError(c, err)
	default:
		c.JSON(200, gin.H{"ownerUserId": actor.id, "id": v.ID})
	}
}

func (h *feishuHandlers) listLoops(c *gin.Context, runtime feishuLoopRuntime) {
	actor, ok := h.authorize(c)
	if !ok {
		return
	}
	tasks, err := h.repo.FeishuLoops(actor.id)
	if err != nil {
		feishuStoreError(c, err)
		return
	}
	keys, _ := credcrypt.FromEnv()
	items := make([]gin.H, 0, len(tasks))
	for _, v := range tasks {
		item := gin.H{"id": v.ID, "state": v.State, "enabled": v.Enabled(), "intervalMinutes": v.IntervalMinutes,
			"expiresAt": time.UnixMicro(v.ExpiresAtUS).UTC(), "hasResult": false}
		items = append(items, item)
		if v.LastRunUS > 0 {
			item["lastRunAt"] = time.UnixMicro(v.LastRunUS).UTC()
		}
		if !v.Enabled() {
			continue
		}
		current, err := h.repo.CurrentFeishuLoop(v)
		if err != nil {
			feishuStoreError(c, err)
			return
		}
		if !current {
			item["enabled"], item["state"] = false, domain.FeishuLoopRevoked
			if time.Now().UnixMicro() >= v.ExpiresAtUS {
				item["state"] = domain.FeishuLoopExpired
			}
			continue
		}
		var grant feishuLoopGrant
		if keys == nil || !openLoopData(keys, v.SealedInput, loopGrantAAD(v), &grant) {
			item["state"] = "unavailable"
			continue
		}
		if !grant.valid(runtime, v) {
			// A read-only listing must not erase data on a transient lookup
			// failure. Hide all content and let the owner stop or delete it.
			// A worker independently fences invalid grants before execution.
			item["state"] = domain.FeishuLoopRevoked
			continue
		}
		in := grant.Input
		project, found := h.repo.Project(in.ProjectID)
		if !found {
			item["state"] = "unavailable"
			continue
		}
		item["projectId"], item["projectName"] = in.ProjectID, project.Name
		item["url"], item["question"] = in.URL, in.Question
		item["runnerId"], item["sandbox"], item["model"] = in.RunnerID, in.Sandbox, in.Model
		item["hasResult"] = v.State == domain.FeishuLoopReady
		if v.State != domain.FeishuLoopRunning {
			item["nextRunAt"] = time.UnixMicro(v.NextRunUS).UTC()
		}
	}
	if _, ok := h.authorize(c); !ok {
		return
	}
	c.JSON(200, gin.H{"ownerUserId": actor.id, "items": items})
}

func (h *feishuHandlers) loopAction(remove bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		actor, ok := h.authorize(c)
		if !ok {
			return
		}
		var owner feishuOwner
		if !feishuInput(c, actor, &owner, &owner) {
			return
		}
		id := c.Param("id")
		event := newFeishuAudit(actor.id, "loop-stop")
		defer h.finishAudit(c, &event)
		action := h.repo.StopFeishuLoop
		if remove {
			event.Action = "loop-delete"
			action = h.repo.DeleteFeishuLoop
		}
		changed, err := action(actor.id, id)
		if err != nil {
			feishuStoreError(c, err)
			return
		}
		if !changed {
			feishuError(c, 404, "feishu_loop_missing", "任务已停止或不存在，请刷新。")
			return
		}
		c.JSON(200, gin.H{"ownerUserId": actor.id, "id": id})
	}
}

func (h *feishuHandlers) loopResult(c *gin.Context, runtime feishuLoopRuntime) {
	actor, ok := h.authorize(c)
	if !ok {
		return
	}
	var owner feishuOwner
	if !feishuInput(c, actor, &owner, &owner) || !h.acquire(c) {
		return
	}
	defer func() { <-h.slots }()
	event := newFeishuAudit(actor.id, "loop-result")
	defer h.finishAudit(c, &event)
	v, found, err := h.repo.FeishuLoopResult(actor.id, c.Param("id"))
	if err != nil {
		feishuStoreError(c, err)
		return
	}
	if !found {
		loopDenied(c)
		return
	}
	keys, err := credcrypt.FromEnv()
	var grant feishuLoopGrant
	var answer feishuAnswer
	if err != nil || keys == nil || !openLoopData(keys, v.SealedInput, loopGrantAAD(v), &grant) ||
		!openLoopData(keys, v.SealedResult, loopResultAAD(v), &answer) {
		feishuConfigError(c)
		return
	}
	if !grant.valid(runtime, v) {
		_ = h.repo.RevokeFeishuLoop(v)
		loopDenied(c)
		return
	}
	auditAnalysis(&event, grant.Input)
	ctx, cancel := context.WithTimeout(c.Request.Context(), time.Minute)
	defer cancel()
	if answer.ResourceDigest == "" || runtime.verifyResource(ctx, actor.id, grant.Input, answer.ResourceDigest) != nil || ctx.Err() != nil {
		loopDenied(c)
		return
	}
	if !grant.valid(runtime, v) {
		loopDenied(c)
		return
	}
	if !h.live(c, actor, v.AppVersion) {
		return
	}
	current, err := h.repo.CurrentFeishuLoop(v)
	if err != nil {
		feishuStoreError(c, err)
		return
	}
	if !current {
		loopDenied(c)
		return
	}
	c.JSON(200, gin.H{"ownerUserId": actor.id, "id": v.ID, "answer": answer.Answer, "model": answer.Model,
		"partial": answer.Partial, "warnings": answer.Warnings, "lastRunAt": time.UnixMicro(v.LastRunUS).UTC()})
}
