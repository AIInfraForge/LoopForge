package domain

// FeishuLoop is an immutable personal schedule, not a shared workflow/run.
// The encrypted input includes the exact project, question, link, execution
// environment and authorization fingerprint. Only the latest answer is kept.
type FeishuLoop struct {
	ID              string `json:"-" gorm:"primaryKey;size:64"`
	OwnerUserID     int64  `json:"-" gorm:"not null;index:idx_fs_loop_owner"`
	AppVersion      int64  `json:"-" gorm:"not null"`
	SealedInput     string `json:"-" gorm:"type:mediumtext;not null"`
	SealedResult    string `json:"-" gorm:"type:mediumtext;not null"`
	IntervalMinutes int    `json:"-" gorm:"not null"`
	ExpiresAtUS     int64  `json:"-" gorm:"not null;index:idx_fs_loop_expiry"`
	CreatedUS       int64  `json:"-" gorm:"not null"`
	NextRunUS       int64  `json:"-" gorm:"not null;index:idx_fs_loop_due"`
	LastRunUS       int64  `json:"-" gorm:"not null"`
	Revision        int64  `json:"-" gorm:"not null"`
	State           string `json:"-" gorm:"size:16;not null"`
}

func (FeishuLoop) TableName() string { return "feishu_private_loops" }

const (
	FeishuLoopPending = "pending"
	FeishuLoopRunning = "running"
	FeishuLoopReady   = "ready"
	FeishuLoopFailed  = "failed"
	FeishuLoopStopped = "stopped"
	FeishuLoopExpired = "expired"
	FeishuLoopRevoked = "revoked"
)

func (l FeishuLoop) Enabled() bool { return l.NextRunUS > 0 }
