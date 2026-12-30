package repositories

import (
	"context"
	"math"
	"time"

	"core/constants"
	"core/models"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Time ranges are half-open. Now is fixed across the count, page and response
// to keep an expiring session in the same bucket throughout one request.
type PaymentHistoryFilter struct {
	Now                             time.Time
	CreatedFrom, CreatedBefore      *time.Time
	PaidFrom, PaidBefore            *time.Time
	OrderID, UserID, Symbol, Status string
	ChainID                         *constants.ChainID
	OldestFirst                     bool
}

func (f PaymentHistoryFilter) apply(db *gorm.DB) *gorm.DB {
	if f.CreatedFrom != nil {
		db = db.Where(gte("created_at", *f.CreatedFrom))
	}
	if f.CreatedBefore != nil {
		db = db.Where(lt("created_at", *f.CreatedBefore))
	}
	if f.PaidFrom != nil {
		db = db.Where(gte("paid_at", *f.PaidFrom))
	}
	if f.PaidBefore != nil {
		db = db.Where(lt("paid_at", *f.PaidBefore))
	}
	if f.OrderID != "" {
		db = db.Where(eq("order_id", f.OrderID))
	}
	if f.UserID != "" {
		db = db.Where(eq("user_id", f.UserID))
	}
	if f.Symbol != "" {
		db = db.Where(eq("selected_symbol", f.Symbol))
	}
	if f.ChainID != nil {
		db = db.Where(eq("selected_chain_id", *f.ChainID))
	}
	if f.Status != "" {
		db = db.Where(comparison{effectivePaymentStatus(f.Now), opEqual, f.Status})
	}
	return db
}

// Mirrors the checkout status while the expiry worker is catching up. Old
// donation links can still be paid even if an earlier worker expired them.
func effectivePaymentStatus(now time.Time) clause.Expression {
	donation := eq("link_type", models.PaymentLinkTypeDonation)
	selected := clause.And(ne("selected_chain_id", nil), nonBlank("selected_symbol"), nonBlank("deposit_address"))
	expired := clause.And(expirablePayment(), noCheckoutHold(now), ne("link_type", models.PaymentLinkTypeDonation), lt("expires_at", now))
	return chooseValue(clause.And(donation, eq("status", models.PaymentStatusExpired)),
		chooseValue(selected, models.PaymentStatusAwaitingPayment, models.PaymentStatusPending),
		chooseValue(expired, models.PaymentStatusExpired, column("status")))
}

func (r *PaymentRepo) history(ctx context.Context, merchantID, domainID uuid.UUID, f PaymentHistoryFilter) *gorm.DB {
	return r.db.WithContext(ctx).Model(&models.PaymentSession{}).
		Where(eq("merchant_id", merchantID)).Where(eq("domain_id", domainID)).Scopes(f.apply)
}

func (r *PaymentRepo) HistoryPage(ctx context.Context, merchantID, domainID uuid.UUID, filter PaymentHistoryFilter, page, limit int) ([]models.PaymentSession, int64, error) {
	if page < 1 {
		page = 1
	}
	if limit < 1 || limit > 200 {
		limit = 20
	}
	if (page - 1) > math.MaxInt/limit {
		return nil, 0, gorm.ErrInvalidData
	}
	if filter.Now.IsZero() {
		filter.Now = time.Now()
	}
	base := r.history(ctx, merchantID, domainID, filter).Session(&gorm.Session{})
	var total int64
	if err := base.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var rows []models.PaymentSession
	order := desc
	if filter.OldestFirst {
		order = asc
	}
	err := base.Order(order("created_at")).Order(order("id")).Limit(limit).Offset((page - 1) * limit).Find(&rows).Error
	return rows, total, err
}

type statusProjection struct{ clause.Expression }

func (p statusProjection) Build(b clause.Builder) {
	p.Expression.Build(b)
	b.WriteByte(' ')
	b.WriteQuoted(column("effective_status"))
}

func (r *PaymentRepo) HistoryStats(ctx context.Context, merchantID, domainID uuid.UUID, f PaymentHistoryFilter) (map[string]int64, error) {
	if f.Now.IsZero() {
		f.Now = time.Now()
	}
	var rows []struct {
		EffectiveStatus string
		Count           int64
	}
	err := r.history(ctx, merchantID, domainID, f).
		Clauses(project(statusProjection{effectivePaymentStatus(f.Now)}, rowCount("count"))).
		Group("effective_status").Find(&rows).Error
	if err != nil {
		return nil, err
	}
	counts := make(map[string]int64, len(rows))
	for _, row := range rows {
		counts[row.EffectiveStatus] = row.Count
	}
	return counts, nil
}
