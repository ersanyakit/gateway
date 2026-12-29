package repositories

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"core/models"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var ErrIdempotencyConflict = errors.New("idempotency key was already used with a different request")

type IdempotencyRepo struct {
	db *gorm.DB
}

func NewIdempotencyRepo(db *gorm.DB) *IdempotencyRepo {
	return &IdempotencyRepo{db: db}
}

func (r *IdempotencyRepo) RequestHash(payload any) (string, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:]), nil
}

func (r *IdempotencyRepo) Begin(ctx context.Context, domainID, merchantID uuid.UUID, key, requestHash string, ttl time.Duration) (*models.IdempotencyKey, bool, error) {
	if key == "" {
		return nil, true, nil
	}
	expiresAt := time.Now().Add(ttl)
	record := &models.IdempotencyKey{
		ID:          uuid.New(),
		DomainID:    domainID,
		MerchantID:  merchantID,
		Key:         key,
		RequestHash: requestHash,
		Status:      models.IdempotencyStatusInProgress,
		ExpiresAt:   &expiresAt,
	}
	// The unique key serializes the first insert. Hold the conflicting row
	// until the failed-to-in-progress transition commits so only one retry
	// can own it. Never reopen a completed order just because its TTL elapsed.
	var current models.IdempotencyKey
	claimed := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		inserted := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "domain_id"}, {Name: "key"}}, DoNothing: true}).Create(record)
		if inserted.Error != nil {
			return inserted.Error
		}
		if inserted.RowsAffected == 1 {
			current = *record
			claimed = true
			return nil
		}
		if err := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).
			Where(eq("domain_id", domainID)).Where(eq("key", key)).First(&current).Error; err != nil {
			return err
		}
		if current.MerchantID != merchantID || current.RequestHash != requestHash {
			return ErrIdempotencyConflict
		}
		if current.Status != models.IdempotencyStatusFailed {
			return nil
		}
		current.Status = models.IdempotencyStatusInProgress
		current.PaymentSessionID = nil
		current.ResourceType = ""
		current.ResourceID = nil
		current.ResponseBody = ""
		current.Error = ""
		current.ExpiresAt = &expiresAt
		claimed = true
		return tx.Save(&current).Error
	})
	if errors.Is(err, ErrIdempotencyConflict) {
		return &current, false, err
	}
	if err != nil {
		return nil, false, err
	}
	return &current, claimed, nil
}

func (r *IdempotencyRepo) Complete(ctx context.Context, id uuid.UUID, sessionID uuid.UUID, responseBody string) error {
	return r.finish(ctx, eq("id", id), map[string]any{
		"status":             models.IdempotencyStatusCompleted,
		"payment_session_id": &sessionID,
		"resource_type":      "payment_session",
		"resource_id":        &sessionID,
		"response_body":      responseBody,
		"error":              "",
		"updated_at":         time.Now(),
	})
}

func (r *IdempotencyRepo) CompleteResource(ctx context.Context, id uuid.UUID, resourceType string, resourceID uuid.UUID, responseBody string) error {
	return r.finish(ctx, eq("id", id), map[string]any{
		"status":        models.IdempotencyStatusCompleted,
		"resource_type": resourceType,
		"resource_id":   &resourceID,
		"response_body": responseBody,
		"error":         "",
		"updated_at":    time.Now(),
	})
}

func (r *IdempotencyRepo) CompleteResourceByKey(ctx context.Context, domainID uuid.UUID, key string, resourceType string, resourceID uuid.UUID, responseBody string) error {
	return r.finish(ctx, clause.And(eq("domain_id", domainID), eq("key", key)), map[string]any{
		"status":        models.IdempotencyStatusCompleted,
		"resource_type": resourceType,
		"resource_id":   &resourceID,
		"response_body": responseBody,
		"error":         "",
		"updated_at":    time.Now(),
	})
}

func (r *IdempotencyRepo) Fail(ctx context.Context, id uuid.UUID, errText string) error {
	return r.finish(ctx, eq("id", id), map[string]any{
		"status":     models.IdempotencyStatusFailed,
		"error":      errText,
		"updated_at": time.Now(),
	})
}

// A delayed failure must never clear a committed response or make it retryable.
func (r *IdempotencyRepo) finish(ctx context.Context, scope clause.Expression, updates map[string]any) error {
	result := r.db.WithContext(ctx).Model(&models.IdempotencyKey{}).Where(scope).
		Where(eq("status", models.IdempotencyStatusInProgress)).Updates(updates)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return gorm.ErrRecordNotFound
	}
	return nil
}
