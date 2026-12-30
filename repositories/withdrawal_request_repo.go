package repositories

import (
	"context"
	"core/constants"
	"core/models"
	webhooksvc "core/services/webhook"
	"errors"
	"fmt"
	"log"
	"math/big"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type WithdrawalRequestRepo struct {
	db       *gorm.DB
	finality transferFinalityPage
}

var (
	ErrWithdrawalWalletBusy     = errors.New("withdrawal wallet has an active processing transfer")
	ErrTxHashRequired           = errors.New("tx hash is required")
	ErrWithdrawalTxHashRequired = ErrTxHashRequired
	ErrRefundTxHashRequired     = ErrTxHashRequired
)

func OutboundTransferFailureBroadcastUncertain(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, token := range []string{
		"broadcast",
		"sendtransaction",
		"already known",
		"nonce too low",
		"replacement transaction underpriced",
		"transaction underpriced",
		"mempool",
	} {
		if strings.Contains(msg, token) {
			return true
		}
	}
	return false
}

func NewWithdrawalRequestRepo(db *gorm.DB) *WithdrawalRequestRepo {
	return &WithdrawalRequestRepo{db: db}
}

func (r *WithdrawalRequestRepo) DB() *gorm.DB { return r.db }

func (r *WithdrawalRequestRepo) CountByStatus(ctx context.Context, statuses ...string) (map[string]int64, error) {
	counts := make(map[string]int64, len(statuses))
	for _, status := range statuses {
		counts[status] = 0
	}
	if r == nil || r.db == nil {
		return counts, gorm.ErrInvalidDB
	}
	if len(statuses) == 0 {
		return counts, nil
	}
	type row struct {
		Status string
		Count  int64
	}
	var rows []row
	if err := r.db.WithContext(ctx).
		Model(&models.WithdrawalRequest{}).
		Clauses(project(field("status"), rowCount("count"))).
		Where(in("status", statuses)).
		Group("status").
		Find(&rows).Error; err != nil {
		return counts, err
	}
	for _, row := range rows {
		counts[row.Status] = row.Count
	}
	return counts, nil
}

func (r *WithdrawalRequestRepo) Create(ctx context.Context, request *models.WithdrawalRequest) error {
	if request == nil {
		return gorm.ErrInvalidData
	}
	if request.ID == uuid.Nil {
		request.ID = uuid.New()
	}
	if strings.TrimSpace(request.Status) == "" {
		request.Status = models.WithdrawalStatusPending
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(request).Error; err != nil {
			return err
		}
		return recordPayoutLifecycleWithDB(ctx, tx, constants.WebhookEventPayoutRequestedV1, *request)
	})
}

func (r *WithdrawalRequestRepo) CreateWithHold(ctx context.Context, request *models.WithdrawalRequest, ledger *LedgerRepo, guards ...OutboundPolicyGuard[models.WithdrawalRequest]) error {
	if ledger == nil {
		return ErrLedgerReservationRequired
	}
	if request == nil {
		return gorm.ErrInvalidData
	}
	if request.ID == uuid.Nil {
		request.ID = uuid.New()
	}
	if strings.TrimSpace(request.Status) == "" {
		request.Status = models.WithdrawalStatusPending
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := runOutboundPolicyGuards(ctx, tx, request.MerchantID, request.Chain, request.Token, *request, guards); err != nil {
			return err
		}
		if err := tx.Create(request).Error; err != nil {
			return err
		}
		if err := NewLedgerRepo(tx).CreateWithdrawalHoldWithDB(ctx, tx, *request); err != nil {
			return err
		}
		return recordPayoutLifecycleWithDB(ctx, tx, constants.WebhookEventPayoutRequestedV1, *request)
	})
}

