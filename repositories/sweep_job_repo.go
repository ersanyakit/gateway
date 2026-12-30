package repositories

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"core/constants"
	"core/models"
	webhooksvc "core/services/webhook"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var (
	ErrSweepJobStateConflict   = errors.New("sweep job state conflict")
	ErrSweepJobTxHashRequired  = errors.New("sweep transaction hash is required")
	ErrSweepRecoveryAction     = errors.New("invalid sweep recovery action")
	ErrSweepRecoveryNoteNeeded = errors.New("sweep recovery note is required")
)

const (
	sweepSourceReorgRevivalReason    = "source transaction was reorged"
	sweepSourceReorgProcessingReason = "source transaction reorged while sweep processing; reconcile sweep broadcast"
	sweepSourceReorgSucceededReason  = "source transaction reorged after sweep success; reconcile sweep broadcast"
)

type SweepJobRepo struct {
	db       *gorm.DB
	finality transferFinalityPage
}

func NewSweepJobRepo(db *gorm.DB) *SweepJobRepo {
	return &SweepJobRepo{db: db}
}

func (r *SweepJobRepo) EnqueueForTransaction(ctx context.Context, txModel models.Transaction) (*models.SweepJob, bool, error) {
	if txModel.WalletID == nil || txModel.MerchantID == nil {
		return nil, false, nil
	}
	if txModel.UniqueHash == "" {
		return nil, false, errors.New("transaction unique hash is required")
	}
	now := time.Now()
	job := &models.SweepJob{
		ID:                    uuid.New(),
		TransactionUniqueHash: txModel.UniqueHash,
		TransactionHash:       txModel.Hash,
		WalletID:              *txModel.WalletID,
		MerchantID:            *txModel.MerchantID,
		ChainID:               txModel.ChainID,
		Token:                 txModel.Token,
		Status:                models.SweepJobStatusPending,
		MaxAttempts:           uintFromEnv("SWEEP_MAX_ATTEMPTS", 12),
		PrefundMaxAttempts:    uintFromEnv("SWEEP_PREFUND_MAX_ATTEMPTS", 3),
		NextRunAt:             &now,
		CreatedAt:             now,
		UpdatedAt:             now,
	}
	var out models.SweepJob
	queued := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		result := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(job)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 1 {
			out = *job
			queued = true
			return recordSweepLifecycleWithDB(ctx, tx, constants.WebhookEventSweepRequestedV1, out, &txModel, "")
		}
		canonicalSource, canonical, err := canonicalSweepSourceForRevival(ctx, tx, txModel)
		if err != nil {
			return err
		}
		// Reorg correction locks the transaction before it updates the sweep job.
		// Keep the same transaction -> sweep order here to avoid an ABBA deadlock
		// between canonical reappearance and correction.
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&out, eq("transaction_unique_hash", txModel.UniqueHash)).Error; err != nil {
			return err
		}
		if out.Status == models.SweepJobStatusDeadLetter && out.LastError == sweepSourceReorgRevivalReason && canonical {
			if err := tx.Model(&models.SweepJob{}).Where(eq("id", out.ID)).Updates(map[string]any{
				"status":           models.SweepJobStatusPending,
				"attempts":         0,
				"last_error":       "",
				"failure_category": "",
				"next_run_at":      &now,
				"locked_until":     nil,
				"operator_action":  "",
				"updated_at":       now,
			}).Error; err != nil {
				return err
			}
			if err := tx.First(&out, eq("id", out.ID)).Error; err != nil {
				return err
			}
			// Revival is a new lifecycle occurrence of the same durable job. Its
			// event identity must not collide with the original request snapshot.
			if err := recordSweepLifecycleOccurrenceWithDB(ctx, tx, constants.WebhookEventSweepRequestedV1, out, &canonicalSource, ""); err != nil {
				return err
			}
			queued = true
		}
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return &out, queued, nil
}

func runnableSweep(table string, now time.Time) clause.Expression {
	return clause.And(
		clause.Or(eq(table+".sweep_tx_hash", nil), eq(table+".sweep_tx_hash", "")),
		in(table+".status", []string{models.SweepJobStatusPending, models.SweepJobStatusFailed, models.SweepJobStatusProcessing}),
		clause.Or(eq(table+".next_run_at", nil), lte(table+".next_run_at", now)),
		clause.Or(eq(table+".locked_until", nil), lt(table+".locked_until", now)),
	)
}

