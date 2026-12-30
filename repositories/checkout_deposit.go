package repositories

import (
	"context"
	"errors"
	"time"

	"core/models"
	"core/types"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// InsertCheckoutFact runs inside the deposit inbox's transaction, under the
// canonical height lock. The tx-specific verifier already checked inclusion
// and finality. Only this receipt is stored, never the containing block.
func (r *ChainFactRepo) InsertCheckoutFact(ctx context.Context, session models.PaymentSession, fact models.ChainFact) (*models.ChainFact, error) {
	f, err := prepareChainFact(&fact)
	if err != nil {
		return nil, err
	}
	if f.EventID != ChainFactEventID(f.ChainID, f.TxHash, f.LogIndex) || f.Status != models.ChainFactStatusObserved || f.ReorgedAt != nil ||
		f.BlockNumber <= 0 || f.BlockHash == "" || f.TxHash == "" || !f.Finalized || f.ConfirmationsRequired == 0 || f.Confirmations < f.ConfirmationsRequired ||
		f.ObservationStatus != models.ChainFactObservationConfirmed || f.Direction != models.ChainFactDirectionTo || !chainFactPositiveRaw(f.AmountRaw) {
		return nil, invalidChainFact("checkout requires a finalized incoming transaction")
	}
	db := r.db.WithContext(ctx)
	if err := AcquireCanonicalBlockLockWithDB(ctx, db, f.ChainID, f.BlockNumber); err != nil {
		return nil, err
	}
	var known models.Block
	err = db.Where(eq("chain_id", f.ChainID)).Where(eq("number", f.BlockNumber)).Where(eq("canonical", true)).First(&known).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	if err == nil && (known.Status != models.BlockStatusCanonical || !historicalBlockHashesEqual(f.ChainID, known.Hash, f.BlockHash)) {
		return nil, invalidChainFact("checkout receipt conflicts with known block")
	}
	var stored models.PaymentSession
	if err := db.Clauses(clause.Locking{Strength: "UPDATE"}).Where(eq("id", session.ID)).Where(eligibleCheckout()).First(&stored).Error; err != nil {
		return nil, err
	}
	if f.ConfirmationsRequired < stored.ConfirmationsRequired {
		return nil, invalidChainFact("checkout confirmation requirement increased")
	}
	if !checkoutSelectionMatches(stored, session, f) {
		return nil, invalidChainFact("checkout selection changed")
	}
	now := time.Now()
	pastDeadline := !models.IsDonationLinkType(stored.LinkType) && stored.ExpiresAt != nil && !now.Before(*stored.ExpiresAt)
	singleHeld := stored.AwaitingCheckoutConfirmations(now) && paymentSettlementPolicy(stored) != models.PaymentSettlementPolicyAggregate
	if (pastDeadline || singleHeld) && !pendingCheckoutEvent(stored, f.TxHash, f.LogIndex, f.AmountRaw, f.Confirmations, now) {
		return nil, invalidChainFact("receipt not reserved for this checkout")
	}
	res := db.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "event_id"}}, DoNothing: true}).Create(&f)
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 1 {
		return &f, nil
	}
	// A pre-existing observation may only gain confirmations. Never move
	// a receipt, revive an orphan or overwrite a previous wallet binding.
	prior, err := r.FindByEventIDForUpdate(ctx, f.EventID)
	if err != nil {
		return nil, err
	}
	if prior.ID != f.ID || prior.Status != models.ChainFactStatusObserved || prior.Finalized || prior.ReorgedAt != nil ||
		prior.ObservationStatus != f.ObservationStatus || prior.ConfirmationsRequired > f.ConfirmationsRequired ||
		prior.BlockNumber != f.BlockNumber || !historicalBlockHashesEqual(f.ChainID, prior.BlockHash, f.BlockHash) || !chainFactEconomicIdentityEqual(*prior, f) {
		return nil, invalidChainFact("checkout event conflicts with prior observation")
	}
	var pending models.Deposit
	if err := db.Clauses(clause.Locking{Strength: "UPDATE"}).Where(eq("chain_fact_event_id", f.EventID)).First(&pending).Error; err != nil {
		return nil, err
	}
	expected, err := buildDepositFromChainFact(f, &models.Wallet{ID: stored.WalletID, MerchantID: stored.MerchantID, DomainID: stored.DomainID})
	if err != nil {
		return nil, err
	}
	if pending.ChainFactID != prior.ID || pending.ReorgedAt != nil || pending.FinalizedAt != nil ||
		!depositEconomicIdentityEqual(pending, expected) || pending.TransactionUniqueHash != expected.TransactionUniqueHash ||
		(pending.Status != models.DepositStatusPending && pending.Status != models.DepositStatusConfirming) ||
		pending.WalletID == nil || *pending.WalletID != stored.WalletID || pending.DomainID == nil || *pending.DomainID != stored.DomainID ||
		pending.MerchantID == nil || *pending.MerchantID != stored.MerchantID || pending.ConfirmationsRequired > f.ConfirmationsRequired ||
		pending.BlockNumber != f.BlockNumber || !historicalBlockHashesEqual(f.ChainID, pending.BlockHash, f.BlockHash) {
		return nil, invalidChainFact("checkout deposit is not pending for this wallet")
	}
	prior.Confirmations, prior.ConfirmationsRequired, prior.Finalized = f.Confirmations, f.ConfirmationsRequired, true
	if err := db.Model(prior).Select("confirmations", "confirmations_required", "finalized").Updates(prior).Error; err != nil {
		return nil, err
	}
	return prior, nil
}

// CreateCheckoutTransaction only accepts a transaction matching the receipt
// verified under the same lock. A new observation cannot revive or move
// an existing transaction; conflicting history needs explicit reconciliation.
func (r *TransactionRepo) CreateCheckoutTransaction(params types.TransactionParam, receipt models.ChainFact) error {
	if receipt.ID == uuid.Nil || !receipt.Finalized {
		return ErrChainFactInvalid
	}
	candidate, err := BuildChainFact(ChainFactBuildParams{EventType: receipt.SourceEventType, Transaction: params, Confirmations: receipt.Confirmations, ConfirmationsRequired: receipt.ConfirmationsRequired})
	if err != nil {
		return err
	}
	if !chainFactEconomicIdentityEqual(candidate, receipt) || candidate.BlockNumber != receipt.BlockNumber || !historicalBlockHashesEqual(candidate.ChainID, candidate.BlockHash, receipt.BlockHash) {
		return invalidChainFact("checkout transfer differs from verified receipt")
	}
	return r.create(params, &receipt)
}