func (r *WithdrawalRequestRepo) CreateRecoverWithHold(ctx context.Context, request *models.WithdrawalRequest, ledger *LedgerRepo, guards ...OutboundPolicyGuard[models.WithdrawalRequest]) error {
	if ledger == nil {
		return ErrLedgerReservationRequired
	}
	if request == nil {
		return gorm.ErrInvalidData
	}
	if request.ID == uuid.Nil {
		request.ID = uuid.New()
	}
	if strings.TrimSpace(request.Status) == "" {
		request.Status = models.WithdrawalStatusPending
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := runOutboundPolicyGuards(ctx, tx, request.MerchantID, request.Chain, request.Token, *request, guards); err != nil {
			return err
		}
		if err := tx.Create(request).Error; err != nil {
			return err
		}
		txLedger := NewLedgerRepo(tx)
		err := txLedger.CreateWithdrawalHoldWithDB(ctx, tx, *request)
		if err != nil {
			if !errors.Is(err, ErrInsufficientAvailableBalance) {
				return err
			}
			if releaseErr := txLedger.ReleaseSweepHoldsForWithdrawalWithDB(ctx, tx, *request); releaseErr != nil {
				return errors.Join(err, releaseErr)
			}
			if err := txLedger.CreateWithdrawalHoldWithDB(ctx, tx, *request); err != nil {
				return err
			}
		}
		return recordPayoutLifecycleWithDB(ctx, tx, constants.WebhookEventPayoutRequestedV1, *request)
	})
}

func (r *WithdrawalRequestRepo) ListByMerchant(ctx context.Context, merchantID uuid.UUID, limit int) ([]models.WithdrawalRequest, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var requests []models.WithdrawalRequest
	err := r.db.WithContext(ctx).
		Preload("Wallet").
		Where(eq("merchant_id", merchantID)).
		Order(desc("created_at")).
		Limit(limit).
		Find(&requests).Error
	return requests, err
}

func (r *WithdrawalRequestRepo) ListByMerchantPage(ctx context.Context, merchantID uuid.UUID, page, limit int) ([]models.WithdrawalRequest, int64, error) {
	if page < 1 {
		page = 1
	}
	if limit < 1 || limit > 200 {
		limit = 20
	}
	var total int64
	if err := r.db.WithContext(ctx).Model(&models.WithdrawalRequest{}).Where(eq("merchant_id", merchantID)).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var requests []models.WithdrawalRequest
	err := r.db.WithContext(ctx).
		Where(eq("merchant_id", merchantID)).
		Order(desc("created_at")).
		Limit(limit).Offset((page - 1) * limit).
		Find(&requests).Error
	return requests, total, err
}

// ListByMerchantStatusPage is ListByMerchantPage narrowed to a set of statuses.
// An empty set returns every request.
func (r *WithdrawalRequestRepo) ListByMerchantStatusPage(ctx context.Context, merchantID uuid.UUID, statuses []string, page, limit int) ([]models.WithdrawalRequest, error) {
	if page < 1 {
		page = 1
	}
	if limit < 1 || limit > 200 {
		limit = 20
	}
	query := r.db.WithContext(ctx).Where(eq("merchant_id", merchantID))
	if len(statuses) > 0 {
		query = query.Where(in("status", statuses))
	}
	var requests []models.WithdrawalRequest
	err := query.Order(desc("created_at")).Limit(limit).Offset((page - 1) * limit).Find(&requests).Error
	return requests, err
}

// CountByMerchantStatus returns how many requests the merchant has per status.
func (r *WithdrawalRequestRepo) CountByMerchantStatus(ctx context.Context, merchantID uuid.UUID) (map[string]int64, error) {
	type row struct {
		Status string
		Count  int64
	}
	var rows []row
	if err := r.db.WithContext(ctx).
		Model(&models.WithdrawalRequest{}).
		Clauses(project(field("status"), rowCount("count"))).
		Where(eq("merchant_id", merchantID)).
		Group("status").
		Find(&rows).Error; err != nil {
		return nil, err
	}
	counts := make(map[string]int64, len(rows))
	for _, row := range rows {
		counts[row.Status] = row.Count
	}
	return counts, nil
}

