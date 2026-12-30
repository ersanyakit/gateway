package repositories

import (
	"context"
	"errors"
	"math/big"
	"strings"
	"time"

	"core/constants"
	"core/models"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// A safe pre-broadcast retry may have a new fee quote. Persist the exact
// amount being signed, without changing a previously broadcast intent.
func (r *OutboundTransactionRepo) MarkSweepAttempted(ctx context.Context, out models.OutboundTransaction, job models.SweepJob, intent models.Transaction, destination string) error {
	if out.ResourceType != models.OutboundResourceSweepJob || out.ResourceID != job.ID ||
		out.MerchantID != job.MerchantID || out.WalletID != job.WalletID || out.ChainID != job.ChainID ||
		out.ToAddress != destination || !positiveRawAmount(intent.Amount) || out.Symbol != intent.Symbol || out.Decimals != intent.Decimals ||
		!paymentTokenMatches(job.ChainID, out.Token, intent.Token) || validateSweepJobTransaction(job, intent) != nil ||
		(strings.TrimSpace(ptrString(intent.Token)) != "" && out.AmountRaw != intent.Amount) {
		return ErrSweepJobStateConflict
	}
	if out.TxHash != "" || out.Status == models.OutboundStatusNeedsOperatorAction {
		return errors.New("sweep broadcast already recorded or awaiting operator review")
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Derivation and fee estimation may take time. Recheck the durable
		// source, claim and hold immediately before allowing a send.
		lock := clause.Locking{Strength: "UPDATE"}
		var source models.Transaction
		if err := tx.Clauses(lock).First(&source, eq("unique_hash", job.TransactionUniqueHash)).Error; err != nil {
			return err
		}
		var current models.SweepJob
		if err := tx.Clauses(lock).First(&current, eq("id", job.ID)).Error; err != nil {
			return err
		}
		now := time.Now()
		if current.Status != models.SweepJobStatusProcessing || current.SweepTxHash != "" || current.LockedUntil == nil || !current.LockedUntil.After(now) ||
			source.Status != models.TransactionStatusConfirmed || source.FinalizedAt == nil || source.ReorgedAt != nil ||
			validateSweepJobTransaction(current, source) != nil || source.Hash != intent.Hash || source.Symbol != intent.Symbol || source.Decimals != intent.Decimals ||
			!sweepAmountMatches(source, intent.Amount) {
			return ErrSweepJobStateConflict
		}
		if err := NewLedgerRepo(tx).RequireSweepHoldForJobTransactionWithDB(ctx, tx, current, source); err != nil {
			return err
		}
		return NewOutboundTransactionRepo(tx).updateState(ctx, out.ID, []string{models.OutboundStatusPrepared, models.OutboundStatusFailed}, map[string]any{
			"status": models.OutboundStatusBroadcastAttempted, "amount_raw": intent.Amount, "attempts": increment("attempts"),
			"broadcast_attempted_at": now, "error_category": "", "error_detail": "", "updated_at": now,
		})
	})
}

func sweepAmountMatches(source models.Transaction, amount string) bool {
	gross, ok := new(big.Int).SetString(source.Amount, 10)
	net, valid := new(big.Int).SetString(amount, 10)
	if !ok || !valid || net.Sign() <= 0 || gross.Cmp(net) < 0 {
		return false
	}
	return strings.TrimSpace(ptrString(source.Token)) == "" || gross.Cmp(net) == 0
}

// RecordSweepBroadcast makes the receipt visible to the finalizer and fences
// retries in the same transaction. A broadcast alone never releases a hold.
func (r *SweepJobRepo) RecordSweepBroadcast(ctx context.Context, outbound models.OutboundTransaction, reservationID uuid.UUID, hash string) error {
	hash = strings.TrimSpace(hash)
	if hash == "" {
		return ErrSweepJobTxHashRequired
	}
	if outbound.ResourceType != models.OutboundResourceSweepJob || reservationID == uuid.Nil {
		return ErrSweepJobStateConflict
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		now := time.Now()
		res := tx.Model(&models.SweepJob{}).Where(eq("id", outbound.ResourceID)).
			Where(eq("status", models.SweepJobStatusProcessing)).Where(eq("merchant_id", outbound.MerchantID)).
			Where(eq("wallet_id", outbound.WalletID)).Where(eq("chain_id", outbound.ChainID)).
			Where(clause.Or(eq("sweep_tx_hash", nil), eq("sweep_tx_hash", ""))).
			Updates(map[string]any{"sweep_tx_hash": hash, "next_run_at": nil, "locked_until": nil, "updated_at": now, "last_error": "", "failure_category": ""})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return ErrSweepJobStateConflict
		}
		out := NewOutboundTransactionRepo(tx)
		if err := out.MarkBroadcasted(ctx, outbound.ID, hash); err != nil {
			return err
		}
		res = tx.Model(&models.OutboundChainResourceReservation{}).Where(eq("id", reservationID)).
			Where(eq("outbound_transaction_id", outbound.ID)).Where(eq("status", models.OutboundResourceReservationReserved)).
			Updates(map[string]any{"status": models.OutboundResourceReservationConsumed, "consumed_at": now, "tx_hash": hash, "updated_at": now})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return ErrSweepJobStateConflict
		}
		return nil
	})
}

