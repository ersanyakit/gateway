package repositories

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"core/constants"
	"core/models"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const gasPrefundLookupWindow = 24 * time.Hour

// RecordGasPrefund keeps a broadcast prefund until its cost can be verified.
func (r *OutboundTransactionRepo) RecordGasPrefund(ctx context.Context, job models.SweepJob, reserve models.Wallet, native models.NetworkFee, toAddress, txHash string) error {
	txHash = strings.TrimSpace(txHash)
	if txHash == "" || !positiveRawAmount(native.AmountRaw) || reserve.MerchantID != job.MerchantID {
		return ErrOutboundTransactionInvalid
	}
	domainID := reserve.DomainID
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		repo := NewOutboundTransactionRepo(tx)
		row, _, err := repo.Create(ctx, OutboundTransactionCreate{
			IdempotencyKey: fmt.Sprintf("%s:%d:%s", models.OutboundResourceGasPrefund, job.ChainID, txHash),
			ResourceType:   models.OutboundResourceGasPrefund, ResourceID: job.ID,
			MerchantID: job.MerchantID, DomainID: &domainID, WalletID: reserve.ID,
			ChainID: job.ChainID, ChainName: constants.ChainName(job.ChainID),
			Symbol: native.Symbol, Decimals: native.Decimals, AmountRaw: native.AmountRaw,
			ToAddress: toAddress, ActorID: "sweep_worker", CorrelationID: "sweep_job:" + job.ID.String(),
		})
		if err != nil {
			return err
		}
		return repo.MarkBroadcasted(ctx, row.ID, txHash)
	})
}

func (r *OutboundTransactionRepo) PendingGasPrefunds(ctx context.Context, limit int) ([]models.OutboundTransaction, error) {
	var rows []models.OutboundTransaction
	err := r.db.WithContext(ctx).Where(eq("resource_type", models.OutboundResourceGasPrefund)).
		Where(eq("status", models.OutboundStatusBroadcasted)).Order(asc("updated_at")).Limit(limit).Find(&rows).Error
	return rows, err
}

// DeferGasPrefund moves an unconfirmed prefund behind the others. A dropped
// transaction never costs anything, so stop looking for it after a day.
func (r *OutboundTransactionRepo) DeferGasPrefund(ctx context.Context, row models.OutboundTransaction) error {
	now := time.Now()
	updates := map[string]any{"updated_at": now}
	if row.BroadcastedAt != nil && now.Sub(*row.BroadcastedAt) > gasPrefundLookupWindow {
		updates["status"] = models.OutboundStatusAbandoned
		updates["error_category"] = "prefund_not_confirmed"
	}
	return r.updateState(ctx, row.ID, []string{models.OutboundStatusBroadcasted}, updates)
}

// FinalizeGasPrefund books the coins sent and the fee as platform costs. The
// deposit wallet spends the coins on gas, so they are not merchant money.
func (r *OutboundTransactionRepo) FinalizeGasPrefund(ctx context.Context, id uuid.UUID, proof models.Transaction) error {
	if proof.NetworkFee == nil {
		return errors.New("gas prefund has no verified network fee")
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row models.OutboundTransaction
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			First(&row, clause.And(eq("id", id), eq("status", models.OutboundStatusBroadcasted), eq("resource_type", models.OutboundResourceGasPrefund))).Error; err != nil {
			return err
		}
		if row.TxHash != proof.Hash || row.ChainID != proof.ChainID || row.AmountRaw != proof.Amount {
			return ErrOutboundTransactionInvalid
		}
		cost := *proof.NetworkFee
		total, ok := new(big.Int).SetString(cost.AmountRaw, 10)
		if !ok {
			return ErrOutboundTransactionInvalid
		}
		if proof.Status == models.TransactionStatusConfirmed {
			sent, _ := new(big.Int).SetString(proof.Amount, 10)
			total.Add(total, sent)
		}
		cost.AmountRaw = total.String()
		if err := NewLedgerRepo(tx).PostNetworkFeeWithDB(ctx, tx, row, cost); err != nil {
			return err
		}
		now := time.Now()
		status := models.OutboundStatusFinalized
		if proof.Status == models.TransactionStatusFailed {
			status = models.OutboundStatusAbandoned
		}
		return NewOutboundTransactionRepo(tx).updateState(ctx, id, nil, map[string]any{"status": status, "finalized_at": &now, "updated_at": now})
	})
}