func (r *WithdrawalRequestRepo) ListByDomainPage(ctx context.Context, merchantID, domainID uuid.UUID, page, limit int) ([]models.WithdrawalRequest, int64, error) {
	if page < 1 {
		page = 1
	}
	if limit < 1 || limit > 200 {
		limit = 20
	}
	base := r.db.WithContext(ctx).Where(clause.And(eq("merchant_id", merchantID), eq("domain_id", domainID)))
	var total int64
	if err := base.Model(&models.WithdrawalRequest{}).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var requests []models.WithdrawalRequest
	err := base.
		Order(desc("created_at")).
		Limit(limit).Offset((page - 1) * limit).
		Find(&requests).Error
	return requests, total, err
}

func (r *WithdrawalRequestRepo) List(ctx context.Context, status string, limit int) ([]models.WithdrawalRequest, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	query := r.db.WithContext(ctx).Preload("Merchant").Preload("Wallet").Order(desc("created_at")).Limit(limit)
	if status != "" {
		query = query.Where(eq("status", status))
	}
	var requests []models.WithdrawalRequest
	err := query.Find(&requests).Error
	return requests, err
}

func (r *WithdrawalRequestRepo) ListPage(ctx context.Context, page, limit int, status string) ([]models.WithdrawalRequest, int64, error) {
	if page < 1 {
		page = 1
	}
	if limit < 1 || limit > 200 {
		limit = 50
	}
	status = strings.TrimSpace(status)
	var total int64
	countQuery := r.db.WithContext(ctx).Model(&models.WithdrawalRequest{})
	if status != "" {
		countQuery = countQuery.Where(eq("status", status))
	}
	if err := countQuery.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var requests []models.WithdrawalRequest
	query := r.db.WithContext(ctx).Preload("Merchant").Preload("Wallet")
	if status != "" {
		query = query.Where(eq("status", status))
	}
	err := query.Order(desc("created_at")).Limit(limit).Offset((page - 1) * limit).Find(&requests).Error
	return requests, total, err
}

func (r *WithdrawalRequestRepo) ListProcessingWithTxHash(ctx context.Context, limit int) ([]models.WithdrawalRequest, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var requests []models.WithdrawalRequest
	err := r.db.WithContext(ctx).
		Preload("Merchant").Preload("Wallet").
		Where(eq("status", models.WithdrawalStatusProcessing)).
		Where(ne("tx_hash", "")).
		Order(asc("updated_at")).
		Limit(limit).
		Find(&requests).Error
	return requests, err
}

func (r *WithdrawalRequestRepo) Find(ctx context.Context, id uuid.UUID) (*models.WithdrawalRequest, error) {
	var request models.WithdrawalRequest
	err := r.db.WithContext(ctx).Preload("Merchant").Preload("Wallet").First(&request, eq("id", id)).Error
	if err != nil {
		return nil, err
	}
	return &request, nil
}

func (r *WithdrawalRequestRepo) FindByDomain(ctx context.Context, merchantID, domainID, id uuid.UUID) (*models.WithdrawalRequest, error) {
	var request models.WithdrawalRequest
	err := r.db.WithContext(ctx).
		Preload("Merchant").
		Preload("Wallet").
		Where(clause.And(eq("merchant_id", merchantID), eq("domain_id", domainID), eq("id", id))).
		First(&request).Error
	if err != nil {
		return nil, err
	}
	return &request, nil
}

func (r *WithdrawalRequestRepo) FindByDomainIdempotencyKey(ctx context.Context, merchantID, domainID uuid.UUID, key string) (*models.WithdrawalRequest, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, gorm.ErrRecordNotFound
	}
	var request models.WithdrawalRequest
	err := r.db.WithContext(ctx).
		Preload("Merchant").
		Preload("Wallet").
		Where(clause.And(eq("merchant_id", merchantID), eq("domain_id", domainID), eq("idempotency_key", key))).
		Order(desc("created_at")).
		First(&request).Error
	if err != nil {
		return nil, err
	}
	return &request, nil
}

func (r *WithdrawalRequestRepo) SumActiveAmountRawByMerchantSince(ctx context.Context, merchantID uuid.UUID, chain string, token *string, symbol string, since time.Time, excludeIDs ...uuid.UUID) (*big.Int, error) {
	return sumOutboundVelocity(ctx, r.db, &models.WithdrawalRequest{}, []string{
		models.WithdrawalStatusPending, models.WithdrawalStatusProcessing, models.WithdrawalStatusApproved, models.WithdrawalStatusFinalized,
	}, merchantID, chain, token, symbol, since, excludeIDs)
}

