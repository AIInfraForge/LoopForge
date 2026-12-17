package repo

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"agentflow/internal/domain"

	"gorm.io/gorm"
)

var (
	ErrFeishuConflict     = errors.New("feishu application binding conflict")
	ErrFeishuVerification = errors.New("feishu verification is invalid or expired")
)

type FeishuRepo struct{ *deps }

// A first claim and a permanent binding share both unique keys. Version zero
// is never readable by a consumer. Once committed the row is never deleted,
// even when disabled. A rotation only stages a replacement in pending_secret.
type feishuAppRow struct {
	OwnerUserID   int64     `gorm:"column:owner_user_id;primaryKey;autoIncrement:false"`
	AppID         string    `gorm:"column:app_id;size:128;not null;uniqueIndex:uq_feishu_app_id"`
	SecretVersion int64     `gorm:"column:secret_version;not null"`
	SealedSecret  string    `gorm:"column:sealed_secret;type:text;not null"`
	Enabled       bool      `gorm:"column:enabled;not null"`
	Version       int64     `gorm:"column:version;not null"`
	Updated       time.Time `gorm:"column:updated_at;not null"`
	TicketHash    string    `gorm:"column:ticket_hash;size:64;not null"`
	PendingSecret string    `gorm:"column:pending_secret;type:text;not null"`
	ExpiresAtUS   int64     `gorm:"column:expires_at_us;not null;index:idx_feishu_expiry"`
}

func (feishuAppRow) TableName() string { return "feishu_app_bindings" }

func (row feishuAppRow) binding() domain.FeishuApp {
	return domain.FeishuApp{
		OwnerUserID: row.OwnerUserID, AppID: row.AppID, SealedSecret: row.SealedSecret,
		Enabled: row.Enabled, SecretVersion: row.SecretVersion, Version: row.Version, UpdatedAt: row.Updated.UTC(),
	}
}

func (r *FeishuRepo) FeishuAppByOwner(owner int64) (domain.FeishuApp, bool, error) {
	if owner <= 0 {
		return domain.FeishuApp{}, false, nil
	}
	var row feishuAppRow
	err := r.DB.Omit("pending_secret", "ticket_hash", "expires_at_us").
		Where("owner_user_id = ? AND version > 0", owner).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.FeishuApp{}, false, nil
	}
	if err != nil {
		return domain.FeishuApp{}, false, err
	}
	return row.binding(), true, nil
}

func validFeishuDigest(hash string) bool {
	if len(hash) != 2*sha256.Size || hash != strings.ToLower(hash) {
		return false
	}
	_, err := hex.DecodeString(hash)
	return err == nil
}

// Check the non-secret metadata of historical connectors, including disabled
// ones. Older imports may have saved app_id or a top-level App ID. No foreign
// user's credential is opened or returned, even to verify a potential claim.
func checkLegacyFeishuOwner(tx *gorm.DB, owner int64, appID string) error {
	rows, err := tx.Model(&knowledgeConnectorRow{}).Select("config_json").
		Where("owner_user_id <> ? AND LOWER(TRIM(type)) = ?", owner, domain.ConnectorTypeFeishu).Rows()
	if err != nil {
		return err
	}
	defer rows.Close()
	type appKeys struct {
		ID    string `json:"appId"`
		AltID string `json:"app_id"`
	}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return err
		}
		if len(raw) == 0 {
			continue
		}
		var cfg struct {
			appKeys
			Extra appKeys `json:"extra"`
		}
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return ErrFeishuConflict
		}
		for _, key := range []string{cfg.Extra.ID, cfg.Extra.AltID, cfg.ID, cfg.AltID} {
			if strings.EqualFold(strings.TrimSpace(key), appID) {
				return ErrFeishuConflict
			}
		}
	}
	return rows.Err()
}

// writeFeishuApp locks one owner's slot. A concurrent first claim by another
// owner is resolved by the unique app_id index, never by a read-then-upsert.
func (r *FeishuRepo) writeFeishuApp(owner int64, edit func(*gorm.DB, *feishuAppRow) error) (domain.FeishuApp, error) {
	if owner <= 0 {
		return domain.FeishuApp{}, ErrFeishuConflict
	}
	var binding domain.FeishuApp
	err := RetryDeadlock(func() error {
		return r.DB.Transaction(func(tx *gorm.DB) error {
			var row feishuAppRow
			err := r.locking(tx).Where("owner_user_id = ?", owner).Take(&row).Error
			missing := errors.Is(err, gorm.ErrRecordNotFound)
			if err != nil && !missing {
				return err
			}
			version := row.Version
			if err := edit(tx, &row); err != nil {
				return err
			}
			if missing {
				row.OwnerUserID = owner
				if err := tx.Create(&row).Error; err != nil {
					return err
				}
			} else {
				res := tx.Model(&feishuAppRow{}).Where("owner_user_id = ? AND version = ?", owner, version).
					Select("*").Omit("owner_user_id").Updates(&row)
				if res.Error != nil {
					return res.Error
				}
				if res.RowsAffected != 1 {
					return ErrFeishuConflict
				}
			}
			binding = row.binding()
			return nil
		})
	})
	if errors.Is(err, gorm.ErrDuplicatedKey) {
		err = ErrFeishuConflict
	}
	if err != nil {
		return domain.FeishuApp{}, err
	}
	return binding, nil
}

