package repositories

import (
	"context"
	"sync"

	"core/models"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// The worker checks a bounded page per tick. A missing or unconfirmed receipt
// can remain in processing indefinitely, so always taking the oldest page can
// prevent later broadcasts from ever reaching finality. The position belongs
// to this worker instance only. No lifecycle timestamps are touched by polls.
type transferFinalityPage struct {
	mu    sync.Mutex
	after uuid.UUID
}

func (r *WithdrawalRequestRepo) NextProcessingWithTxHash(ctx context.Context, limit int) ([]models.WithdrawalRequest, error) {
	return nextTransferPage(ctx, r.db, &r.finality, limit, models.WithdrawalStatusProcessing, "tx_hash",
		func(w *models.WithdrawalRequest) uuid.UUID { return w.ID })
}

func (r *RefundRepo) NextProcessingWithTxHash(ctx context.Context, limit int) ([]models.Refund, error) {
	return nextTransferPage(ctx, r.db, &r.finality, limit, models.RefundStatusProcessing, "tx_hash",
		func(r *models.Refund) uuid.UUID { return r.ID })
}

func (r *SweepJobRepo) NextProcessingWithTxHash(ctx context.Context, limit int) ([]models.SweepJob, error) {
	return nextTransferPage(ctx, r.db, &r.finality, limit, models.SweepJobStatusProcessing, "sweep_tx_hash",
		func(s *models.SweepJob) uuid.UUID { return s.ID })
}

func nextTransferPage[T any](ctx context.Context, db *gorm.DB, page *transferFinalityPage, limit int, status, hashColumn string, id func(*T) uuid.UUID) ([]T, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	page.mu.Lock()
	defer page.mu.Unlock()
	// IDs are immutable. Removing finalized rows from earlier pages must
	// not shift the remaining rows past the next lookup, as OFFSET would.
	var rows []T
	read := func(after uuid.UUID) error {
		query := db.WithContext(ctx).Where(eq("status", status)).Where(nonBlank(hashColumn))
		if after != uuid.Nil {
			query = query.Where(gt("id", after))
		}
		return query.Order(asc("id")).Limit(limit + 1).Find(&rows).Error
	}
	if err := read(page.after); err != nil {
		return nil, err
	}
	if len(rows) == 0 && page.after != uuid.Nil {
		// The remainder could have finalized on another instance.
		if err := read(uuid.Nil); err != nil {
			return nil, err
		}
	}
	page.after = uuid.Nil
	if len(rows) > limit {
		rows = rows[:limit]
		page.after = id(&rows[limit-1])
	}
	return rows, nil
}