func (r *WithdrawalRequestRepo) RecordBroadcast(ctx context.Context, id uuid.UUID, reviewedBy string, txHash string) error {
	txHash = strings.TrimSpace(txHash)
	if txHash == "" {
		return ErrTxHashRequired
	}
	now := time.Now()
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var request models.WithdrawalRequest
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			First(&request, clause.And(eq("id", id), eq("status", models.WithdrawalStatusProcessing))).Error; err != nil {
			return err
		}
		if request.TxHash != "" {
			return checkBroadcastHash(request.Chain, request.TxHash, txHash)
		}
		result := tx.Model(&models.WithdrawalRequest{}).
			Where(clause.And(eq("id", id), eq("status", models.WithdrawalStatusProcessing))).
			Updates(map[string]any{
				"reviewed_by":    reviewedBy,
				"reviewed_at":    &now,
				"tx_hash":        txHash,
				"broadcasted_at": &now,
				"error":          "",
				"updated_at":     now,
			})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		request.ReviewedBy = reviewedBy
		request.ReviewedAt = &now
		request.TxHash = txHash
		request.BroadcastedAt = &now
		request.Error = ""
		request.UpdatedAt = now
		return recordPayoutLifecycleWithDB(ctx, tx, constants.WebhookEventPayoutBroadcastV1, request)
	})
}

func (r *WithdrawalRequestRepo) FinalizeProcessingWithLedger(ctx context.Context, id uuid.UUID, ledger *LedgerRepo) error {
	if ledger == nil {
		return ErrLedgerReservationRequired
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var request models.WithdrawalRequest
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).
			First(&request, clause.And(eq("id", id), eq("status", models.WithdrawalStatusProcessing), ne("tx_hash", ""))).Error; err != nil {
			return err
		}
		if err := NewLedgerRepo(tx).PostWithdrawalDebitWithDB(ctx, tx, request, request.TxHash); err != nil {
			return err
		}
		now := time.Now()
		result := tx.Model(&models.WithdrawalRequest{}).
			Where(clause.And(eq("id", id), eq("status", models.WithdrawalStatusProcessing))).
			Updates(map[string]any{
				"status":       models.WithdrawalStatusFinalized,
				"reviewed_at":  &now,
				"finalized_at": &now,
				"error":        "",
				"updated_at":   now,
			})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		request.Status = models.WithdrawalStatusFinalized
		request.ReviewedAt = &now
		request.FinalizedAt = &now
		request.Error = ""
		request.UpdatedAt = now
		return recordPayoutLifecycleWithDB(ctx, tx, constants.WebhookEventPayoutFinalizedV1, request)
	})
}

func (r *WithdrawalRequestRepo) MarkApproved(ctx context.Context, id uuid.UUID, reviewedBy string, txHash string) error {
	txHash = strings.TrimSpace(txHash)
	if txHash == "" {
		return ErrTxHashRequired
	}
	now := time.Now()
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var request models.WithdrawalRequest
		statuses := []string{models.WithdrawalStatusPending, models.WithdrawalStatusProcessing}
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&request, clause.And(eq("id", id), in("status", statuses))).Error; err != nil {
			return err
		}
		if err := checkBroadcastHash(request.Chain, request.TxHash, txHash); err != nil {
			return err
		}
		result := tx.Model(&models.WithdrawalRequest{}).
			Where(clause.And(eq("id", id), in("status", statuses))).
			Updates(map[string]any{
				"status":         models.WithdrawalStatusFinalized,
				"reviewed_by":    reviewedBy,
				"reviewed_at":    &now,
				"tx_hash":        txHash,
				"broadcasted_at": &now,
				"finalized_at":   &now,
				"error":          "",
				"updated_at":     now,
			})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		request.Status = models.WithdrawalStatusFinalized
		request.ReviewedBy = reviewedBy
		request.ReviewedAt = &now
		request.TxHash = txHash
		request.BroadcastedAt = &now
		request.FinalizedAt = &now
		request.Error = ""
		request.UpdatedAt = now
		return recordPayoutLifecycleWithDB(ctx, tx, constants.WebhookEventPayoutFinalizedV1, request)
	})
}