// A worker may take only the earliest due job per wallet and chain. Compare
// IDs as well because batched inserts can share a timestamp. A locked oldest
// row must still exclude its siblings while a concurrent worker claims it.
func claimableSweeps(tx *gorm.DB, now time.Time) *gorm.DB {
	earlier := clause.Or(
		lt("other.created_at", column("sweep_jobs.created_at")),
		clause.And(eq("other.created_at", column("sweep_jobs.created_at")), lt("other.id", column("sweep_jobs.id"))),
	)
	blocking := aliasedTable(tx.Model(&models.SweepJob{}), "sweep_jobs", "other").
		Select("id").
		Where(eq("other.wallet_id", column("sweep_jobs.wallet_id"))).
		Where(eq("other.chain_id", column("sweep_jobs.chain_id"))).
		Where(clause.Or(
			clause.And(eq("other.status", models.SweepJobStatusProcessing), clause.Or(gte("other.locked_until", now), nonBlank("other.sweep_tx_hash"))),
			clause.And(runnableSweep("other", now), earlier),
		))
	return tx.Model(&models.SweepJob{}).
		Where(runnableSweep("sweep_jobs", now)).
		Where(clause.Not(existsQuery(blocking))).
		Order(asc("created_at")).Order(asc("id")).
		Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate, Options: clause.LockingOptionsSkipLocked})
}

func (r *SweepJobRepo) ClaimDue(ctx context.Context, limit int, lockFor time.Duration) ([]models.SweepJob, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	if lockFor <= 0 {
		lockFor = 2 * time.Minute
	}
	now := time.Now()
	lockUntil := now.Add(lockFor)
	var jobs []models.SweepJob
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Return the original state so callers can distinguish stale processing
		// leases from first attempts before deciding whether to broadcast.
		if err := claimableSweeps(tx, now).Limit(limit).Find(&jobs).Error; err != nil {
			return err
		}
		if len(jobs) == 0 {
			return nil
		}
		ids := make([]uuid.UUID, 0, len(jobs))
		for _, job := range jobs {
			ids = append(ids, job.ID)
		}
		return tx.Model(&models.SweepJob{}).
			Where(in("id", ids)).
			Updates(map[string]any{
				"status":       models.SweepJobStatusProcessing,
				"locked_until": &lockUntil,
				"updated_at":   now,
			}).Error
	})
	return jobs, err
}

func (r *SweepJobRepo) AssignBatch(ctx context.Context, batchID uuid.UUID, batchKey string, policy string, jobIDs []uuid.UUID) error {
	if batchID == uuid.Nil {
		return errors.New("sweep batch id is required")
	}
	batchKey = strings.TrimSpace(batchKey)
	if batchKey == "" {
		return errors.New("sweep batch key is required")
	}
	if len(jobIDs) == 0 {
		return nil
	}
	now := time.Now()
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for index, id := range jobIDs {
			result := tx.Model(&models.SweepJob{}).
				Where(eq("id", id)).
				Where(in("status", []string{models.SweepJobStatusPending, models.SweepJobStatusFailed})).
				Updates(map[string]any{
					"batch_id":      &batchID,
					"batch_key":     batchKey,
					"batch_ordinal": uint(index + 1),
					"batch_size":    uint(len(jobIDs)),
					"batch_policy":  strings.TrimSpace(policy),
					"updated_at":    now,
				})
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected == 0 {
				return ErrSweepJobStateConflict
			}
		}
		return nil
	})
}

func (r *SweepJobRepo) ReservePrefundAttempt(ctx context.Context, id uuid.UUID, retryAfter time.Duration, maxAttempts uint) (bool, error) {
	if retryAfter <= 0 {
		retryAfter = 10 * time.Minute
	}
	if maxAttempts == 0 {
		maxAttempts = uintFromEnv("SWEEP_PREFUND_MAX_ATTEMPTS", 3)
	}
	now := time.Now()
	cutoff := now.Add(-retryAfter)
	result := r.db.WithContext(ctx).
		Model(&models.SweepJob{}).
		Where(eq("id", id)).
		Where(in("status", []string{models.SweepJobStatusPending, models.SweepJobStatusProcessing, models.SweepJobStatusFailed})).
		Where(clause.Or(
			clause.And(eq("prefund_max_attempts", 0), lt("prefund_attempts", maxAttempts)),
			clause.And(gt("prefund_max_attempts", 0), lt("prefund_attempts", column("prefund_max_attempts"))),
		)).
		Where(clause.Or(eq("prefunded_at", nil), lte("prefunded_at", cutoff))).
		Where(clause.Or(eq("prefund_last_attempt_at", nil), lte("prefund_last_attempt_at", cutoff))).
		Updates(map[string]any{
			"prefund_max_attempts":    chooseValue(eq("prefund_max_attempts", 0), maxAttempts, column("prefund_max_attempts")),
			"prefund_last_attempt_at": &now,
			"operator_action":         "",
			"updated_at":              now,
		})
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected == 1, nil
}

