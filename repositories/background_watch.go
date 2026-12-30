package repositories

import (
	"context"
	"time"

	"core/constants"
	"core/models"

	"gorm.io/gorm/clause"
)

// ListBackgroundCheckouts returns checkouts whose deposit address may still
// receive money: payable sessions selected or updated after payableSince, and
// expired or canceled sessions updated after closedSince.
func (r *PaymentRepo) ListBackgroundCheckouts(ctx context.Context, chainID constants.ChainID, payableSince, closedSince time.Time, limit int) ([]models.PaymentSession, error) {
	var sessions []models.PaymentSession
	err := r.db.WithContext(ctx).
		Where(eq("selected_chain_id", chainID)).
		Where(ne("deposit_address", "")).
		Where(eq("paid_at", nil)).
		Where(clause.Or(
			clause.And(eligibleCheckout(), gte("updated_at", payableSince)),
			clause.And(in("status", []string{models.PaymentStatusExpired, models.PaymentStatusCanceled}), gte("updated_at", closedSince)),
		)).
		Order(desc("updated_at")).
		Limit(limit).
		Find(&sessions).Error
	return sessions, err
}

// ListStaticForChain returns static deposit wallets scoped to one chain.
func (r *WalletRepo) ListStaticForChain(ctx context.Context, chainPrefix string, limit int) ([]models.Wallet, error) {
	var wallets []models.Wallet
	err := r.DB().WithContext(ctx).
		Where(likeMatch("product_id", chainPrefix+"%")).
		Order(desc("created_at")).
		Limit(limit).
		Find(&wallets).Error
	return wallets, err
}
