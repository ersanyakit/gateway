package deposits

import (
	"context"
	"errors"

	"core/models"
	"core/repositories"

	"gorm.io/gorm"
)

// ProcessCheckoutDeposit consumes a single transaction after independent RPC
// verification. Discovery results and balance changes alone never reach here.
// The inbox, receipt, payment and ledger commit together. No block archive,
// scanner cursor or pending job is needed to advance confirmations.
func (s *Service) ProcessCheckoutDeposit(ctx context.Context, p models.PaymentSession, f models.ChainFact) (ProcessSummary, error) {
	if s == nil || s.deps.MoneyEventInboxRepo == nil || s.deps.PaymentRepo == nil || s.deps.LedgerRepo == nil || s.deps.ChainFactRepo == nil {
		return ProcessSummary{}, errors.New("checkout settlement dependencies unavailable")
	}
	required := max(f.ConfirmationsRequired, p.ConfirmationsRequired)
	if s.confirmationRequirement != nil {
		required = max(required, s.confirmationRequirement(f.ChainID))
	}
	consumer := "deposit_fact_processor"
	// Older scanners consumed the first observation before finality. Reuse
	// its ID and claim finality separately, without reopening a consumed inbox.
	existing, err := s.deps.ChainFactRepo.FindByEventID(ctx, f.EventID)
	if err == nil {
		if existing.Finalized || existing.Status != models.ChainFactStatusObserved || chainFactFailed(*existing) || chainFactCorrected(*existing) {
			return ProcessSummary{}, nil
		}
		required = max(required, existing.ConfirmationsRequired)
		if f.Confirmations < required {
			return ProcessSummary{}, nil
		}
		f.ID = existing.ID
		consumer = "checkout_pending_finality"
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return ProcessSummary{}, err
	}
	if required == 0 || f.Confirmations < required || !f.Finalized || chainFactFailed(f) || chainFactCorrected(f) {
		return ProcessSummary{}, ErrFinalizedChainFactNotCanonical
	}
	f.ConfirmationsRequired = required
	var summary ProcessSummary
	_, processed, err := s.deps.MoneyEventInboxRepo.ProcessWithDB(ctx, repositories.MoneyEventInboxConsumeParams{
		EventID: f.EventID, ConsumerName: consumer, IdempotencyScope: consumer + ":" + f.EventID,
		EventType: f.SourceEventType, ResourceType: "chain_fact", ResourceID: f.ID.String(),
		TransactionLockKeys: []string{repositories.CanonicalBlockLockKey(f.ChainID, f.BlockNumber)},
		Evidence:            map[string]any{"chain_id": f.ChainID, "tx_hash": f.TxHash, "log_index": f.LogIndex, "observed_address": f.ObservedAddress},
	}, func(tx *gorm.DB) error {
		bound := s.withDB(tx)
		verified, err := bound.deps.ChainFactRepo.InsertCheckoutFact(ctx, p, f)
		if err != nil {
			return err
		}
		bound.checkout = &p
		summary, err = bound.ProcessFact(ctx, *verified)
		if err != nil {
			return err
		}
		if summary.changedPayment == nil || summary.changedPayment.ID != p.ID {
			return errors.New("checkout deposit was not applied")
		}
		return nil
	})
	if err != nil || !processed {
		return ProcessSummary{}, err
	}
	return s.afterCommit(summary, nil)
}