func (r *SweepJobRepo) MarkPrefunded(ctx context.Context, id uuid.UUID) error {
	now := time.Now()
	return r.db.WithContext(ctx).
		Model(&models.SweepJob{}).
		Where(eq("id", id)).
		Updates(map[string]any{
			"prefund_attempts":         increment("prefund_attempts"),
			"prefund_last_error":       "",
			"prefund_failure_category": "",
			"prefund_last_attempt_at":  &now,
			"prefunded_at":             &now,
			"operator_action":          "",
			"updated_at":               now,
		}).Error
}

func (r *SweepJobRepo) MarkPrefundFailed(ctx context.Context, id uuid.UUID, err error) error {
	now := time.Now()
	return r.db.WithContext(ctx).
		Model(&models.SweepJob{}).
		Where(eq("id", id)).
		Updates(map[string]any{
			"prefund_attempts":         increment("prefund_attempts"),
			"prefund_last_error":       sweepJobErrorText(err, ""),
			"prefund_failure_category": sweepJobFailureCategory(err),
			"prefund_last_attempt_at":  &now,
			"operator_action": chooseValue(
				clause.And(gt("prefund_max_attempts", 0), lte("prefund_max_attempts", increment("prefund_attempts"))),
				models.SweepOperatorActionReviewGasFunding, column("operator_action"),
			),
			"updated_at": now,
		}).Error
}

func (r *SweepJobRepo) MarkSucceeded(ctx context.Context, id uuid.UUID, txHash string) error {
	now := time.Now()
	txHash = strings.TrimSpace(txHash)
	if txHash == "" {
		return ErrSweepJobTxHashRequired
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var job models.SweepJob
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&job, eq("id", id)).Error; err != nil {
			return err
		}
		if job.Status != models.SweepJobStatusProcessing || job.SweepTxHash != "" || (job.LockedUntil != nil && job.LockedUntil.Before(now)) {
			return ErrSweepJobStateConflict
		}
		if err := tx.Model(&models.SweepJob{}).Where(eq("id", id)).Updates(map[string]any{
			"status": models.SweepJobStatusSucceeded, "sweep_tx_hash": txHash,
			"last_error": "", "failure_category": "", "locked_until": nil, "next_run_at": nil, "updated_at": now,
		}).Error; err != nil {
			return err
		}
		if err := tx.First(&job, eq("id", id)).Error; err != nil {
			return err
		}
		return recordSweepLifecycleOccurrenceWithDB(ctx, tx, constants.WebhookEventSweepSucceededV1, job, nil, "")
	})
}

func (r *SweepJobRepo) MarkFailed(ctx context.Context, id uuid.UUID, err error) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var job models.SweepJob
		if readErr := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&job, eq("id", id)).Error; readErr != nil {
			return readErr
		}
		if job.Status == models.SweepJobStatusSucceeded || job.Status == models.SweepJobStatusDeadLetter || job.SweepTxHash != "" {
			return ErrSweepJobStateConflict
		}
		now := time.Now()
		if job.LockedUntil != nil && job.LockedUntil.Before(now) {
			return ErrSweepJobStateConflict
		}
		attempts := job.Attempts + 1
		maxAttempts := job.MaxAttempts
		if maxAttempts == 0 {
			maxAttempts = uintFromEnv("SWEEP_MAX_ATTEMPTS", 12)
		}
		category := sweepJobFailureCategory(err)
		status := models.SweepJobStatusFailed
		var nextRunAt *time.Time
		if category == models.SweepFailureCategoryPolicy || attempts >= maxAttempts {
			status = models.SweepJobStatusDeadLetter
		} else {
			next := now.Add(sweepRetryBackoff(attempts))
			nextRunAt = &next
		}
		if err := tx.Model(&models.SweepJob{}).Where(eq("id", id)).Updates(map[string]any{
			"status": status, "attempts": attempts, "last_error": sweepJobErrorText(err, ""),
			"failure_category": category, "locked_until": nil, "next_run_at": nextRunAt, "updated_at": now,
		}).Error; err != nil {
			return err
		}
		if err := tx.First(&job, eq("id", id)).Error; err != nil {
			return err
		}
		eventType := constants.WebhookEventSweepFailedV1
		if status == models.SweepJobStatusDeadLetter {
			eventType = constants.WebhookEventSweepDeadLetteredV1
		} else if attempts > 1 {
			return nil
		}
		return recordSweepLifecycleOccurrenceWithDB(ctx, tx, eventType, job, nil, job.LastError)
	})
}