func (r *WithdrawalRequestRepo) MarkRejected(ctx context.Context, id uuid.UUID, reviewedBy string, reason string) error {
	now := time.Now()
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var request models.WithdrawalRequest
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			First(&request, clause.And(eq("id", id), eq("status", models.WithdrawalStatusPending))).Error; err != nil {
			return err
		}
		result := tx.Model(&models.WithdrawalRequest{}).
			Where(clause.And(eq("id", id), eq("status", models.WithdrawalStatusPending))).
			Updates(map[string]any{
				"status":      models.WithdrawalStatusRejected,
				"reviewed_by": reviewedBy,
				"reviewed_at": &now,
				"error":       reason,
				"updated_at":  now,
			})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		if err := NewLedgerRepo(tx).VoidWithdrawalHoldWithDB(ctx, tx, id); err != nil {
			return err
		}
		request.Status = models.WithdrawalStatusRejected
		request.ReviewedBy = reviewedBy
		request.ReviewedAt = &now
		request.Error = reason
		request.UpdatedAt = now
		return recordPayoutLifecycleWithDB(ctx, tx, constants.WebhookEventPayoutRejectedV1, request)
	})
}

func (r *WithdrawalRequestRepo) MarkFailed(ctx context.Context, id uuid.UUID, reviewedBy string, errText string) error {
	now := time.Now()
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var request models.WithdrawalRequest
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			First(&request, clause.And(eq("id", id), in("status", []string{models.WithdrawalStatusPending, models.WithdrawalStatusProcessing}))).Error; err != nil {
			return err
		}
		result := tx.Model(&models.WithdrawalRequest{}).
			Where(clause.And(eq("id", id), in("status", []string{models.WithdrawalStatusPending, models.WithdrawalStatusProcessing}))).
			Updates(map[string]any{
				"status":      models.WithdrawalStatusFailed,
				"reviewed_by": reviewedBy,
				"reviewed_at": &now,
				"error":       errText,
				"updated_at":  now,
			})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		if strings.TrimSpace(request.TxHash) == "" {
			if err := NewLedgerRepo(tx).VoidWithdrawalHoldWithDB(ctx, tx, id); err != nil {
				return err
			}
		}
		request.Status = models.WithdrawalStatusFailed
		request.ReviewedBy = reviewedBy
		request.ReviewedAt = &now
		request.Error = errText
		request.UpdatedAt = now
		return recordPayoutLifecycleWithDB(ctx, tx, constants.WebhookEventPayoutFailedV1, request)
	})
}

func (r *WithdrawalRequestRepo) MarkFailedFinalWithLedgerRelease(ctx context.Context, id uuid.UUID, reviewedBy string, errText string, ledger *LedgerRepo) error {
	if ledger == nil {
		return ErrLedgerReservationRequired
	}
	now := time.Now()
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var request models.WithdrawalRequest
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).
			First(&request, clause.And(eq("id", id), eq("status", models.WithdrawalStatusProcessing), ne("tx_hash", ""))).Error; err != nil {
			return err
		}
		result := tx.Model(&models.WithdrawalRequest{}).
			Where(clause.And(eq("id", id), eq("status", models.WithdrawalStatusProcessing))).
			Updates(map[string]any{
				"status":       models.WithdrawalStatusFailed,
				"reviewed_by":  reviewedBy,
				"reviewed_at":  &now,
				"finalized_at": &now,
				"error":        errText,
				"updated_at":   now,
			})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		if err := NewLedgerRepo(tx).VoidWithdrawalHoldWithDB(ctx, tx, id); err != nil {
			return err
		}
		request.Status = models.WithdrawalStatusFailed
		request.ReviewedBy = reviewedBy
		request.ReviewedAt = &now
		request.FinalizedAt = &now
		request.Error = errText
		request.UpdatedAt = now
		return recordPayoutLifecycleWithDB(ctx, tx, constants.WebhookEventPayoutFailedV1, request)
	})
}

