package repo

import (
	"errors"
	"time"

	"agentflow/internal/credcrypt"
	"agentflow/internal/domain"

	"gorm.io/gorm"
)

var (
	ErrFeishuLoopLimit = errors.New("private Feishu schedule limit reached")
	ErrFeishuLoopTime  = errors.New("invalid private Feishu schedule")
)

const (
	FeishuLoopLimit = 20
	FeishuLoopLease = 12 * time.Minute
	// Repeat this predicate at claim, publication and read time. An old
	// schedule can never resume by disabling and then re-enabling the app.
	feishuLoopAuthorized = `EXISTS (SELECT 1 FROM feishu_app_bindings b
		JOIN users u ON u.id = b.owner_user_id AND u.disabled_at IS NULL
		WHERE b.owner_user_id = feishu_private_loops.owner_user_id
		AND b.version = feishu_private_loops.app_version AND b.enabled = 1)`
)

// The app's row lock serializes creation with credential changes and the
// per-account quota. Never accept client-supplied state, answers or leases.
func (r *FeishuRepo) CreateFeishuLoop(v domain.FeishuLoop) error {
	if v.OwnerUserID <= 0 || v.AppVersion <= 0 || v.ID == "" || len(v.ID) > 64 || !credcrypt.IsSealed(v.SealedInput) {
		return ErrFeishuConflict
	}
	return RetryDeadlock(func() error {
		return r.DB.Transaction(func(tx *gorm.DB) error {
			var app feishuAppRow
			err := r.locking(tx).Select("version", "enabled").Where("owner_user_id = ?", v.OwnerUserID).Take(&app).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrFeishuConflict
			}
			if err != nil {
				return err
			}
			if !app.Enabled || app.Version != v.AppVersion {
				return ErrFeishuConflict
			}
			var count int64
			if err := tx.Model(&userRow{}).Where("id = ? AND disabled_at IS NULL", v.OwnerUserID).Count(&count).Error; err != nil {
				return err
			}
			if count != 1 {
				return ErrFeishuConflict
			}
			if err := tx.Model(&domain.FeishuLoop{}).Where("owner_user_id = ?", v.OwnerUserID).Count(&count).Error; err != nil {
				return err
			}
			if count >= FeishuLoopLimit {
				return ErrFeishuLoopLimit
			}
			now, err := r.dbNowUS(tx)
			if err != nil {
				return err
			}
			if v.IntervalMinutes < 15 || v.IntervalMinutes > 7*24*60 ||
				v.ExpiresAtUS <= now+int64(v.IntervalMinutes)*time.Minute.Microseconds() ||
				v.ExpiresAtUS > now+(90*24*time.Hour).Microseconds() {
				return ErrFeishuLoopTime
			}
			v.CreatedUS, v.NextRunUS, v.LastRunUS = now, now, 0
			v.State, v.SealedResult, v.Revision = domain.FeishuLoopPending, "", 0
			return tx.Create(&v).Error
		})
	})
}

func (r *FeishuRepo) FeishuLoops(owner int64) ([]domain.FeishuLoop, error) {
	var tasks []domain.FeishuLoop
	err := r.DB.Omit("sealed_result").Where("owner_user_id = ?", owner).Order("created_us DESC, id").Find(&tasks).Error
	return tasks, err
}

func (r *FeishuRepo) activeFeishuLoops(db *gorm.DB) *gorm.DB {
	return db.Model(&domain.FeishuLoop{}).Where("next_run_us > 0 AND expires_at_us > " + r.dbNowUSSQL()).Where(feishuLoopAuthorized)
}

func (r *FeishuRepo) FeishuLoopResult(owner int64, id string) (domain.FeishuLoop, bool, error) {
	var v domain.FeishuLoop
	err := r.activeFeishuLoops(r.DB).Where("owner_user_id = ? AND id = ? AND state = ?", owner, id, domain.FeishuLoopReady).Take(&v).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.FeishuLoop{}, false, nil
	}
	return v, err == nil, err
}

// CurrentFeishuLoop also checks the worker's lease. Rechecking after a slow
// provider call or media transfer prevents release of a superseded answer.
func (r *FeishuRepo) CurrentFeishuLoop(v domain.FeishuLoop) (bool, error) {
	q := r.activeFeishuLoops(r.DB).Where("owner_user_id = ? AND id = ? AND revision = ? AND state = ?",
		v.OwnerUserID, v.ID, v.Revision, v.State)
	if v.State == domain.FeishuLoopRunning {
		q = q.Where("next_run_us > " + r.dbNowUSSQL())
	}
	var n int64
	err := q.Count(&n).Error
	return n == 1, err
}