// DeferForNetworkState returns a claimed sweep to the pending queue without
// consuming an attempt. Listener ingestion remains live while outbound chain
// activity is paused, so these jobs can resume after an admin re-enables the
// network.
func (r *SweepJobRepo) DeferForNetworkState(ctx context.Context, id uuid.UUID, detail string, retryAfter time.Duration) error {
	if retryAfter <= 0 {
		retryAfter = 30 * time.Second
	}
	now := time.Now()
	next := now.Add(retryAfter)
	result := r.db.WithContext(ctx).
		Model(&models.SweepJob{}).
		Where(eq("id", id)).
		Where(clause.Or(eq("sweep_tx_hash", nil), eq("sweep_tx_hash", ""))).
		Where(in("status", []string{models.SweepJobStatusPending, models.SweepJobStatusProcessing, models.SweepJobStatusFailed})).
		Updates(map[string]any{
			"status":           models.SweepJobStatusPending,
			"last_error":       sweepJobErrorText(nil, detail),
			"failure_category": models.SweepFailureCategoryNetworkMaintenance,
			"locked_until":     nil,
			"next_run_at":      &next,
			"updated_at":       now,
		})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return ErrSweepJobStateConflict
	}
	return nil
}

func (r *SweepJobRepo) MarkBroadcastUncertain(ctx context.Context, id uuid.UUID, err error) error {
	now := time.Now()
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var job models.SweepJob
		if loadErr := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&job, eq("id", id)).Error; loadErr != nil {
			return loadErr
		}
		if job.Status == models.SweepJobStatusSucceeded || job.Status == models.SweepJobStatusDeadLetter ||
			job.SweepTxHash != "" || (job.LockedUntil != nil && job.LockedUntil.Before(now)) {
			return ErrSweepJobStateConflict
		}
		if updateErr := tx.Model(&models.SweepJob{}).Where(eq("id", id)).Updates(map[string]any{
			"status": models.SweepJobStatusDeadLetter, "attempts": increment("attempts"),
			"last_error": sweepJobErrorText(err, "broadcast outcome uncertain"), "failure_category": models.SweepFailureCategoryBroadcastUncertain,
			"operator_action": models.SweepOperatorActionReconcileBroadcast, "locked_until": nil, "next_run_at": nil, "updated_at": now,
		}).Error; updateErr != nil {
			return updateErr
		}
		if loadErr := tx.First(&job, eq("id", id)).Error; loadErr != nil {
			return loadErr
		}
		return recordSweepLifecycleOccurrenceWithDB(ctx, tx, constants.WebhookEventSweepDeadLetteredV1, job, nil, job.LastError)
	})
}

func (r *SweepJobRepo) MarkNeedsOperatorAction(ctx context.Context, id uuid.UUID, action string, err error) error {
	action = strings.TrimSpace(action)
	if action == "" {
		action = models.SweepOperatorActionReviewPolicy
	}
	now := time.Now()
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var job models.SweepJob
		if loadErr := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&job, eq("id", id)).Error; loadErr != nil {
			return loadErr
		}
		if job.Status == models.SweepJobStatusSucceeded {
			return ErrSweepJobStateConflict
		}
		if updateErr := tx.Model(&models.SweepJob{}).Where(eq("id", id)).Updates(map[string]any{
			"status": models.SweepJobStatusDeadLetter, "last_error": sweepJobErrorText(err, "operator action required"),
			"failure_category": sweepJobFailureCategory(err), "operator_action": action,
			"locked_until": nil, "next_run_at": nil, "updated_at": now,
		}).Error; updateErr != nil {
			return updateErr
		}
		if loadErr := tx.First(&job, eq("id", id)).Error; loadErr != nil {
			return loadErr
		}
		return recordSweepLifecycleOccurrenceWithDB(ctx, tx, constants.WebhookEventSweepDeadLetteredV1, job, nil, job.LastError)
	})
}