func (r *WithdrawalRequestRepo) SetProcessingError(ctx context.Context, id uuid.UUID, errText string) error {
	result := r.db.WithContext(ctx).Model(&models.WithdrawalRequest{}).
		Where(clause.And(eq("id", id), eq("status", models.WithdrawalStatusProcessing))).
		Update("error", errText)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

func (r *WithdrawalRequestRepo) LockPending(ctx context.Context, id uuid.UUID) (*models.WithdrawalRequest, error) {
	var request models.WithdrawalRequest
	err := r.db.WithContext(ctx).
		Clauses(clause.Locking{Strength: "UPDATE"}).
		Preload("Merchant").
		Preload("Wallet").
		First(&request, clause.And(eq("id", id), eq("status", models.WithdrawalStatusPending))).Error
	if err != nil {
		return nil, err
	}
	return &request, nil
}

func (r *WithdrawalRequestRepo) ApproveWithTransfer(ctx context.Context, id uuid.UUID, reviewedBy string, ledger *LedgerRepo, transfer func(*models.WithdrawalRequest) (string, error)) (*models.WithdrawalRequest, error) {
	if transfer == nil {
		return nil, errors.New("transfer callback is required")
	}
	if ledger == nil {
		return nil, ErrLedgerReservationRequired
	}

	var request models.WithdrawalRequest
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Preload("Merchant").
			Preload("Wallet").
			First(&request, clause.And(eq("id", id), eq("status", models.WithdrawalStatusPending))).Error; err != nil {
			return err
		}

		lockKey := withdrawalWalletChainLockKey(request.WalletID, request.Chain)
		if err := lockTransactionKey(ctx, tx, lockKey); err != nil {
			return err
		}

		var activeCount int64
		if err := tx.Model(&models.WithdrawalRequest{}).
			Where(clause.And(eq("wallet_id", request.WalletID), eq("chain", request.Chain), eq("status", models.WithdrawalStatusProcessing), ne("id", request.ID))).
			Count(&activeCount).Error; err != nil {
			return err
		}
		if activeCount > 0 {
			return ErrWithdrawalWalletBusy
		}
		if err := NewLedgerRepo(tx).RequireWithdrawalHoldWithDB(ctx, tx, request.ID); err != nil {
			return err
		}

		now := time.Now()
		result := tx.Model(&models.WithdrawalRequest{}).
			Where(clause.And(eq("id", id), eq("status", models.WithdrawalStatusPending))).
			Updates(map[string]any{
				"status":      models.WithdrawalStatusProcessing,
				"reviewed_by": reviewedBy,
				"reviewed_at": &now,
				"error":       "",
			})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		request.Status = models.WithdrawalStatusProcessing
		request.ReviewedBy = reviewedBy
		request.ReviewedAt = &now
		request.Error = ""
		return nil
	})
	if err != nil {
		return nil, err
	}

	txHash, transferErr := transfer(&request)
	if transferErr != nil {
		if OutboundTransferFailureBroadcastUncertain(transferErr) {
			errText := "broadcast outcome uncertain: " + transferErr.Error()
			request.Status = models.WithdrawalStatusProcessing
			if persistErr := r.SetProcessingError(ctx, id, errText); persistErr != nil {
				log.Printf("withdrawal processing error persist request_id=%s error=%v", id, persistErr)
				return &request, errors.Join(transferErr, fmt.Errorf("persist uncertain broadcast state: %w", persistErr))
			}
			request.Error = errText
			return &request, transferErr
		}
		if persistErr := r.MarkFailed(ctx, id, reviewedBy, transferErr.Error()); persistErr != nil {
			log.Printf("withdrawal failure persist request_id=%s error=%v", id, persistErr)
			request.Status = models.WithdrawalStatusProcessing
			return &request, errors.Join(transferErr, fmt.Errorf("persist withdrawal failure: %w", persistErr))
		}
		request.Status = models.WithdrawalStatusFailed
		request.Error = transferErr.Error()
		return &request, transferErr
	}
	if err := r.RecordBroadcast(ctx, id, reviewedBy, txHash); err != nil {
		errText := "broadcast sent but tx hash persist failed: " + err.Error()
		request.Status = models.WithdrawalStatusProcessing
		request.TxHash = strings.TrimSpace(txHash)
		if persistErr := r.SetProcessingError(ctx, id, errText); persistErr != nil {
			log.Printf("withdrawal broadcast persistence recovery request_id=%s error=%v", id, persistErr)
			return &request, errors.Join(err, fmt.Errorf("persist broadcast recovery state: %w", persistErr))
		}
		request.Error = errText
		return &request, err
	}
	now := time.Now()
	request.Status = models.WithdrawalStatusProcessing
	request.ReviewedBy = reviewedBy
	request.ReviewedAt = &now
	request.BroadcastedAt = &now
	request.TxHash = strings.TrimSpace(txHash)
	request.Error = ""
	return &request, nil
}

