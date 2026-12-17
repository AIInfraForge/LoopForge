package domain

import "time"

// FeishuApp is the committed application of one user, independent of projects.
// Version changes on credential rotation and on every enable/disable operation.
type FeishuApp struct {
	OwnerUserID   int64     `json:"ownerUserId"`
	AppID         string    `json:"appId"`
	SecretVersion int64     `json:"-"` // version at last binding or rotation
	SealedSecret  string    `json:"-"`
	Enabled       bool      `json:"enabled"`
	Version       int64     `json:"version"`
	UpdatedAt     time.Time `json:"updatedAt"`
}