func fenceSweepJobsForSourceReorgWithDB(ctx context.Context, tx *gorm.DB, txModel models.Transaction) error {
	if tx == nil {
		return gorm.ErrInvalidDB
	}
	if strings.TrimSpace(txModel.UniqueHash) == "" || !tx.Migrator().HasTable(&models.SweepJob{}) {
		return nil
	}
	var jobs []models.SweepJob
	if err := tx.WithContext(ctx).
		Clauses(clause.Locking{Strength: "UPDATE"}).
		Where(eq("transaction_unique_hash", txModel.UniqueHash)).
		Where(in("status", []string{
			models.SweepJobStatusPending,
			models.SweepJobStatusProcessing,
			models.SweepJobStatusFailed,
			models.SweepJobStatusSucceeded,
		})).
		Order(asc("id")).
		Find(&jobs).Error; err != nil {
		return err
	}
	if len(jobs) == 0 {
		return nil
	}
	now := time.Now()
	for i := range jobs {
		reason := sweepSourceReorgRevivalReason
		updates := map[string]any{
			"status":       models.SweepJobStatusDeadLetter,
			"last_error":   sweepSourceReorgRevivalReason,
			"next_run_at":  nil,
			"locked_until": nil,
			"updated_at":   now,
		}
		switch jobs[i].Status {
		case models.SweepJobStatusProcessing:
			reason = sweepSourceReorgProcessingReason
			updates["last_error"] = reason
			updates["failure_category"] = models.SweepFailureCategoryBroadcastUncertain
			updates["operator_action"] = models.SweepOperatorActionReconcileBroadcast
		case models.SweepJobStatusSucceeded:
			reason = sweepSourceReorgSucceededReason
			updates["last_error"] = reason
			updates["failure_category"] = models.SweepFailureCategoryBroadcastUncertain
			updates["operator_action"] = models.SweepOperatorActionReconcileBroadcast
		default:
			// Pending/failed jobs have no in-flight broadcast. The exact reason is
			// the durable revival fence checked after canonical reappearance.
			updates["operator_action"] = ""
		}
		result := tx.WithContext(ctx).
			Model(&models.SweepJob{}).
			Where(clause.And(eq("id", jobs[i].ID), eq("status", jobs[i].Status))).
			Updates(updates)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrSweepJobStateConflict
		}
		if err := tx.WithContext(ctx).First(&jobs[i], eq("id", jobs[i].ID)).Error; err != nil {
			return err
		}
		if err := recordSweepLifecycleOccurrenceWithDB(ctx, tx, constants.WebhookEventSweepDeadLetteredV1, jobs[i], &txModel, reason); err != nil {
			return err
		}
	}
	return nil
}

func (r *SweepJobRepo) RecordOperatorRecovery(ctx context.Context, id uuid.UUID, action string, note string, txHash string, retryAt *time.Time) error {
	action = strings.TrimSpace(action)
	note = strings.TrimSpace(note)
	txHash = strings.TrimSpace(txHash)
	if note == "" {
		return ErrSweepRecoveryNoteNeeded
	}
	if action == models.SweepRecoveryActionMarkSuccess && txHash == "" {
		return ErrSweepJobTxHashRequired
	}
	if action != models.SweepRecoveryActionRetry &&
		action != models.SweepRecoveryActionMarkSuccess &&
		action != models.SweepRecoveryActionPreserveHold &&
		action != models.SweepRecoveryActionReleaseHold {
		return ErrSweepRecoveryAction
	}
	note = sweepJobErrorText(nil, note)
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var job models.SweepJob
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&job, eq("id", id)).Error; err != nil {
			return err
		}
		if sweepRecoveryIsCurrent(job) {
			if sweepRecoveryMatches(job, action, note, txHash, retryAt) {
				return nil
			}
			return ErrSweepJobStateConflict
		}
		if job.Status != models.SweepJobStatusFailed && job.Status != models.SweepJobStatusDeadLetter {
			return ErrSweepJobStateConflict
		}

		now := time.Now()
		updates := map[string]any{
			"operator_note":   note,
			"operator_action": "",
			"recovery_action": action,
			"recovered_at":    &now,
			"locked_until":    nil,
			"updated_at":      now,
		}
		eventType := constants.WebhookEventSweepDeadLetteredV1
		switch action {
		case models.SweepRecoveryActionRetry:
			if retryAt == nil {
				retry := now
				retryAt = &retry
			}
			updates["status"] = models.SweepJobStatusFailed
			updates["next_run_at"] = retryAt
			eventType = constants.WebhookEventSweepFailedV1
		case models.SweepRecoveryActionMarkSuccess:
			updates["status"] = models.SweepJobStatusSucceeded
			updates["sweep_tx_hash"] = txHash
			updates["next_run_at"] = nil
			updates["last_error"] = ""
			updates["failure_category"] = ""
			eventType = constants.WebhookEventSweepSucceededV1
		case models.SweepRecoveryActionPreserveHold, models.SweepRecoveryActionReleaseHold:
			updates["status"] = models.SweepJobStatusDeadLetter
			updates["next_run_at"] = nil
		}
		if err := tx.Model(&models.SweepJob{}).Where(eq("id", id)).Updates(updates).Error; err != nil {
			return err
		}
		if err := tx.First(&job, eq("id", id)).Error; err != nil {
			return err
		}
		return recordSweepLifecycleOccurrenceWithDB(ctx, tx, eventType, job, nil, job.LastError)
	})
}