func (r *WithdrawalRequestRepo) ApproveForOutbound(ctx context.Context, id uuid.UUID, reviewedBy string, ledger *LedgerRepo, outbound *OutboundTransactionRepo, guards ...OutboundPolicyGuard[models.WithdrawalRequest]) (*models.WithdrawalRequest, *models.OutboundTransaction, error) {
	if ledger == nil {
		return nil, nil, ErrLedgerReservationRequired
	}
	if outbound == nil {
		return nil, nil, ErrOutboundTransactionInvalid
	}

	var request models.WithdrawalRequest
	var outboundTx *models.OutboundTransaction
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Preload("Merchant").
			Preload("Wallet").
			First(&request, clause.And(eq("id", id), eq("status", models.WithdrawalStatusPending))).Error; err != nil {
			return err
		}

		if err := runOutboundPolicyGuards(ctx, tx, request.MerchantID, request.Chain, request.Token, request, guards); err != nil {
			return err
		}
		lockKey := withdrawalWalletChainLockKey(request.WalletID, request.Chain)
		if err := lockTransactionKey(ctx, tx, lockKey); err != nil {
			return err
		}

		var activeCount int64
		if err := tx.Model(&models.WithdrawalRequest{}).
			Where(clause.And(eq("wallet_id", request.WalletID), eq("chain", request.Chain), eq("status", models.WithdrawalStatusProcessing), ne("id", request.ID))).
			Count(&activeCount).Error; err != nil {
			return err
		}
		if activeCount > 0 {
			return ErrWithdrawalWalletBusy
		}
		if err := NewLedgerRepo(tx).RequireWithdrawalHoldWithDB(ctx, tx, request.ID); err != nil {
			return err
		}

		now := time.Now()
		result := tx.Model(&models.WithdrawalRequest{}).
			Where(clause.And(eq("id", id), eq("status", models.WithdrawalStatusPending))).
			Updates(map[string]any{
				"status":      models.WithdrawalStatusProcessing,
				"reviewed_by": reviewedBy,
				"reviewed_at": &now,
				"error":       "",
			})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		request.Status = models.WithdrawalStatusProcessing
		request.ReviewedBy = reviewedBy
		request.ReviewedAt = &now
		request.Error = ""

		created, _, err := NewOutboundTransactionRepo(tx).CreateForWithdrawal(ctx, request, reviewedBy)
		if err != nil {
			return err
		}
		outboundTx = created
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return &request, outboundTx, nil
}

func withdrawalWalletChainLockKey(walletID uuid.UUID, chain string) string {
	return fmt.Sprintf("withdrawal-wallet-chain:%s:%s", walletID, strings.ToLower(strings.TrimSpace(chain)))
}

func recordPayoutLifecycleWithDB(ctx context.Context, tx *gorm.DB, eventType string, request models.WithdrawalRequest) error {
	if request.DomainID == nil || *request.DomainID == uuid.Nil {
		return errors.Join(ErrMoneyEventOutboxInvalid, gorm.ErrInvalidData, errors.New("withdrawal domain is required for lifecycle delivery"))
	}
	payload := webhooksvc.NewPayoutPayload(eventType, request)
	_, _, err := NewMoneyEventOutboxRepo(tx).RecordLifecycleWithDB(ctx, tx, payload)
	return err
}