// ReserveFeishuApp is called before contacting Feishu. Only the latest test
// by the owner can be committed. The one-time plaintext ticket stays outside
// persistence and must only be disclosed after successful verification.
func (r *FeishuRepo) ReserveFeishuApp(owner int64, appID, ticketHash, sealedSecret string, expectedVersion int64, expires time.Time) error {
	appID = strings.ToLower(strings.TrimSpace(appID))
	if owner <= 0 || appID == "" || len(appID) > 128 || expectedVersion < 0 {
		return ErrFeishuConflict
	}
	if !validFeishuDigest(ticketHash) || strings.TrimSpace(sealedSecret) == "" {
		return ErrFeishuVerification
	}
	if err := r.cleanupFeishuClaims(); err != nil {
		return err
	}
	_, err := r.writeFeishuApp(owner, func(tx *gorm.DB, row *feishuAppRow) error {
		if row.Version != expectedVersion || row.Version > 0 && row.AppID != appID {
			return ErrFeishuConflict
		}
		if err := checkLegacyFeishuOwner(tx, owner, appID); err != nil {
			return err
		}
		now, err := r.dbNowUS(tx)
		if err != nil {
			return err
		}
		if expires.UnixMicro() <= now {
			return ErrFeishuVerification
		}
		if row.Version == 0 {
			row.Updated = time.UnixMicro(now).UTC().Truncate(time.Millisecond)
		}
		row.AppID, row.TicketHash, row.PendingSecret, row.ExpiresAtUS = appID, ticketHash, sealedSecret, expires.UnixMicro()
		return nil
	})
	return err
}

// expireFeishuClaims removes only the affected provisional rows. For an
// already bound app it clears only the pending replacement. Both statements
// recheck the original predicate to protect a newer test or commit.
func (r *FeishuRepo) expireFeishuClaims(filter string, args ...any) error {
	return RetryDeadlock(func() error {
		if err := r.DB.Where(filter, args...).Where("version = 0").Delete(&feishuAppRow{}).Error; err != nil {
			return err
		}
		return r.DB.Model(&feishuAppRow{}).Where(filter, args...).Where("version > 0").
			Updates(map[string]any{"pending_secret": "", "ticket_hash": "", "expires_at_us": 0}).Error
	})
}

// CleanupFeishuReservations purges both types of short-lived state, including
// for accounts that have made no further requests since testing or logout.
func (r *FeishuRepo) CleanupFeishuReservations() error {
	if err := r.cleanupFeishuClaims(); err != nil {
		return err
	}
	return r.cleanupFeishuSessions()
}

func (r *FeishuRepo) cleanupFeishuClaims() error {
	return r.expireFeishuClaims("expires_at_us > 0 AND expires_at_us <= " + r.dbNowUSSQL())
}

func (r *FeishuRepo) CancelFeishuReservation(owner int64, ticketHash string) error {
	if owner <= 0 || !validFeishuDigest(ticketHash) {
		return ErrFeishuVerification
	}
	return r.expireFeishuClaims("owner_user_id = ? AND ticket_hash = ?", owner, ticketHash)
}

// advance also invalidates any outstanding test if the user changes state.
func (row *feishuAppRow) advance(now int64) {
	row.Version++
	row.Updated = time.UnixMicro(now).UTC().Truncate(time.Millisecond)
	row.TicketHash, row.PendingSecret, row.ExpiresAtUS = "", "", 0
}

func (r *FeishuRepo) CommitFeishuApp(owner int64, ticketHash string, rotate bool) (domain.FeishuApp, error) {
	if owner <= 0 || !validFeishuDigest(ticketHash) {
		return domain.FeishuApp{}, ErrFeishuVerification
	}
	if err := r.cleanupFeishuClaims(); err != nil {
		return domain.FeishuApp{}, err
	}
	return r.writeFeishuApp(owner, func(tx *gorm.DB, row *feishuAppRow) error {
		if row.TicketHash != ticketHash || row.PendingSecret == "" {
			return ErrFeishuVerification
		}
		if rotate != (row.Version > 0) {
			return ErrFeishuConflict
		}
		if err := checkLegacyFeishuOwner(tx, owner, row.AppID); err != nil {
			return err
		}
		now, err := r.dbNowUS(tx)
		if err != nil {
			return err
		}
		if row.ExpiresAtUS <= now {
			return ErrFeishuVerification
		}
		row.SealedSecret = row.PendingSecret
		row.SecretVersion = row.Version + 1
		if !rotate {
			row.Enabled = true
		}
		row.advance(now)
		return nil
	})
}

func (r *FeishuRepo) SetFeishuAppEnabled(owner, version int64, enabled bool) (domain.FeishuApp, error) {
	return r.writeFeishuApp(owner, func(tx *gorm.DB, row *feishuAppRow) error {
		if version <= 0 || row.Version != version {
			return ErrFeishuConflict
		}
		now, err := r.dbNowUS(tx)
		if err != nil {
			return err
		}
		row.Enabled = enabled
		row.advance(now)
		return nil
	})
}
