package repo

import (
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type feishuRevokedSessionRow struct {
	SessionHash string `gorm:"column:session_hash;size:64;primaryKey"`
	ExpiresAtUS int64  `gorm:"column:expires_at_us;not null;index:idx_feishu_session_expiry"`
}

func (feishuRevokedSessionRow) TableName() string { return "feishu_revoked_sessions" }

// HasFeishuAppClaim allows logout to cover a pending first verification
// without exposing either the candidate or the committed credential.
func (r *FeishuRepo) HasFeishuAppClaim(owner int64) (bool, error) {
	if owner <= 0 {
		return false, nil
	}
	var n int64
	err := r.DB.Model(&feishuAppRow{}).Where("owner_user_id = ? AND (version > 0 OR expires_at_us > "+r.dbNowUSSQL()+")", owner).Count(&n).Error
	return n > 0, err
}

// RevokeFeishuSession stores only the digest. If two API instances handle
// logout concurrently, the shorter expiry must not undo the longer one.
func (r *FeishuRepo) RevokeFeishuSession(sessionHash string, expires time.Time) error {
	if !validFeishuDigest(sessionHash) || expires.IsZero() {
		return ErrFeishuVerification
	}
	us := expires.UnixMicro()
	row := feishuRevokedSessionRow{SessionHash: sessionHash, ExpiresAtUS: us}
	err := r.DB.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "session_hash"}},
		DoUpdates: clause.Assignments(map[string]any{
			"expires_at_us": gorm.Expr("CASE WHEN expires_at_us < ? THEN ? ELSE expires_at_us END", us, us),
		}),
	}).Create(&row).Error
	if err != nil {
		return err
	}
	return r.cleanupFeishuSessions()
}

func (r *FeishuRepo) cleanupFeishuSessions() error {
	return r.DB.Where("expires_at_us <= " + r.dbNowUSSQL()).Delete(&feishuRevokedSessionRow{}).Error
}

func (r *FeishuRepo) FeishuSessionRevoked(sessionHash string) (bool, error) {
	if !validFeishuDigest(sessionHash) {
		return false, ErrFeishuVerification
	}
	var n int64
	err := r.DB.Model(&feishuRevokedSessionRow{}).Where("session_hash = ? AND expires_at_us > "+r.dbNowUSSQL(), sessionHash).Count(&n).Error
	return n > 0, err
}
