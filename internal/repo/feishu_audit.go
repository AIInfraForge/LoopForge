package repo

import (
	"errors"
	"regexp"
	"strings"
	"time"

	"agentflow/internal/domain"
)

var (
	ErrFeishuAuditInvalid  = errors.New("invalid Feishu audit event")
	feishuAuditID          = regexp.MustCompile(`^[A-Za-z2-7]{26}$`)
	feishuAuditFingerprint = regexp.MustCompile(`^[0-9a-f]{16}$`)
)

const feishuAuditRetention = 30 * 24 * time.Hour

// Keep the audit channel closed to untrusted free text (including errors,
// model output, document links and request bodies).
func validFeishuAudit(v domain.FeishuAuditEvent) bool {
	if v.OwnerUserID <= 0 || v.Version < 0 || !feishuAuditID.MatchString(v.ID) {
		return false
	}
	switch v.Action {
	case "test", "bind", "rotate", "enable", "disable", "read", "media", "catalog", "runner-check",
		"analyze", "loop-create", "loop-stop", "loop-delete", "loop-result":
	default:
		return false
	}
	if v.Source != "browser" && v.Source != "loop" {
		return false
	}
	switch v.Stage {
	case "", "authorize", "isolation", "read", "model", "delivery", "complete":
	default:
		return false
	}
	if v.Sandbox != "" && v.Sandbox != "docker" && v.Sandbox != "native" {
		return false
	}
	for _, hash := range []string{v.ProjectHash, v.ResourceHash, v.RunnerHash, v.AppHash} {
		if hash != "" && !feishuAuditFingerprint.MatchString(hash) {
			return false
		}
	}
	return true
}

func (r *FeishuRepo) RecordFeishuAudit(event domain.FeishuAuditEvent) error {
	if !validFeishuAudit(event) {
		return ErrFeishuAuditInvalid
	}
	// rand.Text uses upper-case RFC 4648 base32. Canonicalize IDs before
	// inserting so MySQL and SQLite agree on uniqueness and tie ordering.
	event.ID = strings.ToLower(event.ID)
	now, err := r.dbNowUS(r.DB)
	if err != nil {
		return err
	}
	event.CreatedUS = now
	return r.DB.Create(&event).Error
}

func (r *FeishuRepo) RecentFeishuAudit(owner int64) ([]domain.FeishuAuditEvent, error) {
	if owner <= 0 {
		return nil, ErrFeishuAuditInvalid
	}
	items := make([]domain.FeishuAuditEvent, 0)
	err := r.DB.Where("owner_user_id = ? AND created_us >= ?", owner, r.nowUSExpr(-feishuAuditRetention.Microseconds())).
		Order("created_us DESC, id DESC").Limit(50).Find(&items).Error
	return items, err
}

func (r *FeishuRepo) SweepFeishuAudit() error {
	return r.DB.Where("created_us < ?", r.nowUSExpr(-feishuAuditRetention.Microseconds())).Delete(&domain.FeishuAuditEvent{}).Error
}
