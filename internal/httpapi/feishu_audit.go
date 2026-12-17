package httpapi

import (
	"crypto/rand"
	"log"
	"strings"

	"agentflow/internal/domain"
	"github.com/gin-gonic/gin"
)

// Only record operations from an authenticated owner after the stale-tab
// check. Do not pass request/response objects, error messages or model IDs to
// the audit repository. Identifiers are useful for correlation as hashes.
func feishuAuditHash(value string) string {
	if value == "" {
		return ""
	}
	return feishuHash(value)[:16]
}

func newFeishuAudit(owner int64, action string) domain.FeishuAuditEvent {
	return domain.FeishuAuditEvent{ID: strings.ToLower(rand.Text()), OwnerUserID: owner, Source: "browser", Action: action}
}

func auditAnalysis(event *domain.FeishuAuditEvent, in feishuAnalysis) {
	event.ProjectHash = feishuAuditHash(in.ProjectID)
	event.ResourceHash = feishuAuditHash(in.URL)
	event.RunnerHash = feishuAuditHash(in.RunnerID)
	if domain.ValidFeishuMode(in.Sandbox) {
		event.Sandbox = in.Sandbox
	}
	event.Version = max(0, in.Version)
}

func (h *feishuHandlers) recordAudit(event domain.FeishuAuditEvent) {
	// Avoid retrying a completed, possibly billable operation on a logging
	// failure. The server log retains the correlation ID for diagnosis.
	if err := h.repo.RecordFeishuAudit(event); err != nil {
		log.Printf("feishu audit unavailable request=%s action=%s", event.ID, event.Action)
	}
}

func (h *feishuHandlers) finishAudit(c *gin.Context, event *domain.FeishuAuditEvent) {
	status := c.Writer.Status()
	event.Success = c.Writer.Written() && !c.IsAborted() && status >= 200 && status < 300
	if event.Success {
		event.Stage = "complete"
	}
	h.recordAudit(*event)
}

func (h *feishuHandlers) recentAudit(c *gin.Context) {
	actor, ok := h.authorize(c)
	if !ok {
		return
	}
	events, err := h.repo.RecentFeishuAudit(actor.id)
	if err != nil {
		feishuStoreError(c, err)
		return
	}
	if again, ok := h.authorize(c); !ok {
		return
	} else if again != actor {
		feishuError(c, 403, "feishu_account_changed", "登录状态已变更。")
		return
	}
	if events == nil {
		events = []domain.FeishuAuditEvent{}
	}
	c.JSON(200, gin.H{"ownerUserId": actor.id, "events": events})
}