// A claim replaces the last answer. If a process disappears its lease can be
// reclaimed. The former worker cannot publish under the replacement revision.
func (r *FeishuRepo) ClaimFeishuLoop() (domain.FeishuLoop, bool, error) {
	var out domain.FeishuLoop
	err := RetryDeadlock(func() error {
		out = domain.FeishuLoop{}
		return r.DB.Transaction(func(tx *gorm.DB) error {
			var v domain.FeishuLoop
			err := r.locking(r.activeFeishuLoops(tx)).Omit("sealed_result").
				Where("next_run_us <= " + r.dbNowUSSQL()).Order("next_run_us, id").Take(&v).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			now, err := r.dbNowUS(tx)
			if err != nil {
				return err
			}
			v.NextRunUS = min(v.ExpiresAtUS, now+FeishuLoopLease.Microseconds())
			res := r.activeFeishuLoops(tx).Where("id = ? AND revision = ? AND next_run_us <= ?", v.ID, v.Revision, now).
				Updates(map[string]any{"revision": v.Revision + 1, "state": domain.FeishuLoopRunning, "next_run_us": v.NextRunUS, "sealed_result": ""})
			if res.Error == nil && res.RowsAffected == 1 {
				v.Revision++
				v.State = domain.FeishuLoopRunning
				out = v
			}
			return res.Error
		})
	})
	return out, err == nil && out.ID != "", err
}

// An empty result records a failed attempt without retaining upstream errors,
// source data or an answer from a previous attempt.
func (r *FeishuRepo) FinishFeishuLoop(v domain.FeishuLoop, sealed string) (bool, error) {
	state := domain.FeishuLoopFailed
	if sealed != "" {
		if !credcrypt.IsSealed(sealed) {
			return false, ErrFeishuConflict
		}
		state = domain.FeishuLoopReady
	}
	q := r.activeFeishuLoops(r.DB).Where("owner_user_id = ? AND id = ? AND revision = ? AND state = ? AND next_run_us > "+r.dbNowUSSQL(),
		v.OwnerUserID, v.ID, v.Revision, domain.FeishuLoopRunning)
	res := q.Updates(map[string]any{"state": state, "sealed_result": sealed, "last_run_us": r.nowUSExpr(0),
		"next_run_us": gorm.Expr(r.dbNowUSSQL()+" + interval_minutes * ?", time.Minute.Microseconds())})
	return res.RowsAffected == 1, res.Error
}

func closeFeishuLoop(q *gorm.DB, state string) (bool, error) {
	res := q.Where("next_run_us > 0").Updates(map[string]any{
		"state": state, "next_run_us": 0, "revision": gorm.Expr("revision + 1"), "sealed_input": "", "sealed_result": "",
	})
	return res.RowsAffected > 0, res.Error
}

func (r *FeishuRepo) StopFeishuLoop(owner int64, id string) (bool, error) {
	return closeFeishuLoop(r.DB.Model(&domain.FeishuLoop{}).Where("owner_user_id = ? AND id = ?", owner, id), domain.FeishuLoopStopped)
}

func (r *FeishuRepo) RevokeFeishuLoop(v domain.FeishuLoop) error {
	q := r.DB.Model(&domain.FeishuLoop{}).Where("owner_user_id = ? AND id = ? AND revision = ? AND state = ?", v.OwnerUserID, v.ID, v.Revision, v.State)
	_, err := closeFeishuLoop(q, domain.FeishuLoopRevoked)
	return err
}

func (r *FeishuRepo) DeleteFeishuLoop(owner int64, id string) (bool, error) {
	res := r.DB.Where("owner_user_id = ? AND id = ?", owner, id).Delete(&domain.FeishuLoop{})
	return res.RowsAffected == 1, res.Error
}

func (r *FeishuRepo) SweepFeishuLoops() error {
	return RetryDeadlock(func() error {
		q := r.DB.Model(&domain.FeishuLoop{})
		if _, err := closeFeishuLoop(q.Session(&gorm.Session{}).Where("expires_at_us <= "+r.dbNowUSSQL()), domain.FeishuLoopExpired); err != nil {
			return err
		}
		_, err := closeFeishuLoop(q.Where("NOT "+feishuLoopAuthorized), domain.FeishuLoopRevoked)
		return err
	})
}