func sweepRecoveryIsCurrent(job models.SweepJob) bool {
	return job.RecoveredAt != nil && !job.UpdatedAt.After(*job.RecoveredAt)
}

func sweepRecoveryMatches(job models.SweepJob, action, note, txHash string, retryAt *time.Time) bool {
	if job.RecoveryAction != action || job.OperatorNote != note {
		return false
	}
	switch action {
	case models.SweepRecoveryActionRetry:
		if job.Status != models.SweepJobStatusFailed || job.NextRunAt == nil {
			return false
		}
		return retryAt == nil || sweepRecoveryTimesEqual(*job.NextRunAt, *retryAt)
	case models.SweepRecoveryActionMarkSuccess:
		return job.Status == models.SweepJobStatusSucceeded && job.SweepTxHash == txHash
	case models.SweepRecoveryActionPreserveHold, models.SweepRecoveryActionReleaseHold:
		return job.Status == models.SweepJobStatusDeadLetter
	default:
		return false
	}
}

func sweepRecoveryTimesEqual(left, right time.Time) bool {
	delta := left.Sub(right)
	if delta < 0 {
		delta = -delta
	}
	// Persisted timestamps may have microsecond precision while callers commonly
	// retain nanoseconds. Treat the same persisted retry instant as idempotent.
	return delta < time.Microsecond
}

func (r *SweepJobRepo) Find(ctx context.Context, id uuid.UUID) (*models.SweepJob, error) {
	var job models.SweepJob
	if err := r.db.WithContext(ctx).First(&job, eq("id", id)).Error; err != nil {
		return nil, err
	}
	return &job, nil
}

func (r *SweepJobRepo) ListDeadLetters(ctx context.Context, limit int) ([]models.SweepJob, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	var jobs []models.SweepJob
	err := r.db.WithContext(ctx).
		Where(eq("status", models.SweepJobStatusDeadLetter)).
		Order(desc("updated_at")).
		Limit(limit).
		Find(&jobs).Error
	return jobs, err
}

func (r *SweepJobRepo) CountByStatus(ctx context.Context, statuses ...string) (map[string]int64, error) {
	out := make(map[string]int64, len(statuses))
	for _, status := range statuses {
		out[status] = 0
	}
	if len(statuses) == 0 {
		return out, nil
	}
	var rows []struct {
		Status string
		Count  int64
	}
	err := r.db.WithContext(ctx).
		Model(&models.SweepJob{}).
		Clauses(project(field("status"), rowCount("count"))).
		Where(in("status", statuses)).
		Clauses(clause.GroupBy{Columns: []clause.Column{column("status")}}).
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.Status] = row.Count
	}
	return out, nil
}

func missingFinalizedSweeps(db *gorm.DB) *gorm.DB {
	userWallet := db.Model(&models.Wallet{}).Select("id").
		Where(eq("id", column("transactions.wallet_id"))).
		Where(ne("hd_address_id", 0))
	existing := db.Model(&models.SweepJob{}).Select("id").
		Where(eq("transaction_unique_hash", column("transactions.unique_hash")))
	return confirmedDeposits(db).
		Where(ne("amount", "0")).
		Where(ne("merchant_id", nil)).
		Where(ne("finalized_at", nil)).
		Where(existsQuery(userWallet)).
		Where(clause.Not(existsQuery(existing)))
}

func (r *SweepJobRepo) CountMissingFinalizedTransactions(ctx context.Context) (int64, error) {
	rows, err := missingFinalizedSweeps(r.db.WithContext(ctx)).Select("amount").Rows()
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var total int64
	for rows.Next() {
		var amount string
		if err := rows.Scan(&amount); err != nil {
			return 0, err
		}
		if positiveRawAmount(amount) {
			total++
		}
	}
	return total, rows.Err()
}