// SweepOutbound returns the actual transfer intent, which may be smaller than
// the original native deposit because the network charges a fee.
func (r *SweepJobRepo) SweepOutbound(ctx context.Context, job models.SweepJob) (*models.OutboundTransaction, error) {
	if job.SweepTxHash == "" || job.Status != models.SweepJobStatusProcessing {
		return nil, ErrSweepJobStateConflict
	}
	var out models.OutboundTransaction
	err := r.db.WithContext(ctx).Where(eq("resource_type", models.OutboundResourceSweepJob)).
		Where(eq("resource_id", job.ID)).Where(eq("tx_hash", job.SweepTxHash)).
		Where(eq("chain_id", job.ChainID)).Where(eq("merchant_id", job.MerchantID)).Where(eq("wallet_id", job.WalletID)).
		Where(eq("status", models.OutboundStatusBroadcasted)).First(&out).Error
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// FinalizeSweep applies an independently verified transaction. Lock the source
// before the job, matching the reorg handler's lock order. A process crash can
// neither lose the release nor publish a success event without it.
func (r *SweepJobRepo) FinalizeSweep(ctx context.Context, snapshot models.SweepJob, proof models.Transaction) (bool, error) {
	if snapshot.SweepTxHash == "" || proof.Hash != snapshot.SweepTxHash || proof.ChainID != snapshot.ChainID ||
		proof.FinalizedAt == nil || proof.ReorgedAt != nil || proof.ConfirmationsRequired == 0 || proof.Confirmations < proof.ConfirmationsRequired ||
		proof.BlockHash == "" || !positiveRawAmount(proof.BlockNumber) || !positiveRawAmount(proof.Amount) ||
		(proof.Status != models.TransactionStatusConfirmed && proof.Status != models.TransactionStatusFailed) {
		return false, ErrSweepJobStateConflict
	}
	changed := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		lock := clause.Locking{Strength: "UPDATE"}
		var source models.Transaction
		if err := tx.Clauses(lock).First(&source, eq("unique_hash", snapshot.TransactionUniqueHash)).Error; err != nil {
			return err
		}
		var job models.SweepJob
		if err := tx.Clauses(lock).First(&job, eq("id", snapshot.ID)).Error; err != nil {
			return err
		}
		if job.ChainID != proof.ChainID || job.SweepTxHash != proof.Hash || source.Status != models.TransactionStatusConfirmed || source.FinalizedAt == nil || source.ReorgedAt != nil {
			return ErrSweepJobStateConflict
		}
		if err := validateSweepJobTransaction(job, source); err != nil {
			return err
		}
		if job.Status == models.SweepJobStatusSucceeded {
			return nil
		}
		out, err := NewSweepJobRepo(tx.Clauses(lock)).SweepOutbound(ctx, job)
		if err != nil {
			return err
		}
		normalize := func(v string) string { return NormalizeWalletLookupAddress(job.ChainID, v) }
		if !sweepAmountMatches(source, proof.Amount) || out.AmountRaw != proof.Amount || out.Decimals != proof.Decimals || !strings.EqualFold(out.Symbol, proof.Symbol) ||
			!paymentTokenMatches(job.ChainID, out.Token, proof.Token) || !paymentTokenMatches(job.ChainID, job.Token, proof.Token) ||
			normalize(out.ToAddress) != normalize(proof.ToAddress) || normalize(source.ToAddress) != normalize(proof.FromAddress) ||
			proof.FromAddress == "" || proof.ToAddress == "" {
			return ErrSweepJobStateConflict
		}
		outbound := NewOutboundTransactionRepo(tx)
		if proof.Status == models.TransactionStatusFailed {
			if proof.NetworkFee != nil && strings.TrimSpace(ptrString(source.Token)) == "" {
				feeSource := *out
				feeSource.DomainID = source.DomainID
				if err := NewLedgerRepo(tx).PostNetworkFeeWithDB(ctx, tx, feeSource, *proof.NetworkFee); err != nil {
					return err
				}
			}
			failure := errors.New("sweep transaction failed on chain")
			if err := outbound.MarkNeedsOperatorAction(ctx, out.ID, "sweep_execution_failed", failure.Error()); err != nil {
				return err
			}
			if err := NewSweepJobRepo(tx).MarkNeedsOperatorAction(ctx, job.ID, models.SweepOperatorActionReconcileBroadcast, failure); err != nil {
				return err
			}
		} else {
			if err := outbound.MarkFinalized(ctx, out.ID); err != nil {
				return err
			}
			now := time.Now()
			job.Status = models.SweepJobStatusSucceeded
			job.LastError, job.FailureCategory = "", ""
			job.UpdatedAt = now
			if err := tx.Model(&job).Select("Status", "LastError", "FailureCategory", "UpdatedAt").Updates(&job).Error; err != nil {
				return err
			}
			if err := NewLedgerRepo(tx).PostSweepReleaseWithDB(ctx, tx, job, source, proof.Hash); err != nil {
				return err
			}
			// The reserve received the deposit less its fee budget. Token gas is
			// paid from a prefund, which is recorded as its own transfer.
			if strings.TrimSpace(ptrString(source.Token)) == "" {
				gross, _ := new(big.Int).SetString(source.Amount, 10)
				net, _ := new(big.Int).SetString(proof.Amount, 10)
				fee := models.NetworkFee{AmountRaw: gross.Sub(gross, net).String(), Symbol: source.Symbol, Decimals: source.Decimals}
				feeSource := *out
				feeSource.DomainID = source.DomainID
				if err := NewLedgerRepo(tx).PostNetworkFeeWithDB(ctx, tx, feeSource, fee); err != nil {
					return err
				}
			}
			if err := recordSweepLifecycleOccurrenceWithDB(ctx, tx, constants.WebhookEventSweepSucceededV1, job, &source, ""); err != nil {
				return err
			}
		}
		changed = true
		return nil
	})
	return err == nil && changed, err
}
