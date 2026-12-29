package repositories

import (
	"context"
	"core/constants"
	"core/models"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type ProviderHealthRepo struct {
	db *gorm.DB
}

func NewProviderHealthRepo(db *gorm.DB) *ProviderHealthRepo {
	return &ProviderHealthRepo{db: db}
}

func (r *ProviderHealthRepo) DB() *gorm.DB { return r.db }

func (r *ProviderHealthRepo) UpsertLatest(ctx context.Context, snapshots []models.ProviderHealthSnapshot) error {
	if r == nil || r.db == nil {
		return errors.New("provider health repository is not configured")
	}
	now := time.Now().UTC()
	for i := range snapshots {
		snapshots[i].ChainName = strings.TrimSpace(snapshots[i].ChainName)
		snapshots[i].ProviderLabel = strings.TrimSpace(snapshots[i].ProviderLabel)
		snapshots[i].ProviderURLHash = strings.TrimSpace(snapshots[i].ProviderURLHash)
		snapshots[i].Status = strings.TrimSpace(snapshots[i].Status)
		snapshots[i].ErrorCategory = strings.TrimSpace(snapshots[i].ErrorCategory)
		snapshots[i].ErrorDetail = strings.TrimSpace(snapshots[i].ErrorDetail)
		snapshots[i].FailoverReason = strings.TrimSpace(snapshots[i].FailoverReason)
		if snapshots[i].ChainName == "" {
			snapshots[i].ChainName = constants.ChainName(snapshots[i].ChainID)
		}
		if snapshots[i].ProviderURLHash == "" {
			return errors.New("provider url hash is required")
		}
		if snapshots[i].ProviderLabel == "" {
			snapshots[i].ProviderLabel = shortProviderHashLabel(snapshots[i].ProviderURLHash)
		}
		if snapshots[i].Status == "" {
			snapshots[i].Status = models.ProviderHealthStatusUnknown
		}
		if snapshots[i].Status == models.ProviderHealthStatusUnhealthy && snapshots[i].ConsecutiveFailures <= 0 {
			snapshots[i].ConsecutiveFailures = 1
		} else if snapshots[i].Status != models.ProviderHealthStatusUnhealthy {
			snapshots[i].ConsecutiveFailures = 0
		}
		if snapshots[i].CheckedAt.IsZero() {
			snapshots[i].CheckedAt = now
		}
	}
	if len(snapshots) == 0 {
		return nil
	}
	changes := clause.AssignmentColumns([]string{
		"chain_name", "provider_label", "reachable", "status", "latest_height", "head_hash",
		"response_latency_ms", "lag_from_reference", "error_category", "error_detail", "selected",
		"failover_reason", "checked_at", "updated_at",
	})
	changes = append(changes, clause.Assignment{
		Column: column("consecutive_failures"),
		Value: chooseValue(eq("excluded.status", models.ProviderHealthStatusUnhealthy),
			increment("provider_health_snapshots.consecutive_failures"), 0),
	})
	return r.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "chain_id"}, {Name: "provider_url_hash"}},
		DoUpdates: changes,
		// A slow response from an earlier health probe must not overwrite a
		// newer observation or reset its consecutive failure counter.
		Where: clause.Where{Exprs: []clause.Expression{gte("excluded.checked_at", column("provider_health_snapshots.checked_at"))}},
	}).Create(&snapshots).Error
}

func shortProviderHashLabel(value string) string {
	value = strings.TrimSpace(value)
	if len(value) > 12 {
		return value[:12]
	}
	return value
}

func (r *ProviderHealthRepo) ListLatest(ctx context.Context) ([]models.ProviderHealthSnapshot, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("provider health repository is not configured")
	}
	var snapshots []models.ProviderHealthSnapshot
	err := r.db.WithContext(ctx).
		Order(asc("chain_id")).Order(desc("selected")).Order(asc("provider_label")).
		Find(&snapshots).Error
	return snapshots, err
}

func (r *ProviderHealthRepo) ListByChain(ctx context.Context, chainID constants.ChainID) ([]models.ProviderHealthSnapshot, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("provider health repository is not configured")
	}
	var snapshots []models.ProviderHealthSnapshot
	err := r.db.WithContext(ctx).
		Where(eq("chain_id", chainID)).
		Order(desc("selected")).Order(asc("provider_label")).
		Find(&snapshots).Error
	return snapshots, err
}