// Validate before applying the batch limit. A malformed historical amount
// must not prevent later valid deposits from reaching the scheduler.
func pendingSweepTransactions(db *gorm.DB, limit int) ([]models.Transaction, error) {
	rows, err := missingFinalizedSweeps(db).
		Order(asc("finalized_at")).Order(asc("created_at")).Order(asc("id")).Rows()
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var txs []models.Transaction
	for len(txs) < limit && rows.Next() {
		var tx models.Transaction
		if err := db.ScanRows(rows, &tx); err != nil {
			return nil, err
		}
		if positiveRawAmount(tx.Amount) {
			txs = append(txs, tx)
		}
	}
	return txs, rows.Err()
}

func (r *SweepJobRepo) ListPage(ctx context.Context, page, limit int, status string) ([]models.SweepJob, int64, error) {
	if page < 1 {
		page = 1
	}
	if limit < 1 || limit > 200 {
		limit = 50
	}
	status = strings.TrimSpace(status)
	q := r.db.WithContext(ctx).Model(&models.SweepJob{})
	if status != "" {
		q = q.Where(eq("status", status))
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var rows []models.SweepJob
	err := q.Order(desc("created_at")).
		Limit(limit).
		Offset((page - 1) * limit).
		Find(&rows).Error
	return rows, total, err
}

func (r *SweepJobRepo) EnqueueMissingFinalizedTransactions(ctx context.Context, limit int) ([]models.SweepJob, error) {
	if limit <= 0 || limit > 1000 {
		limit = 500
	}
	txs, err := pendingSweepTransactions(r.db.WithContext(ctx), limit)
	if err != nil {
		return nil, err
	}
	created := make([]models.SweepJob, 0, len(txs))
	for _, txModel := range txs {
		job, inserted, err := r.EnqueueForTransaction(ctx, txModel)
		if err != nil {
			return created, err
		}
		if inserted && job != nil {
			created = append(created, *job)
		}
	}
	return created, nil
}

func canonicalSweepSourceForRevival(ctx context.Context, tx *gorm.DB, supplied models.Transaction) (models.Transaction, bool, error) {
	if tx == nil {
		return models.Transaction{}, false, gorm.ErrInvalidDB
	}
	source := supplied
	if tx.Migrator().HasTable(&models.Transaction{}) {
		err := tx.WithContext(ctx).
			Clauses(clause.Locking{Strength: "UPDATE"}).
			First(&source, eq("unique_hash", supplied.UniqueHash)).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return source, false, nil
		}
		if err != nil {
			return models.Transaction{}, false, err
		}
	}
	canonical := source.Status == models.TransactionStatusConfirmed && source.FinalizedAt != nil && source.ReorgedAt == nil
	return source, canonical, nil
}

func recordSweepLifecycleWithDB(ctx context.Context, tx *gorm.DB, eventType string, job models.SweepJob, txModel *models.Transaction, errText string) error {
	return recordSweepLifecycleEventWithDB(ctx, tx, eventType, job, txModel, errText, false)
}

func recordSweepLifecycleOccurrenceWithDB(ctx context.Context, tx *gorm.DB, eventType string, job models.SweepJob, txModel *models.Transaction, errText string) error {
	return recordSweepLifecycleEventWithDB(ctx, tx, eventType, job, txModel, errText, true)
}

