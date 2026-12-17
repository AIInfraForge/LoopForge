package domain

// FeishuAuditEvent deliberately has no free-form message or payload. The four
// fingerprints never contain a raw project, document URL, machine or app ID.
type FeishuAuditEvent struct {
	ID           string `json:"id" gorm:"primaryKey;size:26;index:idx_fs_audit_owner_time,priority:3"`
	OwnerUserID  int64  `json:"-" gorm:"not null;index:idx_fs_audit_owner_time,priority:1"`
	CreatedUS    int64  `json:"createdUs" gorm:"not null;index:idx_fs_audit_owner_time,priority:2;index:idx_fs_audit_time"`
	Action       string `json:"action" gorm:"size:16;not null"`
	Source       string `json:"source" gorm:"size:8;not null"`
	Version      int64  `json:"version" gorm:"not null"`
	Sandbox      string `json:"sandbox" gorm:"size:8;not null"`
	ProjectHash  string `json:"projectHash" gorm:"size:16;not null"`
	ResourceHash string `json:"resourceHash" gorm:"size:16;not null"`
	RunnerHash   string `json:"runnerHash" gorm:"size:16;not null"`
	AppHash      string `json:"appHash" gorm:"size:16;not null"`
	Stage        string `json:"stage" gorm:"size:16;not null"`
	Success      bool   `json:"success" gorm:"not null"`
}

func (FeishuAuditEvent) TableName() string { return "feishu_audit_events" }
