package repositories

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"core/models"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Bound the hold if the original transaction disappears after a reorg. This
// deadline never moves on retries and does not extend the payment window.
const checkoutConfirmationGrace = 24 * time.Hour
const maxPendingCheckoutTransfers = 10

func noCheckoutHold(now time.Time) clause.Expression {
	return clause.Or(eq("checkout_pending_until", nil), lte("checkout_pending_until", now))
}

func checkoutSelectionMatches(stored, snapshot models.PaymentSession, f models.ChainFact) bool {
	return stored.ID == snapshot.ID && stored.WalletID == snapshot.WalletID &&
		stored.MerchantID == snapshot.MerchantID && stored.DomainID == snapshot.DomainID &&
		stored.ExpectedAmountRaw == snapshot.ExpectedAmountRaw &&
		stored.SelectedChainID != nil && *stored.SelectedChainID == f.ChainID &&
		NormalizeWalletLookupAddress(f.ChainID, stored.DepositAddress) == f.ObservedAddress &&
		chainAssetIdentityEqual(f.ChainID, stored.SelectedToken, f.Token) &&
		strings.EqualFold(stored.SelectedSymbol, f.Symbol) && stored.SelectedDecimals == f.Decimals &&
		(stored.HasAwaitingPaymentStatus() || stored.Status == models.PaymentStatusPartialPaid)
}

// TrackCheckoutConfirmation remembers a verified, included transfer before the
// deadline. It never writes a block, receipt, balance, payment outcome or job.
func (r *PaymentRepo) TrackCheckoutConfirmation(ctx context.Context, snapshot models.PaymentSession, f models.ChainFact) (*models.PaymentSession, error) {
	if f.Confirmations == 0 || f.Confirmations >= f.ConfirmationsRequired || f.Finalized || f.TxHash == "" ||
		f.BlockNumber <= 0 || f.BlockHash == "" || f.Status != models.ChainFactStatusObserved || f.ReorgedAt != nil ||
		f.Direction != models.ChainFactDirectionTo || f.ObservationStatus != models.ChainFactObservationConfirmed ||
		!chainFactPositiveRaw(f.AmountRaw) || f.EventID != ChainFactEventID(f.ChainID, f.TxHash, f.LogIndex) {
		return nil, invalidChainFact("invalid checkout confirmation candidate")
	}
	var changed *models.PaymentSession
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var stored models.PaymentSession
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where(eq("id", snapshot.ID)).
			Where(openCheckout(time.Now())).First(&stored).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			return err
		}
		now := time.Now()
		if !checkoutSelectionMatches(stored, snapshot, f) || stored.ConfirmationsRequired > f.ConfirmationsRequired {
			return nil
		}
		end := now
		if stored.ExpiresAt != nil && !models.IsDonationLinkType(stored.LinkType) {
			end = *stored.ExpiresAt
			if !now.Before(end) {
				return nil
			}
		}
		if stored.AwaitingCheckoutConfirmations(now) {
			if len(stored.CheckoutPendingTransfers) >= maxPendingCheckoutTransfers || paymentSettlementPolicy(stored) != models.PaymentSettlementPolicyAggregate {
				return nil
			}
			for _, item := range stored.CheckoutPendingTransfers {
				if ChainFactEventID(f.ChainID, item.TxHash, item.LogIndex) == f.EventID {
					return nil
				}
			}
		} else {
			stored.CheckoutPendingTransfers = nil
			until := end.Add(checkoutConfirmationGrace)
			stored.CheckoutPendingUntil = &until
		}
		// An old observation must never put an already settled payment back on hold.
		var consumed int64
		if err := tx.Model(&models.ChainFact{}).Where(eq("event_id", f.EventID)).
			Where(clause.Or(eq("finalized", true), ne("status", models.ChainFactStatusObserved))).Count(&consumed).Error; err != nil || consumed != 0 {
			return err
		}
		stored.CheckoutPendingTransfers = append(stored.CheckoutPendingTransfers, models.CheckoutPendingTransfer{
			TxHash: f.TxHash, LogIndex: f.LogIndex, AmountRaw: f.AmountRaw, ConfirmationsRequired: f.ConfirmationsRequired,
		})
		stored.UpdatedAt = now
		if err := tx.Model(&stored).Select("CheckoutPendingTransfers", "CheckoutPendingUntil", "UpdatedAt").Updates(&stored).Error; err != nil {
			return err
		}
		changed = &stored
		return nil
	})
	if err != nil {
		return nil, err
	}
	return changed, nil
}

func pendingCheckoutEvent(s models.PaymentSession, hash, index, amount string, confirmations uint, now time.Time) bool {
	if !s.AwaitingCheckoutConfirmations(now) || s.SelectedChainID == nil {
		return false
	}
	for _, item := range s.CheckoutPendingTransfers {
		if chainFactTransactionHashesEqual(*s.SelectedChainID, item.TxHash, hash) &&
			normalizeChainFactLogIndex(item.LogIndex) == normalizeChainFactLogIndex(index) &&
			item.AmountRaw == amount && confirmations >= max(item.ConfirmationsRequired, s.ConfirmationsRequired) {
			return true
		}
	}
	return false
}

func paymentTransferTooLate(s models.PaymentSession, tx models.Transaction, now time.Time) bool {
	if models.IsDonationLinkType(s.LinkType) {
		return false
	}
	if s.Status == models.PaymentStatusExpired {
		return true
	}
	return s.ExpiresAt != nil && now.After(*s.ExpiresAt) &&
		!pendingCheckoutEvent(s, tx.Hash, ptrString(tx.LogIndex), tx.Amount, tx.Confirmations, now)
}

// Only an aggregate payment can have multiple outstanding transfers. Remove
// the completed item inside the settlement transaction, before publishing.
func consumeCheckoutConfirmation(s *models.PaymentSession, tx models.Transaction) {
	if s.CheckoutPendingUntil == nil {
		return
	}
	if s.Status == models.PaymentStatusPartialPaid && s.PaymentOutcome == models.PaymentOutcomePartialAggregating {
		s.CheckoutPendingTransfers = slices.DeleteFunc(s.CheckoutPendingTransfers, func(item models.CheckoutPendingTransfer) bool {
			return chainFactTransactionHashesEqual(tx.ChainID, item.TxHash, tx.Hash) &&
				normalizeChainFactLogIndex(item.LogIndex) == normalizeChainFactLogIndex(ptrString(tx.LogIndex))
		})
		if len(s.CheckoutPendingTransfers) > 0 {
			return
		}
	}
	s.CheckoutPendingTransfers = nil
	s.CheckoutPendingUntil = nil
}