func recordSweepLifecycleEventWithDB(ctx context.Context, tx *gorm.DB, eventType string, job models.SweepJob, txModel *models.Transaction, errText string, allowRepeat bool) error {
	if tx == nil || job.ID == uuid.Nil {
		return gorm.ErrInvalidDB
	}
	var source models.Transaction
	if txModel != nil {
		source = *txModel
	} else {
		if !tx.Migrator().HasTable(&models.Transaction{}) {
			return nil
		}
		if err := tx.WithContext(ctx).First(&source, eq("unique_hash", job.TransactionUniqueHash)).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				// A broken legacy job can still be moved to a safe failed state even
				// when its source transaction has already been removed. There is no
				// domain scope in that case, so no merchant event can be constructed.
				return nil
			}
			return err
		}
	}
	if source.MerchantID == nil || source.DomainID == nil || *source.MerchantID == uuid.Nil || *source.DomainID == uuid.Nil {
		return nil
	}
	payload := webhooksvc.NewSweepPayload(eventType, job, &source, errText)
	var existing int64
	if err := tx.WithContext(ctx).
		Model(&models.MoneyEventOutbox{}).
		Where(eq("event_id", payload.EventID)).
		Count(&existing).Error; err != nil {
		return err
	}
	if existing > 0 && !allowRepeat {
		return nil
	}
	if existing == 0 {
		_, _, err := NewMoneyEventOutboxRepo(tx).RecordLifecycleWithDB(ctx, tx, payload)
		return err
	}

	// A sweep job can legitimately traverse the same lifecycle state again
	// after a reorg or operator recovery. Keep the first public identity stable,
	// then append immutable occurrence identities so a later transition cannot
	// disappear behind the first event's idempotency key. Every caller holds the
	// sweep job row lock, which serializes this generation assignment.
	var occurrence int64
	if err := tx.WithContext(ctx).
		Model(&models.MoneyEventOutbox{}).
		Where(clause.And(eq("aggregate_type", webhooksvc.EntityTypeSweep), eq("aggregate_id", job.ID.String()), eq("event_type", eventType))).
		Count(&occurrence).Error; err != nil {
		return err
	}
	payload.EventID = fmt.Sprintf("%s:occurrence:%d", payload.EventID, occurrence+1)
	payload.IdempotencyKey = payload.EventID
	event, err := BuildMoneyEventOutbox(MoneyEventOutboxBuildParams{
		EventName:      eventType,
		EventID:        payload.EventID,
		AggregateType:  webhooksvc.EntityTypeSweep,
		AggregateID:    job.ID.String(),
		MerchantID:     *source.MerchantID,
		DomainID:       *source.DomainID,
		IdempotencyKey: payload.EventID,
		Payload:        payload,
	})
	if err != nil {
		return err
	}
	_, _, err = NewMoneyEventOutboxRepo(tx).RecordWithDB(ctx, tx, &event)
	return err
}

func sweepJobErrorText(err error, fallback string) string {
	text := strings.TrimSpace(fallback)
	if err != nil && strings.TrimSpace(err.Error()) != "" {
		text = strings.TrimSpace(err.Error())
	}
	text = redactSweepJobErrorText(text)
	runes := []rune(text)
	if len(runes) > models.SweepJobErrorMaxLength {
		return string(runes[:models.SweepJobErrorMaxLength])
	}
	return text
}

func redactSweepJobErrorText(text string) string {
	for _, prefix := range []string{"raw_tx=0x", "signed_tx=0x", "signature=0x"} {
		text = redactHexDiagnostic(text, prefix)
	}
	return text
}

func redactHexDiagnostic(text, prefix string) string {
	for {
		idx := strings.Index(strings.ToLower(text), prefix)
		if idx == -1 {
			return text
		}
		start := idx + len(prefix)
		end := start
		for end < len(text) && isASCIIHex(text[end]) {
			end++
		}
		if end-start < 16 {
			return text
		}
		replacement := prefix + "<redacted:" + strconv.Itoa(end-start) + "hex>"
		text = text[:idx] + replacement + text[end:]
	}
}

func isASCIIHex(ch byte) bool {
	return (ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f') || (ch >= 'A' && ch <= 'F')
}

func sweepJobFailureCategory(err error) string {
	if err == nil {
		return models.SweepFailureCategoryUnknown
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return models.SweepFailureCategoryTimeout
	}
	if errors.Is(err, ErrLedgerReservationRequired) || errors.Is(err, ErrInsufficientAvailableBalance) {
		return models.SweepFailureCategoryPolicy
	}
	msg := strings.ToLower(strings.TrimSpace(err.Error()))
	for _, token := range []string{
		"policy",
		"not found",
		"no reserve wallet",
		"has no address",
		"re-derive",
		"reservation",
		"amount must be positive",
		"mismatch",
		"gas balance below threshold",
		"fee cap",
		"fee/resource",
	} {
		if strings.Contains(msg, token) {
			return models.SweepFailureCategoryPolicy
		}
	}
	for _, token := range []string{
		"timeout",
		"timed out",
		"deadline exceeded",
	} {
		if strings.Contains(msg, token) {
			return models.SweepFailureCategoryTimeout
		}
	}
	for _, token := range []string{
		"connection refused",
		"connection reset",
		"network",
		"temporary",
		"unavailable",
		"rpc",
	} {
		if strings.Contains(msg, token) {
			return models.SweepFailureCategoryTransient
		}
	}
	return models.SweepFailureCategoryTransient
}
