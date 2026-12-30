package repositories

import (
	"bytes"
	"container/heap"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"core/constants"
	"core/models"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type LedgerRepo struct {
	db *gorm.DB
}

var ErrInsufficientAvailableBalance = errors.New("insufficient available balance")
var ErrLedgerReservationRequired = errors.New("ledger reservation is required before outbound transfer")

func NewLedgerRepo(db *gorm.DB) *LedgerRepo {
	return &LedgerRepo{db: db}
}

func (r *LedgerRepo) DB() *gorm.DB { return r.db }

// Text amounts must be unsigned digits. Reject signs, whitespace and
// exponents even when the underlying number parser would accept them.
func validRawAmount(raw string) bool {
	if raw == "" {
		return false
	}
	for i := range len(raw) {
		if raw[i] < '0' || raw[i] > '9' {
			return false
		}
	}
	return true
}

// Keep the write guard in sync with the read filter. big.Int alone accepts
// a leading plus sign, which would make the resulting hold invisible to sums.
func positiveRawAmount(amountRaw string) bool {
	return validRawAmount(amountRaw) && strings.TrimLeft(amountRaw, "0") != ""
}

func (r *LedgerRepo) exists(ctx context.Context, key string) (bool, error) {
	var count int64
	err := r.db.WithContext(ctx).
		Model(&models.LedgerEntry{}).
		Where(eq("idempotency_key", key)).
		Count(&count).Error
	return count > 0, err
}

func (r *LedgerRepo) CreateDepositPending(ctx context.Context, txModel models.Transaction) error {
	if txModel.MerchantID == nil || txModel.Amount == "" || !positiveRawAmount(txModel.Amount) {
		return nil
	}
	key := "deposit-pending:" + txModel.UniqueHash
	exists, err := r.exists(ctx, key)
	if err != nil || exists {
		return err
	}
	now := time.Now()
	domainID := txModel.DomainID
	walletID := txModel.WalletID
	entries := []models.LedgerEntry{
		{
			ID:                    uuid.New(),
			MerchantID:            *txModel.MerchantID,
			DomainID:              domainID,
			WalletID:              walletID,
			TransactionUniqueHash: txModel.UniqueHash,
			TransactionHash:       txModel.Hash,
			ChainID:               txModel.ChainID,
			Token:                 txModel.Token,
			Symbol:                txModel.Symbol,
			Decimals:              txModel.Decimals,
			EntryType:             models.LedgerEntryTypeDepositPending,
			Account:               models.LedgerAccountMerchantPending,
			Direction:             models.LedgerDirectionCredit,
			Status:                models.LedgerStatusPending,
			AmountRaw:             txModel.Amount,
			IdempotencyKey:        key,
			Reference:             txModel.UniqueHash,
			PostedAt:              &now,
			CreatedAt:             now,
			UpdatedAt:             now,
		},
		{
			ID:                    uuid.New(),
			MerchantID:            *txModel.MerchantID,
			DomainID:              domainID,
			WalletID:              walletID,
			TransactionUniqueHash: txModel.UniqueHash,
			TransactionHash:       txModel.Hash,
			ChainID:               txModel.ChainID,
			Token:                 txModel.Token,
			Symbol:                txModel.Symbol,
			Decimals:              txModel.Decimals,
			EntryType:             models.LedgerEntryTypeDepositPending,
			Account:               models.LedgerAccountPlatformClearing,
			Direction:             models.LedgerDirectionDebit,
			Status:                models.LedgerStatusPending,
			AmountRaw:             txModel.Amount,
			IdempotencyKey:        key,
			Reference:             txModel.UniqueHash,
			PostedAt:              &now,
			CreatedAt:             now,
			UpdatedAt:             now,
		},
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return r.appendLedgerEntries(ctx, tx, entries)
	})
}

func (r *LedgerRepo) PostDepositAvailable(ctx context.Context, session models.PaymentSession, txModel models.Transaction) error {
	if txModel.MerchantID == nil || txModel.Amount == "" || !positiveRawAmount(txModel.Amount) {
		return nil
	}
	key := "deposit-available:" + session.ID.String() + ":" + txModel.UniqueHash
	exists, err := r.exists(ctx, key)
	if err != nil || exists {
		return err
	}
	now := time.Now()
	paymentID := session.ID
	domainID := txModel.DomainID
	walletID := txModel.WalletID
	entries := []models.LedgerEntry{
		{
			ID:                    uuid.New(),
			MerchantID:            *txModel.MerchantID,
			DomainID:              domainID,
			WalletID:              walletID,
			PaymentID:             &paymentID,
			TransactionUniqueHash: txModel.UniqueHash,
			TransactionHash:       txModel.Hash,
			ChainID:               txModel.ChainID,
			Token:                 txModel.Token,
			Symbol:                txModel.Symbol,
			Decimals:              txModel.Decimals,
			EntryType:             models.LedgerEntryTypeDepositAvailable,
			Account:               models.LedgerAccountMerchantAvailable,
			Direction:             models.LedgerDirectionCredit,
			Status:                models.LedgerStatusPosted,
			AmountRaw:             txModel.Amount,
			IdempotencyKey:        key,
			Reference:             session.ID.String(),
			PostedAt:              &now,
			CreatedAt:             now,
			UpdatedAt:             now,
		},
		{
			ID:                    uuid.New(),
			MerchantID:            *txModel.MerchantID,
			DomainID:              domainID,
			WalletID:              walletID,
			PaymentID:             &paymentID,
			TransactionUniqueHash: txModel.UniqueHash,
			TransactionHash:       txModel.Hash,
			ChainID:               txModel.ChainID,
			Token:                 txModel.Token,
			Symbol:                txModel.Symbol,
			Decimals:              txModel.Decimals,
			EntryType:             models.LedgerEntryTypeDepositAvailable,
			Account:               models.LedgerAccountMerchantPending,
			Direction:             models.LedgerDirectionDebit,
			Status:                models.LedgerStatusPosted,
			AmountRaw:             txModel.Amount,
			IdempotencyKey:        key,
			Reference:             session.ID.String(),
			PostedAt:              &now,
			CreatedAt:             now,
			UpdatedAt:             now,
		},
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		entries, err := r.withPaymentFee(ctx, tx, entries)
		if err != nil {
			return err
		}
		return r.appendLedgerEntries(ctx, tx, entries)
	})
}

func (r *LedgerRepo) PostStandaloneDepositAvailable(ctx context.Context, txModel models.Transaction) error {
	if txModel.MerchantID == nil || txModel.Amount == "" || !positiveRawAmount(txModel.Amount) {
		return nil
	}
	return r.db.WithContext(ctx).Transaction(func(dbtx *gorm.DB) error {
		key := "deposit-standalone-available:" + txModel.UniqueHash
		exists, err := r.existsWithDB(ctx, dbtx, key)
		if err != nil || exists {
			return err
		}
		if err := r.lockLedgerAsset(ctx, dbtx, *txModel.MerchantID, txModel.DomainID, txModel.ChainID, txModel.Token); err != nil {
			return err
		}
		now := time.Now()
		domainID := txModel.DomainID
		walletID := txModel.WalletID
		entries := []models.LedgerEntry{
			{
				ID:                    uuid.New(),
				MerchantID:            *txModel.MerchantID,
				DomainID:              domainID,
				WalletID:              walletID,
				TransactionUniqueHash: txModel.UniqueHash,
				TransactionHash:       txModel.Hash,
				ChainID:               txModel.ChainID,
				Token:                 txModel.Token,
				Symbol:                txModel.Symbol,
				Decimals:              txModel.Decimals,
				EntryType:             models.LedgerEntryTypeDepositAvailable,
				Account:               models.LedgerAccountMerchantAvailable,
				Direction:             models.LedgerDirectionCredit,
				Status:                models.LedgerStatusPosted,
				AmountRaw:             txModel.Amount,
				IdempotencyKey:        key,
				Reference:             txModel.UniqueHash,
				PostedAt:              &now,
				CreatedAt:             now,
				UpdatedAt:             now,
			},
			{
				ID:                    uuid.New(),
				MerchantID:            *txModel.MerchantID,
				DomainID:              domainID,
				WalletID:              walletID,
				TransactionUniqueHash: txModel.UniqueHash,
				TransactionHash:       txModel.Hash,
				ChainID:               txModel.ChainID,
				Token:                 txModel.Token,
				Symbol:                txModel.Symbol,
				Decimals:              txModel.Decimals,
				EntryType:             models.LedgerEntryTypeDepositAvailable,
				Account:               models.LedgerAccountMerchantPending,
				Direction:             models.LedgerDirectionDebit,
				Status:                models.LedgerStatusPosted,
				AmountRaw:             txModel.Amount,
				IdempotencyKey:        key,
				Reference:             txModel.UniqueHash,
				PostedAt:              &now,
				CreatedAt:             now,
				UpdatedAt:             now,
			},
		}
		entries, err = r.withPaymentFee(ctx, dbtx, entries)
		if err != nil {
			return err
		}
		return r.appendLedgerEntries(ctx, dbtx, entries)
	})
}

func (r *LedgerRepo) PostManualDeposit(ctx context.Context, txModel models.Transaction) error {
	if txModel.MerchantID == nil || txModel.Amount == "" || !positiveRawAmount(txModel.Amount) {
		return nil
	}
	return r.db.WithContext(ctx).Transaction(func(dbtx *gorm.DB) error {
		domainID := txModel.DomainID
		pendingKey := "manual-deposit-pending:" + txModel.UniqueHash
		availableKey := "manual-deposit-available:" + txModel.UniqueHash
		for _, key := range []string{pendingKey, availableKey} {
			exists, err := r.existsWithDB(ctx, dbtx, key)
			if err != nil || exists {
				return err
			}
		}
		if err := r.lockLedgerAsset(ctx, dbtx, *txModel.MerchantID, domainID, txModel.ChainID, txModel.Token); err != nil {
			return err
		}
		now := time.Now()
		walletID := txModel.WalletID
		entries := []models.LedgerEntry{
			{
				ID:                    uuid.New(),
				MerchantID:            *txModel.MerchantID,
				DomainID:              domainID,
				WalletID:              walletID,
				TransactionUniqueHash: txModel.UniqueHash,
				TransactionHash:       txModel.Hash,
				ChainID:               txModel.ChainID,
				Token:                 txModel.Token,
				Symbol:                txModel.Symbol,
				Decimals:              txModel.Decimals,
				EntryType:             models.LedgerEntryTypeDepositPending,
				Account:               models.LedgerAccountMerchantPending,
				Direction:             models.LedgerDirectionCredit,
				Status:                models.LedgerStatusPosted,
				AmountRaw:             txModel.Amount,
				IdempotencyKey:        pendingKey,
				Reference:             txModel.UniqueHash,
				Description:           "Manual admin test deposit",
				PostedAt:              &now,
				CreatedAt:             now,
				UpdatedAt:             now,
			},
			{
				ID:                    uuid.New(),
				MerchantID:            *txModel.MerchantID,
				DomainID:              domainID,
				WalletID:              walletID,
				TransactionUniqueHash: txModel.UniqueHash,
				TransactionHash:       txModel.Hash,
				ChainID:               txModel.ChainID,
				Token:                 txModel.Token,
				Symbol:                txModel.Symbol,
				Decimals:              txModel.Decimals,
				EntryType:             models.LedgerEntryTypeDepositPending,
				Account:               models.LedgerAccountPlatformClearing,
				Direction:             models.LedgerDirectionDebit,
				Status:                models.LedgerStatusPosted,
				AmountRaw:             txModel.Amount,
				IdempotencyKey:        pendingKey,
				Reference:             txModel.UniqueHash,
				Description:           "Manual admin test deposit",
				PostedAt:              &now,
				CreatedAt:             now,
				UpdatedAt:             now,
			},
			{
				ID:                    uuid.New(),
				MerchantID:            *txModel.MerchantID,
				DomainID:              domainID,
				WalletID:              walletID,
				TransactionUniqueHash: txModel.UniqueHash,
				TransactionHash:       txModel.Hash,
				ChainID:               txModel.ChainID,
				Token:                 txModel.Token,
				Symbol:                txModel.Symbol,
				Decimals:              txModel.Decimals,
				EntryType:             models.LedgerEntryTypeDepositAvailable,
				Account:               models.LedgerAccountMerchantAvailable,
				Direction:             models.LedgerDirectionCredit,
				Status:                models.LedgerStatusPosted,
				AmountRaw:             txModel.Amount,
				IdempotencyKey:        availableKey,
				Reference:             txModel.UniqueHash,
				Description:           "Manual admin test deposit",
				PostedAt:              &now,
				CreatedAt:             now,
				UpdatedAt:             now,
			},
			{
				ID:                    uuid.New(),
				MerchantID:            *txModel.MerchantID,
				DomainID:              domainID,
				WalletID:              walletID,
				TransactionUniqueHash: txModel.UniqueHash,
				TransactionHash:       txModel.Hash,
				ChainID:               txModel.ChainID,
				Token:                 txModel.Token,
				Symbol:                txModel.Symbol,
				Decimals:              txModel.Decimals,
				EntryType:             models.LedgerEntryTypeDepositAvailable,
				Account:               models.LedgerAccountMerchantPending,
				Direction:             models.LedgerDirectionDebit,
				Status:                models.LedgerStatusPosted,
				AmountRaw:             txModel.Amount,
				IdempotencyKey:        availableKey,
				Reference:             txModel.UniqueHash,
				Description:           "Manual admin test deposit",
				PostedAt:              &now,
				CreatedAt:             now,
				UpdatedAt:             now,
			},
		}
		entries, err := r.withPaymentFee(ctx, dbtx, entries)
		if err != nil {
			return err
		}
		return r.appendLedgerEntries(ctx, dbtx, entries)
	})
}

func (r *LedgerRepo) CreateWithdrawalHold(ctx context.Context, request models.WithdrawalRequest) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return r.createWithdrawalHold(ctx, tx, request, true)
	})
}

func (r *LedgerRepo) CreateWithdrawalHoldWithDB(ctx context.Context, tx *gorm.DB, request models.WithdrawalRequest) error {
	return r.createWithdrawalHold(ctx, tx, request, true)
}

// An operator recovery moves funds between custody addresses at no charge.
func (r *LedgerRepo) createRecoverHoldWithDB(ctx context.Context, tx *gorm.DB, request models.WithdrawalRequest) error {
	return r.createWithdrawalHold(ctx, tx, request, false)
}

func (r *LedgerRepo) createWithdrawalHold(ctx context.Context, tx *gorm.DB, request models.WithdrawalRequest, charge bool) error {
	key := withdrawalHoldKey(request.ID)
	exists, err := r.existsWithDB(ctx, tx, key)
	if err != nil || exists {
		return err
	}
	if !positiveRawAmount(request.AmountRaw) {
		return errors.New("withdrawal amount must be positive")
	}
	now := time.Now()
	withdrawalID := request.ID
	walletID := request.WalletID
	chainID, ok := ledgerChainIDFromName(request.Chain)
	if !ok {
		return errors.New("unsupported withdrawal chain")
	}
	symbol := strings.ToUpper(strings.TrimSpace(request.Symbol))
	if symbol == "" {
		symbol = strings.ToUpper(strings.TrimSpace(request.Chain))
	}
	if err := r.lockLedgerAsset(ctx, tx, request.MerchantID, request.DomainID, chainID, request.Token); err != nil {
		return err
	}
	fee := new(big.Int)
	if charge {
		if fee, err = r.platformFee(ctx, tx, models.PlatformFeeWithdrawal, request.AmountRaw); err != nil {
			return err
		}
	}
	if err := r.ensureAvailableBalance(ctx, tx, request.MerchantID, request.DomainID, chainID, request.Token, request.AmountRaw, fee); err != nil {
		return err
	}
	entries := []models.LedgerEntry{
		{
			ID:             uuid.New(),
			MerchantID:     request.MerchantID,
			DomainID:       request.DomainID,
			WalletID:       &walletID,
			WithdrawalID:   &withdrawalID,
			ChainID:        chainID,
			Token:          request.Token,
			Symbol:         symbol,
			Decimals:       request.Decimals,
			EntryType:      models.LedgerEntryTypeWithdrawalHold,
			Account:        models.LedgerAccountMerchantAvailable,
			Direction:      models.LedgerDirectionDebit,
			Status:         models.LedgerStatusPending,
			AmountRaw:      request.AmountRaw,
			IdempotencyKey: key,
			Reference:      request.ID.String(),
			PostedAt:       &now,
			CreatedAt:      now,
			UpdatedAt:      now,
		},
		{
			ID:             uuid.New(),
			MerchantID:     request.MerchantID,
			DomainID:       request.DomainID,
			WalletID:       &walletID,
			WithdrawalID:   &withdrawalID,
			ChainID:        chainID,
			Token:          request.Token,
			Symbol:         symbol,
			Decimals:       request.Decimals,
			EntryType:      models.LedgerEntryTypeWithdrawalHold,
			Account:        models.LedgerAccountWithdrawalTransit,
			Direction:      models.LedgerDirectionCredit,
			Status:         models.LedgerStatusPending,
			AmountRaw:      request.AmountRaw,
			IdempotencyKey: key,
			Reference:      request.ID.String(),
			PostedAt:       &now,
			CreatedAt:      now,
			UpdatedAt:      now,
		},
	}
	entries = append(entries, platformFeeEntries(entries[0], models.PlatformFeeWithdrawal, fee)...)
	return r.appendLedgerEntries(ctx, tx, entries)
}

func (r *LedgerRepo) PostWithdrawalDebit(ctx context.Context, request models.WithdrawalRequest, txHash string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return r.postWithdrawalDebit(ctx, tx, request, txHash)
	})
}

func (r *LedgerRepo) PostWithdrawalDebitWithDB(ctx context.Context, tx *gorm.DB, request models.WithdrawalRequest, txHash string) error {
	return r.postWithdrawalDebit(ctx, tx, request, txHash)
}

func (r *LedgerRepo) postWithdrawalDebit(ctx context.Context, tx *gorm.DB, request models.WithdrawalRequest, txHash string) error {
	key := withdrawalDebitKey(request.ID)
	exists, err := r.existsWithDB(ctx, tx, key)
	if err != nil || exists {
		return err
	}
	if !positiveRawAmount(request.AmountRaw) {
		return errors.New("withdrawal amount must be positive")
	}
	chainID, ok := ledgerChainIDFromName(request.Chain)
	if !ok {
		return errors.New("unsupported withdrawal chain")
	}
	if err := r.lockLedgerAsset(ctx, tx, request.MerchantID, request.DomainID, chainID, request.Token); err != nil {
		return err
	}
	if err := r.RequireWithdrawalHoldForRequestWithDB(ctx, tx, request); err != nil {
		return err
	}
	now := time.Now()
	withdrawalID := request.ID
	walletID := request.WalletID
	symbol := strings.ToUpper(strings.TrimSpace(request.Symbol))
	if symbol == "" {
		symbol = strings.ToUpper(strings.TrimSpace(request.Chain))
	}
	entries := []models.LedgerEntry{
		{
			ID:              uuid.New(),
			MerchantID:      request.MerchantID,
			DomainID:        request.DomainID,
			WalletID:        &walletID,
			WithdrawalID:    &withdrawalID,
			TransactionHash: txHash,
			ChainID:         chainID,
			Token:           request.Token,
			Symbol:          symbol,
			Decimals:        request.Decimals,
			EntryType:       models.LedgerEntryTypeWithdrawalDebit,
			Account:         models.LedgerAccountWithdrawalTransit,
			Direction:       models.LedgerDirectionDebit,
			Status:          models.LedgerStatusPosted,
			AmountRaw:       request.AmountRaw,
			IdempotencyKey:  key,
			Reference:       request.ID.String(),
			PostedAt:        &now,
			CreatedAt:       now,
			UpdatedAt:       now,
		},
		{
			ID:              uuid.New(),
			MerchantID:      request.MerchantID,
			DomainID:        request.DomainID,
			WalletID:        &walletID,
			WithdrawalID:    &withdrawalID,
			TransactionHash: txHash,
			ChainID:         chainID,
			Token:           request.Token,
			Symbol:          symbol,
			Decimals:        request.Decimals,
			EntryType:       models.LedgerEntryTypeWithdrawalDebit,
			Account:         models.LedgerAccountPlatformClearing,
			Direction:       models.LedgerDirectionCredit,
			Status:          models.LedgerStatusPosted,
			AmountRaw:       request.AmountRaw,
			IdempotencyKey:  key,
			Reference:       request.ID.String(),
			PostedAt:        &now,
			CreatedAt:       now,
			UpdatedAt:       now,
		},
	}
	return r.appendLedgerEntries(ctx, tx, entries)
}

func (r *LedgerRepo) VoidWithdrawalHold(ctx context.Context, withdrawalID uuid.UUID) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return r.voidWithdrawalHold(ctx, tx, withdrawalID)
	})
}

func (r *LedgerRepo) VoidWithdrawalHoldWithDB(ctx context.Context, tx *gorm.DB, withdrawalID uuid.UUID) error {
	return r.voidWithdrawalHold(ctx, tx, withdrawalID)
}

func (r *LedgerRepo) voidWithdrawalHold(ctx context.Context, tx *gorm.DB, withdrawalID uuid.UUID) error {
	if err := r.releaseHeldEntries(ctx, tx, ledgerHoldReleaseRequest{
		idColumn:       "withdrawal_id",
		id:             withdrawalID,
		holdType:       models.LedgerEntryTypeWithdrawalHold,
		releaseType:    models.LedgerEntryTypeWithdrawalRelease,
		transitAccount: models.LedgerAccountWithdrawalTransit,
		idempotencyKey: withdrawalReleaseKey(withdrawalID),
		consumedIdempotencyKeys: []string{
			withdrawalDebitKey(withdrawalID),
		},
		description: "Withdrawal hold release for ledger entry",
	}); err != nil {
		return err
	}
	return r.refundPlatformFee(ctx, tx, "withdrawal_id", withdrawalID, withdrawalDebitKey(withdrawalID))
}

func (r *LedgerRepo) RequireWithdrawalHoldWithDB(ctx context.Context, tx *gorm.DB, withdrawalID uuid.UUID) error {
	if tx == nil || withdrawalID == uuid.Nil {
		return ErrLedgerReservationRequired
	}
	var request models.WithdrawalRequest
	if err := tx.WithContext(ctx).First(&request, eq("id", withdrawalID)).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrLedgerReservationRequired
		}
		return err
	}
	return r.RequireWithdrawalHoldForRequestWithDB(ctx, tx, request)
}

func (r *LedgerRepo) RequireWithdrawalHoldForRequestWithDB(ctx context.Context, tx *gorm.DB, request models.WithdrawalRequest) error {
	if request.ID == uuid.Nil || request.MerchantID == uuid.Nil || request.WalletID == uuid.Nil {
		return ErrLedgerReservationRequired
	}
	chainID, ok := ledgerChainIDFromName(request.Chain)
	if !ok {
		return ErrLedgerReservationRequired
	}
	walletID := request.WalletID
	return requireLedgerHold(ctx, tx, ledgerHoldRequirement{
		idColumn:       "withdrawal_id",
		id:             request.ID,
		entryType:      models.LedgerEntryTypeWithdrawalHold,
		releaseType:    models.LedgerEntryTypeWithdrawalRelease,
		terminalTypes:  []string{models.LedgerEntryTypeWithdrawalRelease, models.LedgerEntryTypeWithdrawalDebit},
		transitAccount: models.LedgerAccountWithdrawalTransit,
		strict:         true,
		merchantID:     request.MerchantID,
		domainID:       request.DomainID,
		walletID:       &walletID,
		chainID:        chainID,
		token:          request.Token,
		amountRaw:      request.AmountRaw,
	})
}

func (r *LedgerRepo) RequireRefundHoldWithDB(ctx context.Context, tx *gorm.DB, refundID uuid.UUID) error {
	return requireLedgerHold(ctx, tx, ledgerHoldRequirement{
		idColumn:       "refund_id",
		id:             refundID,
		entryType:      models.LedgerEntryTypeRefundHold,
		releaseType:    models.LedgerEntryTypeRefundRelease,
		terminalTypes:  []string{models.LedgerEntryTypeRefundRelease, models.LedgerEntryTypeRefundDebit},
		transitAccount: models.LedgerAccountRefundTransit,
	})
}

func (r *LedgerRepo) RequireRefundHoldForRefundWithDB(ctx context.Context, tx *gorm.DB, refund models.Refund, session models.PaymentSession) error {
	if refund.ID == uuid.Nil || refund.MerchantID == uuid.Nil || refund.DomainID == uuid.Nil || session.WalletID == uuid.Nil {
		return ErrLedgerReservationRequired
	}
	chainID, _, _, err := ledgerRefundAssetFromSession(session)
	if err != nil {
		return err
	}
	domainID := refund.DomainID
	walletID := refundLedgerWalletID(refund, session)
	return requireLedgerHold(ctx, tx, ledgerHoldRequirement{
		idColumn:       "refund_id",
		id:             refund.ID,
		entryType:      models.LedgerEntryTypeRefundHold,
		releaseType:    models.LedgerEntryTypeRefundRelease,
		terminalTypes:  []string{models.LedgerEntryTypeRefundDebit},
		transitAccount: models.LedgerAccountRefundTransit,
		strict:         true,
		merchantID:     refund.MerchantID,
		domainID:       &domainID,
		walletID:       &walletID,
		chainID:        chainID,
		token:          session.SelectedToken,
		amountRaw:      refund.AmountRaw,
	})
}

func (r *LedgerRepo) RequireSweepHoldWithDB(ctx context.Context, tx *gorm.DB, sweepJobID uuid.UUID) error {
	return requireLedgerHold(ctx, tx, ledgerHoldRequirement{
		idColumn:       "sweep_job_id",
		id:             sweepJobID,
		entryType:      models.LedgerEntryTypeSweepHold,
		releaseType:    models.LedgerEntryTypeSweepRelease,
		terminalTypes:  []string{models.LedgerEntryTypeSweepRelease},
		transitAccount: models.LedgerAccountSweepTransit,
	})
}

func (r *LedgerRepo) RequireSweepHoldForJobTransactionWithDB(ctx context.Context, tx *gorm.DB, job models.SweepJob, txModel models.Transaction) error {
	if err := validateSweepJobTransaction(job, txModel); err != nil {
		return err
	}
	if txModel.MerchantID == nil || txModel.WalletID == nil {
		return ErrLedgerReservationRequired
	}
	if tx == nil {
		return ErrLedgerReservationRequired
	}
	amountRaw, err := r.sweepLedgerAmount(ctx, tx, txModel)
	if err != nil {
		return err
	}
	return requireLedgerHold(ctx, tx, ledgerHoldRequirement{
		idColumn:       "sweep_job_id",
		id:             job.ID,
		entryType:      models.LedgerEntryTypeSweepHold,
		releaseType:    models.LedgerEntryTypeSweepRelease,
		terminalTypes:  []string{models.LedgerEntryTypeSweepRelease},
		transitAccount: models.LedgerAccountSweepTransit,
		strict:         true,
		merchantID:     *txModel.MerchantID,
		domainID:       txModel.DomainID,
		walletID:       txModel.WalletID,
		chainID:        txModel.ChainID,
		token:          txModel.Token,
		amountRaw:      amountRaw,
	})
}

type ledgerHoldRequirement struct {
	idColumn       string
	id             uuid.UUID
	entryType      string
	releaseType    string
	terminalTypes  []string
	transitAccount string
	strict         bool
	merchantID     uuid.UUID
	domainID       *uuid.UUID
	walletID       *uuid.UUID
	chainID        constants.ChainID
	token          *string
	amountRaw      string
}

// References can also carry transaction hashes. Bind the candidate UUIDs
// as text in bounded batches so the reference index remains usable on every
// driver. A consumed hold is never available for a second release.
func unconsumedLedgerHolds(db, candidates *gorm.DB, releaseType string) ([]models.LedgerEntry, error) {
	var holds []models.LedgerEntry
	if err := candidates.Where(eq("status", models.LedgerStatusPending)).Find(&holds).Error; err != nil {
		return nil, err
	}
	holds = validLedgerAmounts(holds)
	consumed := make(map[string]bool)
	for batch := range slices.Chunk(holds, 500) {
		ids := make([]string, len(batch))
		for i := range batch {
			ids[i] = batch[i].ID.String()
		}
		var refs []string
		if err := db.Model(&models.LedgerEntry{}).
			Where(in("reference", ids)).
			Where(in("entry_type", ledgerHoldConsumerTypes(releaseType))).
			Where(ne("status", models.LedgerStatusVoided)).
			Pluck("reference", &refs).Error; err != nil {
			return nil, err
		}
		for _, ref := range refs {
			consumed[ref] = true
		}
	}
	return slices.DeleteFunc(holds, func(row models.LedgerEntry) bool { return consumed[row.ID.String()] }), nil
}

func validLedgerAmounts(entries []models.LedgerEntry) []models.LedgerEntry {
	return slices.DeleteFunc(entries, func(row models.LedgerEntry) bool { return !validRawAmount(row.AmountRaw) })
}

func requireLedgerHold(ctx context.Context, tx *gorm.DB, req ledgerHoldRequirement) error {
	if tx == nil || req.id == uuid.Nil {
		return ErrLedgerReservationRequired
	}
	db := tx.WithContext(ctx)
	terminal := aliasedTable(db.Model(&models.LedgerEntry{}), clause.CurrentTable, "terminal").
		Select("id").
		Where(eq("terminal."+req.idColumn, req.id)).
		Where(in("terminal.entry_type", req.terminalTypes)).
		Where(ne("terminal.status", models.LedgerStatusVoided))
	candidates := db.Model(&models.LedgerEntry{}).
		Where(eq(req.idColumn, req.id)).
		Where(eq("entry_type", req.entryType)).
		Where(in("account", []string{models.LedgerAccountMerchantAvailable, req.transitAccount})).
		Not(existsQuery(terminal))
	rows, err := unconsumedLedgerHolds(db, candidates, req.releaseType)
	if err != nil {
		return err
	}
	if err := validateHoldReleaseRows(rows, req.transitAccount); err != nil {
		return err
	}
	for _, row := range rows {
		if !ledgerHoldEntryMatches(row, req) {
			return ErrLedgerReservationRequired
		}
	}
	return nil
}

func ledgerHoldEntryMatches(row models.LedgerEntry, req ledgerHoldRequirement) bool {
	if !req.strict {
		return true
	}
	if req.merchantID != uuid.Nil && row.MerchantID != req.merchantID {
		return false
	}
	if req.domainID != nil || row.DomainID != nil {
		if !sameUUIDPtr(row.DomainID, req.domainID) {
			return false
		}
	}
	if req.walletID != nil || row.WalletID != nil {
		if !sameUUIDPtr(row.WalletID, req.walletID) {
			return false
		}
	}
	if req.amountRaw != "" && strings.TrimSpace(row.AmountRaw) != strings.TrimSpace(req.amountRaw) {
		return false
	}
	if req.chainID != row.ChainID {
		return false
	}
	if !paymentTokenMatches(row.ChainID, row.Token, req.token) {
		return false
	}
	if row.Account == models.LedgerAccountMerchantAvailable && row.Direction != models.LedgerDirectionDebit {
		return false
	}
	if row.Account == req.transitAccount && row.Direction != models.LedgerDirectionCredit {
		return false
	}
	return true
}

func sameUUIDPtr(left, right *uuid.UUID) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}

func (r *LedgerRepo) existsWithDB(ctx context.Context, tx *gorm.DB, key string) (bool, error) {
	var count int64
	err := tx.WithContext(ctx).
		Model(&models.LedgerEntry{}).
		Where(eq("idempotency_key", key)).
		Count(&count).Error
	return count > 0, err
}

func (r *LedgerRepo) appendLedgerEntries(ctx context.Context, tx *gorm.DB, entries []models.LedgerEntry) error {
	if len(entries) == 0 {
		return nil
	}
	if tx == nil {
		return gorm.ErrInvalidDB
	}
	projectionTableReady := tx.Migrator().HasTable(&models.LedgerBalanceProjection{})
	if err := tx.WithContext(ctx).Create(&entries).Error; err != nil {
		return err
	}
	if !projectionTableReady {
		return nil
	}
	if err := r.refreshLedgerBalanceProjectionsForEntries(ctx, tx, entries); err != nil {
		return err
	}
	return nil
}

type ledgerProjectionRefreshKey struct {
	ScopeType        string
	ScopeKey         string
	MerchantID       uuid.UUID
	DomainID         uuid.UUID
	WalletID         uuid.UUID
	HasMerchantID    bool
	HasDomainID      bool
	HasWalletID      bool
	ChainID          constants.ChainID
	TokenFingerprint string
	Symbol           string
	Decimals         uint8
	Account          string
}

func ledgerProjectionKeys(entry models.LedgerEntry) []ledgerProjectionRefreshKey {
	keys := make([]ledgerProjectionRefreshKey, 0, 4)
	tokenFingerprint := ledgerBalanceProjectionTokenFingerprint(entry.ChainID, entry.Token)
	add := func(scope string, merchantID uuid.UUID, domainID, walletID *uuid.UUID) {
		key := ledgerProjectionRefreshKey{
			ScopeType: scope, ScopeKey: ledgerBalanceProjectionScopeKey(scope, merchantID, domainID, walletID),
			MerchantID: merchantID, HasMerchantID: merchantID != uuid.Nil,
			ChainID: entry.ChainID, TokenFingerprint: tokenFingerprint, Symbol: entry.Symbol,
			Decimals: entry.Decimals, Account: entry.Account,
		}
		if domainID != nil {
			key.DomainID, key.HasDomainID = *domainID, true
		}
		if walletID != nil {
			key.WalletID, key.HasWalletID = *walletID, true
		}
		keys = append(keys, key)
	}
	add(models.LedgerBalanceProjectionScopeMerchant, entry.MerchantID, nil, nil)
	if entry.DomainID != nil {
		add(models.LedgerBalanceProjectionScopeDomain, entry.MerchantID, entry.DomainID, nil)
		if entry.WalletID != nil {
			add(models.LedgerBalanceProjectionScopeWallet, entry.MerchantID, entry.DomainID, entry.WalletID)
		}
	}
	if ledgerProjectionPlatformAccount(entry.Account) {
		add(models.LedgerBalanceProjectionScopePlatform, uuid.Nil, nil, nil)
	}
	return keys
}

// Always acquire projection locks in the same order across concurrent writers.
func sortedLedgerProjectionKeys[T any](set map[ledgerProjectionRefreshKey]T) []ledgerProjectionRefreshKey {
	keys := make([]ledgerProjectionRefreshKey, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if a.ScopeKey != b.ScopeKey {
			return a.ScopeKey < b.ScopeKey
		}
		if a.ChainID != b.ChainID {
			return a.ChainID < b.ChainID
		}
		if a.TokenFingerprint != b.TokenFingerprint {
			return a.TokenFingerprint < b.TokenFingerprint
		}
		if a.Symbol != b.Symbol {
			return a.Symbol < b.Symbol
		}
		if a.Decimals != b.Decimals {
			return a.Decimals < b.Decimals
		}
		return a.Account < b.Account
	})
	return keys
}

func (r *LedgerRepo) refreshLedgerBalanceProjectionsForEntries(ctx context.Context, tx *gorm.DB, entries []models.LedgerEntry) error {
	keys := make(map[ledgerProjectionRefreshKey]struct{})
	for _, entry := range entries {
		if !ledgerEntryAffectsBalanceProjection(entry) {
			continue
		}
		for _, key := range ledgerProjectionKeys(entry) {
			keys[key] = struct{}{}
		}
	}
	var previousLock string
	for _, key := range sortedLedgerProjectionKeys(keys) {
		// Serialize before the sum. Locking just the upsert could overwrite
		// an earlier transaction with a total computed before it committed.
		lockKey := fmt.Sprintf("ledger-projection:%s:%d:%q", key.ScopeKey, key.ChainID, key.TokenFingerprint)
		if lockKey != previousLock {
			if err := lockTransactionKey(ctx, tx, lockKey); err != nil {
				return err
			}
			previousLock = lockKey
		}
		if err := r.refreshLedgerBalanceProjection(ctx, tx, key); err != nil {
			return err
		}
	}
	return nil
}

func ledgerEntryAffectsBalanceProjection(entry models.LedgerEntry) bool {
	if entry.MerchantID == uuid.Nil {
		return false
	}
	if entry.Status != models.LedgerStatusPending && entry.Status != models.LedgerStatusPosted {
		return false
	}
	return validRawAmount(entry.AmountRaw)
}

func ledgerPlatformAccounts() []string {
	return []string{
		models.LedgerAccountMerchantPending, models.LedgerAccountMerchantAvailable,
		models.LedgerAccountWithdrawalTransit, models.LedgerAccountRefundTransit,
		models.LedgerAccountSweepTransit, models.LedgerAccountPlatformFees,
	}
}

func ledgerProjectionPlatformAccount(account string) bool {
	return slices.Contains(ledgerPlatformAccounts(), strings.TrimSpace(account))
}

func activeLedgerEntries(db *gorm.DB) *gorm.DB {
	return db.Model(&models.LedgerEntry{}).
		Where(in("status", []string{models.LedgerStatusPending, models.LedgerStatusPosted}))
}

// A streaming fold over adjacent groups avoids converting text amounts to a
// database number or retaining the entire journal in memory. Nullable columns
// stay distinct from zero IDs and empty tokens. The callback may stop early.
type ledgerGroup struct {
	idempotency     string
	merchant        uuid.UUID
	domain, wallet  uuid.NullUUID
	chain           constants.ChainID
	token           sql.NullString
	symbol, account string
	decimals        uint8
}

func (g ledgerGroup) balanceRow(amount *big.Int) LedgerBalanceRow {
	row := LedgerBalanceRow{
		MerchantID: g.merchant, DomainID: ledgerProjectionUUIDPtr(g.domain.UUID, g.domain.Valid),
		WalletID: ledgerProjectionUUIDPtr(g.wallet.UUID, g.wallet.Valid), ChainID: int64(g.chain),
		Symbol: g.symbol, Decimals: g.decimals, Account: g.account, BalanceRaw: amount.String(),
	}
	if g.token.Valid {
		row.Token = &g.token.String
	}
	return row
}

func walkLedgerTotals(query *gorm.DB, dimensions []string, visit func(ledgerGroup, *big.Int, int64) bool) error {
	var key, current ledgerGroup
	fields := map[string]any{
		"idempotency_key": &key.idempotency, "merchant_id": &key.merchant, "domain_id": &key.domain,
		"wallet_id": &key.wallet, "chain_id": &key.chain, "token": &key.token,
		"symbol": &key.symbol, "account": &key.account, "decimals": &key.decimals,
	}
	var direction, raw string
	targets := make([]any, 0, len(dimensions)+2)
	for _, name := range dimensions {
		if fields[name] == nil {
			return gorm.ErrInvalidData
		}
		targets = append(targets, fields[name])
		query = query.Order(asc(name))
	}
	targets = append(targets, &direction, &raw)
	rows, err := query.Select(append(dimensions, "direction", "amount_raw")).Rows()
	if err != nil {
		return err
	}
	defer rows.Close()
	var total, amount big.Int
	var count int64
	for rows.Next() {
		if err := rows.Scan(targets...); err != nil {
			return err
		}
		if !validRawAmount(raw) {
			continue
		}
		if key != current && count > 0 {
			if !visit(current, &total, count) {
				return rows.Err()
			}
			total.SetInt64(0)
			count = 0
		}
		current = key
		amount.SetString(raw, 10)
		if direction == models.LedgerDirectionCredit {
			total.Add(&total, &amount)
		} else {
			total.Sub(&total, &amount)
		}
		count++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if count > 0 {
		visit(current, &total, count)
	}
	return nil
}

func ledgerTotal(query *gorm.DB) (*big.Int, int64, error) {
	balance := new(big.Int)
	var count int64
	err := walkLedgerTotals(query, nil, func(_ ledgerGroup, amount *big.Int, n int64) bool {
		balance.Set(amount)
		count = n
		return true
	})
	return balance, count, err
}

// Spending checks and incremental projections must compare the exact same
// asset. Only chains with case-insensitive addresses can fold token case.
func ledgerAssetToken(chainID constants.ChainID, token *string) clause.Expression {
	normalized := trimmed("token")
	if token == nil || strings.TrimSpace(*token) == "" {
		return clause.Or(eq("token", nil), comparison{normalized, opEqual, ""})
	}
	if walletAddressCaseInsensitive(chainID) {
		normalized = scalarFunction{scalarLower, []any{normalized}}
	}
	return comparison{normalized, opEqual, NormalizeWalletLookupAddress(chainID, *token)}
}

func (r *LedgerRepo) refreshLedgerBalanceProjection(ctx context.Context, tx *gorm.DB, key ledgerProjectionRefreshKey) error {
	query := activeLedgerEntries(tx.WithContext(ctx)).
		Where(map[string]any{"chain_id": key.ChainID, "symbol": key.Symbol, "decimals": key.Decimals, "account": key.Account}).
		Where(ledgerAssetToken(key.ChainID, ledgerProjectionTokenPtr(key.TokenFingerprint)))
	switch key.ScopeType {
	case models.LedgerBalanceProjectionScopeMerchant:
		query = query.Where(eq("merchant_id", key.MerchantID))
	case models.LedgerBalanceProjectionScopeDomain:
		query = query.Where(map[string]any{"merchant_id": key.MerchantID, "domain_id": key.DomainID})
	case models.LedgerBalanceProjectionScopeWallet:
		query = query.Where(map[string]any{"merchant_id": key.MerchantID, "domain_id": key.DomainID, "wallet_id": key.WalletID})
	case models.LedgerBalanceProjectionScopePlatform:
		if !ledgerProjectionPlatformAccount(key.Account) {
			return nil
		}
	default:
		return nil
	}

	balance, count, err := ledgerTotal(query)
	if err != nil {
		return err
	}
	if count == 0 || (key.ScopeType == models.LedgerBalanceProjectionScopePlatform && balance.Sign() == 0) {
		return tx.WithContext(ctx).
			Where(map[string]any{
				"scope_type": key.ScopeType, "scope_key": key.ScopeKey, "chain_id": key.ChainID,
				"token_fingerprint": key.TokenFingerprint, "symbol": key.Symbol,
				"decimals": key.Decimals, "account": key.Account,
			}).
			Delete(&models.LedgerBalanceProjection{}).Error
	}

	projection := key.projection(balance.String(), count, time.Now())
	return tx.WithContext(ctx).Clauses(ledgerProjectionUpsert()).Create(&projection).Error
}

func (key ledgerProjectionRefreshKey) projection(balance string, count int64, now time.Time) models.LedgerBalanceProjection {
	return models.LedgerBalanceProjection{
		ID:                     uuid.New(),
		ScopeType:              key.ScopeType,
		ScopeKey:               key.ScopeKey,
		MerchantID:             ledgerProjectionUUIDPtr(key.MerchantID, key.HasMerchantID),
		DomainID:               ledgerProjectionUUIDPtr(key.DomainID, key.HasDomainID),
		WalletID:               ledgerProjectionUUIDPtr(key.WalletID, key.HasWalletID),
		ChainID:                key.ChainID,
		Token:                  ledgerProjectionTokenPtr(key.TokenFingerprint),
		TokenFingerprint:       key.TokenFingerprint,
		Symbol:                 key.Symbol,
		Decimals:               key.Decimals,
		Account:                key.Account,
		BalanceRaw:             balance,
		SourceLedgerEntryCount: count,
		ProjectedAt:            now,
		CreatedAt:              now,
		UpdatedAt:              now,
	}
}

func ledgerProjectionUpsert() clause.OnConflict {
	return clause.OnConflict{
		Columns: []clause.Column{
			{Name: "scope_type"},
			{Name: "scope_key"},
			{Name: "chain_id"},
			{Name: "token_fingerprint"},
			{Name: "symbol"},
			{Name: "decimals"},
			{Name: "account"},
		},
		DoUpdates: clause.AssignmentColumns([]string{
			"merchant_id",
			"domain_id",
			"wallet_id",
			"token",
			"balance_raw",
			"source_ledger_entry_count",
			"projected_at",
			"updated_at",
		}),
	}
}

func ledgerProjectionUUIDPtr(id uuid.UUID, ok bool) *uuid.UUID {
	if !ok {
		return nil
	}
	value := id
	return &value
}

func ledgerProjectionTokenPtr(tokenFingerprint string) *string {
	if strings.TrimSpace(tokenFingerprint) == "" || tokenFingerprint == "native" {
		return nil
	}
	value := strings.TrimPrefix(strings.TrimSpace(tokenFingerprint), ledgerExactTokenPrefix)
	return &value
}

func reverseLedgerDirection(direction string) string {
	if direction == models.LedgerDirectionCredit {
		return models.LedgerDirectionDebit
	}
	return models.LedgerDirectionCredit
}

type ledgerHoldReleaseRequest struct {
	idColumn                string
	id                      uuid.UUID
	holdType                string
	releaseType             string
	transitAccount          string
	idempotencyKey          string
	consumedIdempotencyKeys []string
	description             string
}

// A hold is append-only and may be economically consumed either by its normal
// lifecycle release or by a chain reorg reversal. Treat both as terminal
// provenance for the original hold row; otherwise a later recovery flow can
// append a second inverse entry and manufacture available balance.
func ledgerHoldConsumerTypes(releaseType string) []string {
	releaseType = strings.TrimSpace(releaseType)
	if releaseType == "" || releaseType == models.LedgerEntryTypeReorgReversal {
		return []string{models.LedgerEntryTypeReorgReversal}
	}
	return []string{releaseType, models.LedgerEntryTypeReorgReversal}
}

func (r *LedgerRepo) activeHoldRows(ctx context.Context, tx *gorm.DB, req ledgerHoldReleaseRequest) ([]models.LedgerEntry, error) {
	if tx == nil || req.id == uuid.Nil {
		return nil, ErrLedgerReservationRequired
	}
	db := tx.WithContext(ctx)
	candidates := db.Model(&models.LedgerEntry{}).
		Where(eq(req.idColumn, req.id)).
		Where(eq("entry_type", req.holdType)).
		Where(in("account", []string{models.LedgerAccountMerchantAvailable, req.transitAccount})).
		Order(asc("account"))
	return unconsumedLedgerHolds(db, candidates, req.releaseType)
}

func (r *LedgerRepo) releaseHeldEntries(ctx context.Context, tx *gorm.DB, req ledgerHoldReleaseRequest) error {
	if strings.TrimSpace(req.idempotencyKey) == "" {
		return errors.New("ledger release idempotency key is required")
	}
	consumed, err := r.releaseAlreadyConsumed(ctx, tx, req)
	if err != nil || consumed {
		return err
	}
	rows, err := r.activeHoldRows(ctx, tx, req)
	if err != nil || len(rows) == 0 {
		return err
	}
	if err := validateHoldReleaseRows(rows, req.transitAccount); err != nil {
		return err
	}
	if err := r.lockHeldEntryAssets(ctx, tx, rows); err != nil {
		return err
	}
	consumed, err = r.releaseAlreadyConsumed(ctx, tx, req)
	if err != nil || consumed {
		return err
	}
	rows, err = r.activeHoldRows(ctx, tx, req)
	if err != nil || len(rows) == 0 {
		return err
	}
	return r.appendHoldReleaseEntries(ctx, tx, rows, req.transitAccount, req.releaseType, req.idempotencyKey, req.description)
}

func (r *LedgerRepo) releaseAlreadyConsumed(ctx context.Context, tx *gorm.DB, req ledgerHoldReleaseRequest) (bool, error) {
	exists, err := r.existsWithDB(ctx, tx, req.idempotencyKey)
	if err != nil || exists {
		return exists, err
	}
	for _, consumedKey := range req.consumedIdempotencyKeys {
		consumed, err := r.existsWithDB(ctx, tx, consumedKey)
		if err != nil || consumed {
			return consumed, err
		}
	}
	return false, nil
}

func (r *LedgerRepo) appendHoldReleaseEntries(ctx context.Context, tx *gorm.DB, rows []models.LedgerEntry, transitAccount string, releaseType string, key string, description string) error {
	if len(rows) == 0 {
		return nil
	}
	if err := validateHoldReleaseRows(rows, transitAccount); err != nil {
		return err
	}
	if err := r.lockHeldEntryAssets(ctx, tx, rows); err != nil {
		return err
	}
	now := time.Now()
	releases := make([]models.LedgerEntry, 0, len(rows))
	for _, row := range rows {
		releases = append(releases, models.LedgerEntry{
			ID:                    uuid.New(),
			MerchantID:            row.MerchantID,
			DomainID:              row.DomainID,
			WalletID:              row.WalletID,
			PaymentID:             row.PaymentID,
			TransactionUniqueHash: row.TransactionUniqueHash,
			TransactionHash:       row.TransactionHash,
			WithdrawalID:          row.WithdrawalID,
			RefundID:              row.RefundID,
			SweepJobID:            row.SweepJobID,
			ChainID:               row.ChainID,
			Token:                 row.Token,
			Symbol:                row.Symbol,
			Decimals:              row.Decimals,
			EntryType:             releaseType,
			Account:               row.Account,
			Direction:             reverseLedgerDirection(row.Direction),
			Status:                models.LedgerStatusPosted,
			AmountRaw:             row.AmountRaw,
			IdempotencyKey:        key,
			Reference:             row.ID.String(),
			Description:           strings.TrimSpace(description + " " + row.ID.String()),
			PostedAt:              &now,
			CreatedAt:             now,
			UpdatedAt:             now,
		})
	}
	return r.appendLedgerEntries(ctx, tx, releases)
}

func (r *LedgerRepo) lockHeldEntryAssets(ctx context.Context, tx *gorm.DB, rows []models.LedgerEntry) error {
	return r.lockLedgerEntryAssetsStable(ctx, tx, rows)
}

// lockLedgerEntryAssetsStable makes every balance-affecting correction
// participate in the same per-asset serialization boundary as withdrawals,
// refunds, and sweeps. Sorting is important when one transaction happens to
// span more than one asset: all callers then acquire transaction locks in the
// same order instead of introducing a cross-asset deadlock.
func (r *LedgerRepo) lockLedgerEntryAssetsStable(ctx context.Context, tx *gorm.DB, rows []models.LedgerEntry) error {
	if tx == nil {
		return gorm.ErrInvalidDB
	}
	assets := make(map[string]models.LedgerEntry)
	for _, row := range rows {
		lockKey := ledgerAssetLockMapKey(row.MerchantID, row.DomainID, row.ChainID, row.Token)
		if _, ok := assets[lockKey]; !ok {
			assets[lockKey] = row
		}
	}
	keys := make([]string, 0, len(assets))
	for key := range assets {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		row := assets[key]
		if err := r.lockLedgerAsset(ctx, tx, row.MerchantID, row.DomainID, row.ChainID, row.Token); err != nil {
			return err
		}
	}
	return nil
}

func validateHoldReleaseRows(rows []models.LedgerEntry, transitAccount string) error {
	if len(rows) != 2 || strings.TrimSpace(transitAccount) == "" {
		return ErrLedgerReservationRequired
	}
	var available *models.LedgerEntry
	var transit *models.LedgerEntry
	for i := range rows {
		row := &rows[i]
		switch row.Account {
		case models.LedgerAccountMerchantAvailable:
			if row.Direction != models.LedgerDirectionDebit || available != nil {
				return ErrLedgerReservationRequired
			}
			available = row
		case transitAccount:
			if row.Direction != models.LedgerDirectionCredit || transit != nil {
				return ErrLedgerReservationRequired
			}
			transit = row
		default:
			return ErrLedgerReservationRequired
		}
	}
	if available == nil || transit == nil {
		return ErrLedgerReservationRequired
	}
	if available.IdempotencyKey != transit.IdempotencyKey || !ledgerRowsShareReleaseScope(*available, *transit) {
		return ErrLedgerReservationRequired
	}
	return nil
}

func ledgerRowsShareReleaseScope(left models.LedgerEntry, right models.LedgerEntry) bool {
	if left.MerchantID != right.MerchantID || !sameUUIDPtr(left.DomainID, right.DomainID) || !sameUUIDPtr(left.WalletID, right.WalletID) {
		return false
	}
	if left.ChainID != right.ChainID || !paymentTokenMatches(left.ChainID, left.Token, right.Token) {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(left.Symbol), strings.TrimSpace(right.Symbol)) || left.Decimals != right.Decimals {
		return false
	}
	if strings.TrimSpace(left.AmountRaw) != strings.TrimSpace(right.AmountRaw) {
		return false
	}
	amount, ok := new(big.Int).SetString(strings.TrimSpace(left.AmountRaw), 10)
	return ok && amount.Sign() > 0
}

func ledgerAssetLockMapKey(merchantID uuid.UUID, domainID *uuid.UUID, chainID constants.ChainID, token *string) string {
	scope := "merchant"
	if domainID != nil {
		scope = domainID.String()
	}
	tokenValue := "native"
	if token != nil && strings.TrimSpace(*token) != "" {
		tokenValue = strings.ToLower(strings.TrimSpace(*token))
	}
	return fmt.Sprintf("ledger-balance:%s:%s:%d:%s", merchantID.String(), scope, chainID, tokenValue)
}

func (r *LedgerRepo) PostTransactionReversal(ctx context.Context, txModel models.Transaction) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return r.PostTransactionReversalWithDB(ctx, tx, txModel)
	})
}

func (r *LedgerRepo) PostTransactionReversalWithDB(ctx context.Context, tx *gorm.DB, txModel models.Transaction) error {
	if txModel.UniqueHash == "" {
		return nil
	}
	originals, err := transactionReversalOriginals(ctx, tx, txModel.UniqueHash)
	if err != nil {
		return err
	}
	if len(originals) == 0 {
		return fenceSweepJobsForSourceReorgWithDB(ctx, tx, txModel)
	}
	if err := r.lockLedgerEntryAssetsStable(ctx, tx, originals); err != nil {
		return err
	}
	// A hold release can be appended after the optimistic read but before this
	// correction acquires the asset lock. Re-read under the lock so the reversal
	// covers the complete committed journal, including that release, instead of
	// reversing a stale subset and leaving an orphan balance.
	originals, err = transactionReversalOriginals(ctx, tx, txModel.UniqueHash)
	if err != nil {
		return err
	}
	now := time.Now()
	reversals := make([]models.LedgerEntry, 0, len(originals))
	for _, original := range originals {
		key := "reorg-reversal:" + original.ID.String()
		exists, err := r.existsWithDB(ctx, tx, key)
		if err != nil {
			return err
		}
		if exists {
			continue
		}
		reversals = append(reversals, models.LedgerEntry{
			ID:                    uuid.New(),
			MerchantID:            original.MerchantID,
			DomainID:              original.DomainID,
			WalletID:              original.WalletID,
			PaymentID:             original.PaymentID,
			TransactionUniqueHash: original.TransactionUniqueHash,
			TransactionHash:       original.TransactionHash,
			WithdrawalID:          original.WithdrawalID,
			RefundID:              original.RefundID,
			SweepJobID:            original.SweepJobID,
			ChainID:               original.ChainID,
			Token:                 original.Token,
			Symbol:                original.Symbol,
			Decimals:              original.Decimals,
			EntryType:             models.LedgerEntryTypeReorgReversal,
			Account:               original.Account,
			Direction:             reverseLedgerDirection(original.Direction),
			Status:                models.LedgerStatusPosted,
			AmountRaw:             original.AmountRaw,
			IdempotencyKey:        key,
			Reference:             original.ID.String(),
			Description:           "Reorg reversal for ledger entry " + original.ID.String(),
			PostedAt:              &now,
			CreatedAt:             now,
			UpdatedAt:             now,
		})
	}
	if len(reversals) > 0 {
		if err := r.appendLedgerEntries(ctx, tx, reversals); err != nil {
			return err
		}
	}
	return fenceSweepJobsForSourceReorgWithDB(ctx, tx, txModel)
}

func transactionReversalOriginals(ctx context.Context, tx *gorm.DB, transactionUniqueHash string) ([]models.LedgerEntry, error) {
	if tx == nil {
		return nil, gorm.ErrInvalidDB
	}
	var originals []models.LedgerEntry
	err := tx.WithContext(ctx).
		Where(eq("transaction_unique_hash", strings.TrimSpace(transactionUniqueHash))).
		Where(ne("status", models.LedgerStatusVoided)).
		Where(ne("entry_type", models.LedgerEntryTypeReorgReversal)).
		Order(asc("created_at")).Order(asc("id")).
		Find(&originals).Error
	return validLedgerAmounts(originals), err
}

// PostTransactionRestorationWithDB restores the currently reversed ledger
// leaves for a transaction without mutating immutable history. A restoration
// points at one reorg reversal and uses that reversal's ID as its idempotency
// boundary. If the transaction is reorged again, the regular reversal logic
// reverses this adjustment; a later canonical reappearance then restores that
// new reversal. This makes arbitrary reorg/reappearance cycles net to either
// exactly zero or exactly one credit, never two.
func (r *LedgerRepo) PostTransactionRestorationWithDB(ctx context.Context, tx *gorm.DB, txModel models.Transaction) (int, error) {
	if r == nil || tx == nil || strings.TrimSpace(txModel.UniqueHash) == "" {
		return 0, nil
	}
	var reversals []models.LedgerEntry
	if err := tx.WithContext(ctx).
		Clauses(clause.Locking{Strength: "UPDATE"}).
		Where(eq("transaction_unique_hash", txModel.UniqueHash)).
		Where(eq("entry_type", models.LedgerEntryTypeReorgReversal)).
		Where(ne("status", models.LedgerStatusVoided)).
		Order(asc("created_at")).Order(asc("id")).
		Find(&reversals).Error; err != nil {
		return 0, err
	}
	reversals = validLedgerAmounts(reversals)
	if len(reversals) == 0 {
		return 0, nil
	}
	if err := r.lockLedgerEntryAssetsStable(ctx, tx, reversals); err != nil {
		return 0, err
	}

	now := time.Now()
	restorations := make([]models.LedgerEntry, 0, len(reversals))
	for _, reversal := range reversals {
		operationalSweep, err := ledgerEntryHasSweepOperationalLineage(ctx, tx, reversal)
		if err != nil {
			return 0, err
		}
		if operationalSweep {
			// Sweep holds/releases are operational reservations, not independent
			// merchant value. Restoring their reversal would put funds back into
			// sweep_transit while the immutable hold remains terminally consumed by
			// the reorg. Canonical reappearance instead restores the deposit value;
			// a revived sweep creates a fresh consumable hold generation.
			continue
		}
		key := "canonical-reappearance-restoration:" + reversal.ID.String()
		exists, err := r.existsWithDB(ctx, tx, key)
		if err != nil {
			return 0, err
		}
		if exists {
			continue
		}
		restorations = append(restorations, models.LedgerEntry{
			ID:                    uuid.New(),
			MerchantID:            reversal.MerchantID,
			DomainID:              reversal.DomainID,
			WalletID:              reversal.WalletID,
			PaymentID:             reversal.PaymentID,
			TransactionUniqueHash: reversal.TransactionUniqueHash,
			TransactionHash:       reversal.TransactionHash,
			WithdrawalID:          reversal.WithdrawalID,
			RefundID:              reversal.RefundID,
			SweepJobID:            reversal.SweepJobID,
			ChainID:               reversal.ChainID,
			Token:                 reversal.Token,
			Symbol:                reversal.Symbol,
			Decimals:              reversal.Decimals,
			EntryType:             models.LedgerEntryTypeAdjustment,
			Account:               reversal.Account,
			Direction:             reverseLedgerDirection(reversal.Direction),
			Status:                models.LedgerStatusPosted,
			AmountRaw:             reversal.AmountRaw,
			IdempotencyKey:        key,
			Reference:             reversal.ID.String(),
			Description:           "Canonical reappearance restoration for reorg reversal " + reversal.ID.String(),
			PostedAt:              &now,
			CreatedAt:             now,
			UpdatedAt:             now,
		})
	}
	if len(restorations) == 0 {
		return 0, nil
	}
	if err := r.appendLedgerEntries(ctx, tx, restorations); err != nil {
		return 0, err
	}
	return len(restorations), nil
}

func ledgerEntryHasSweepOperationalLineage(ctx context.Context, tx *gorm.DB, entry models.LedgerEntry) (bool, error) {
	if tx == nil {
		return false, gorm.ErrInvalidDB
	}
	current := entry
	seen := make(map[uuid.UUID]struct{})
	for depth := 0; depth < 64; depth++ {
		switch current.EntryType {
		case models.LedgerEntryTypeSweepHold, models.LedgerEntryTypeSweepRelease, models.LedgerEntryTypeSweepDebit:
			return true, nil
		case models.LedgerEntryTypeReorgReversal, models.LedgerEntryTypeAdjustment:
			id, err := uuid.Parse(strings.TrimSpace(current.Reference))
			if err != nil || id == uuid.Nil {
				return false, nil
			}
			if _, duplicate := seen[id]; duplicate {
				return false, errors.New("ledger correction provenance cycle")
			}
			seen[id] = struct{}{}
			var parent models.LedgerEntry
			if err := tx.WithContext(ctx).
				Select("id", "entry_type", "reference").
				First(&parent, eq("id", id)).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return false, nil
				}
				return false, err
			}
			current = parent
		default:
			return false, nil
		}
	}
	return false, errors.New("ledger correction provenance exceeds maximum depth")
}

func (r *LedgerRepo) lockLedgerAsset(ctx context.Context, tx *gorm.DB, merchantID uuid.UUID, domainID *uuid.UUID, chainID constants.ChainID, token *string) error {
	lockKey := ledgerAssetLockMapKey(merchantID, domainID, chainID, token)
	return lockTransactionKey(ctx, tx, lockKey)
}

func (r *LedgerRepo) ensureAvailableBalance(ctx context.Context, tx *gorm.DB, merchantID uuid.UUID, domainID *uuid.UUID, chainID constants.ChainID, token *string, amountRaw string, fees ...*big.Int) error {
	requested, ok := new(big.Int).SetString(amountRaw, 10)
	if !ok || requested.Sign() <= 0 {
		return errors.New("withdrawal amount must be positive")
	}
	for _, fee := range fees {
		requested.Add(requested, fee)
	}

	query := activeLedgerEntries(tx.WithContext(ctx)).
		Where(map[string]any{"merchant_id": merchantID, "chain_id": chainID, "account": models.LedgerAccountMerchantAvailable}).
		Where(ledgerAssetToken(chainID, token))
	if domainID != nil {
		query = query.Where(eq("domain_id", *domainID))
	}
	available, _, err := ledgerTotal(query)
	if err != nil {
		return err
	}
	if available.Cmp(requested) < 0 {
		return fmt.Errorf("%w: available=%s amount=%s", ErrInsufficientAvailableBalance, available.String(), requested.String())
	}
	return nil
}

func withdrawalHoldKey(id uuid.UUID) string {
	return "withdrawal-hold:" + id.String()
}

func withdrawalReleaseKey(id uuid.UUID) string {
	return "withdrawal-release:" + id.String()
}

func withdrawalDebitKey(id uuid.UUID) string {
	return "withdrawal-debit:" + id.String()
}

func refundHoldKey(id uuid.UUID) string {
	return "refund-hold:" + id.String()
}

func refundReleaseKey(id uuid.UUID) string {
	return "refund-release:" + id.String()
}

func refundWalletRealignmentReleaseKey(refundID uuid.UUID, walletID uuid.UUID) string {
	return "refund-release:" + refundID.String() + ":wallet-realign:" + walletID.String()
}

func refundWalletRealignmentHoldKey(refundID uuid.UUID, walletID uuid.UUID) string {
	return "refund-hold:" + refundID.String() + ":wallet-realign:" + walletID.String()
}

func refundDebitKey(id uuid.UUID) string {
	return "refund-debit:" + id.String()
}

func sweepHoldKey(id uuid.UUID) string {
	return "sweep-hold:" + id.String()
}

func sweepHoldGenerationKey(id uuid.UUID, generation int) string {
	if generation <= 1 {
		return sweepHoldKey(id)
	}
	return fmt.Sprintf("%s:generation:%d", sweepHoldKey(id), generation)
}

func sweepHoldGenerationFromKey(id uuid.UUID, key string) (int, bool) {
	base := sweepHoldKey(id)
	if key == base {
		return 1, true
	}
	prefix := base + ":generation:"
	if !strings.HasPrefix(key, prefix) {
		return 0, false
	}
	generation, err := strconv.Atoi(strings.TrimPrefix(key, prefix))
	return generation, err == nil && generation > 1
}

func sweepHoldReleaseKey(id uuid.UUID) string {
	return "sweep-hold-release:" + id.String()
}

func sweepReleaseKey(id uuid.UUID) string {
	return "sweep-release:" + id.String()
}

func ledgerRefundAssetFromSession(session models.PaymentSession) (constants.ChainID, string, uint8, error) {
	if session.SelectedChainID == nil {
		return 0, "", 0, errors.New("refund payment asset chain is missing")
	}
	if !constants.IsSupportedChainID(*session.SelectedChainID) {
		return 0, "", 0, errors.New("refund payment asset chain is unsupported")
	}
	symbol := strings.ToUpper(strings.TrimSpace(session.SelectedSymbol))
	if symbol == "" {
		symbol = strings.ToUpper(constants.ChainName(*session.SelectedChainID))
	}
	return *session.SelectedChainID, symbol, session.SelectedDecimals, nil
}

func refundLedgerWalletID(refund models.Refund, session models.PaymentSession) uuid.UUID {
	if refund.WalletID != nil && *refund.WalletID != uuid.Nil {
		return *refund.WalletID
	}
	return session.WalletID
}

func (r *LedgerRepo) CreateRefundHold(ctx context.Context, refund models.Refund, session models.PaymentSession) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return r.createRefundHold(ctx, tx, refund, session)
	})
}

func (r *LedgerRepo) CreateRefundHoldWithDB(ctx context.Context, tx *gorm.DB, refund models.Refund, session models.PaymentSession) error {
	return r.createRefundHold(ctx, tx, refund, session)
}

func (r *LedgerRepo) createRefundHold(ctx context.Context, tx *gorm.DB, refund models.Refund, session models.PaymentSession) error {
	key := refundHoldKey(refund.ID)
	exists, err := r.existsWithDB(ctx, tx, key)
	if err != nil || exists {
		return err
	}
	if !positiveRawAmount(refund.AmountRaw) {
		return errors.New("refund amount must be positive")
	}
	if refund.PaymentID != session.ID {
		return errors.New("refund payment mismatch")
	}
	if refund.MerchantID != session.MerchantID || refund.DomainID != session.DomainID {
		return errors.New("refund payment merchant/domain mismatch")
	}
	chainID, symbol, decimals, err := ledgerRefundAssetFromSession(session)
	if err != nil {
		return err
	}
	domainID := refund.DomainID
	refundID := refund.ID
	paymentID := session.ID
	walletID := refundLedgerWalletID(refund, session)
	if err := r.lockLedgerAsset(ctx, tx, refund.MerchantID, &domainID, chainID, session.SelectedToken); err != nil {
		return err
	}
	fee, err := r.platformFee(ctx, tx, models.PlatformFeeRefund, refund.AmountRaw)
	if err != nil {
		return err
	}
	if err := r.ensureAvailableBalance(ctx, tx, refund.MerchantID, &domainID, chainID, session.SelectedToken, refund.AmountRaw, fee); err != nil {
		return err
	}
	now := time.Now()
	entries := []models.LedgerEntry{
		{
			ID:             uuid.New(),
			MerchantID:     refund.MerchantID,
			DomainID:       &domainID,
			WalletID:       &walletID,
			PaymentID:      &paymentID,
			RefundID:       &refundID,
			ChainID:        chainID,
			Token:          session.SelectedToken,
			Symbol:         symbol,
			Decimals:       decimals,
			EntryType:      models.LedgerEntryTypeRefundHold,
			Account:        models.LedgerAccountMerchantAvailable,
			Direction:      models.LedgerDirectionDebit,
			Status:         models.LedgerStatusPending,
			AmountRaw:      refund.AmountRaw,
			IdempotencyKey: key,
			Reference:      refund.ID.String(),
			PostedAt:       &now,
			CreatedAt:      now,
			UpdatedAt:      now,
		},
		{
			ID:             uuid.New(),
			MerchantID:     refund.MerchantID,
			DomainID:       &domainID,
			WalletID:       &walletID,
			PaymentID:      &paymentID,
			RefundID:       &refundID,
			ChainID:        chainID,
			Token:          session.SelectedToken,
			Symbol:         symbol,
			Decimals:       decimals,
			EntryType:      models.LedgerEntryTypeRefundHold,
			Account:        models.LedgerAccountRefundTransit,
			Direction:      models.LedgerDirectionCredit,
			Status:         models.LedgerStatusPending,
			AmountRaw:      refund.AmountRaw,
			IdempotencyKey: key,
			Reference:      refund.ID.String(),
			PostedAt:       &now,
			CreatedAt:      now,
			UpdatedAt:      now,
		},
	}
	entries = append(entries, platformFeeEntries(entries[0], models.PlatformFeeRefund, fee)...)
	return r.appendLedgerEntries(ctx, tx, entries)
}

func (r *LedgerRepo) AlignRefundHoldWalletWithDB(ctx context.Context, tx *gorm.DB, refundID uuid.UUID, walletID uuid.UUID) error {
	if refundID == uuid.Nil || walletID == uuid.Nil {
		return ErrLedgerReservationRequired
	}
	req := ledgerHoldReleaseRequest{
		idColumn:       "refund_id",
		id:             refundID,
		holdType:       models.LedgerEntryTypeRefundHold,
		releaseType:    models.LedgerEntryTypeRefundRelease,
		transitAccount: models.LedgerAccountRefundTransit,
	}
	rows, err := r.activeHoldRows(ctx, tx, req)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return ErrLedgerReservationRequired
	}
	if ledgerHoldRowsContainWalletPair(rows, walletID, models.LedgerAccountRefundTransit) {
		return nil
	}
	releaseKey := refundWalletRealignmentReleaseKey(refundID, walletID)
	exists, err := r.existsWithDB(ctx, tx, releaseKey)
	if err != nil || exists {
		return err
	}
	if err := r.appendHoldReleaseEntries(ctx, tx, rows, models.LedgerAccountRefundTransit, models.LedgerEntryTypeRefundRelease, releaseKey, "Refund hold wallet realignment release for ledger entry"); err != nil {
		return err
	}
	holdKey := refundWalletRealignmentHoldKey(refundID, walletID)
	exists, err = r.existsWithDB(ctx, tx, holdKey)
	if err != nil || exists {
		return err
	}
	return r.appendRefundReplacementHoldEntries(ctx, tx, rows, walletID, holdKey)
}

func ledgerHoldRowsContainWalletPair(rows []models.LedgerEntry, walletID uuid.UUID, transitAccount string) bool {
	matches := map[string]bool{}
	for _, row := range rows {
		if row.WalletID == nil || *row.WalletID != walletID {
			continue
		}
		if row.Account == models.LedgerAccountMerchantAvailable || row.Account == transitAccount {
			matches[row.Account] = true
		}
	}
	return matches[models.LedgerAccountMerchantAvailable] && matches[transitAccount]
}

func (r *LedgerRepo) appendRefundReplacementHoldEntries(ctx context.Context, tx *gorm.DB, originals []models.LedgerEntry, walletID uuid.UUID, key string) error {
	if len(originals) == 0 {
		return ErrLedgerReservationRequired
	}
	now := time.Now()
	entries := make([]models.LedgerEntry, 0, len(originals))
	for _, original := range originals {
		next := original
		next.ID = uuid.New()
		next.WalletID = &walletID
		next.EntryType = models.LedgerEntryTypeRefundHold
		next.Status = models.LedgerStatusPending
		next.IdempotencyKey = key
		next.Reference = ""
		if original.RefundID != nil {
			next.Reference = original.RefundID.String()
		}
		next.Description = "Refund hold wallet realignment from ledger entry " + original.ID.String()
		next.PostedAt = &now
		next.VoidedAt = nil
		next.CreatedAt = now
		next.UpdatedAt = now
		entries = append(entries, next)
	}
	return r.appendLedgerEntries(ctx, tx, entries)
}

func (r *LedgerRepo) VoidRefundHold(ctx context.Context, refundID uuid.UUID) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return r.voidRefundHold(ctx, tx, refundID)
	})
}

func (r *LedgerRepo) VoidRefundHoldWithDB(ctx context.Context, tx *gorm.DB, refundID uuid.UUID) error {
	return r.voidRefundHold(ctx, tx, refundID)
}

func (r *LedgerRepo) voidRefundHold(ctx context.Context, tx *gorm.DB, refundID uuid.UUID) error {
	if err := r.releaseHeldEntries(ctx, tx, ledgerHoldReleaseRequest{
		idColumn:       "refund_id",
		id:             refundID,
		holdType:       models.LedgerEntryTypeRefundHold,
		releaseType:    models.LedgerEntryTypeRefundRelease,
		transitAccount: models.LedgerAccountRefundTransit,
		idempotencyKey: refundReleaseKey(refundID),
		consumedIdempotencyKeys: []string{
			refundDebitKey(refundID),
		},
		description: "Refund hold release for ledger entry",
	}); err != nil {
		return err
	}
	return r.refundPlatformFee(ctx, tx, "refund_id", refundID, refundDebitKey(refundID))
}

func (r *LedgerRepo) CreateSweepHold(ctx context.Context, job models.SweepJob, txModel models.Transaction) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return r.createSweepHold(ctx, tx, job, txModel)
	})
}

func (r *LedgerRepo) CreateSweepHoldWithDB(ctx context.Context, tx *gorm.DB, job models.SweepJob, txModel models.Transaction) error {
	return r.createSweepHold(ctx, tx, job, txModel)
}

func (r *LedgerRepo) createSweepHold(ctx context.Context, tx *gorm.DB, job models.SweepJob, txModel models.Transaction) error {
	if job.ID == uuid.Nil || txModel.MerchantID == nil || txModel.WalletID == nil || txModel.UniqueHash == "" {
		return ErrLedgerReservationRequired
	}
	if err := validateSweepJobTransaction(job, txModel); err != nil {
		return err
	}
	if !positiveRawAmount(txModel.Amount) {
		return errors.New("sweep amount must be positive")
	}
	chainID := txModel.ChainID
	symbol := strings.ToUpper(strings.TrimSpace(txModel.Symbol))
	if symbol == "" {
		symbol = strings.ToUpper(constants.ChainName(chainID))
	}
	if err := r.lockLedgerAsset(ctx, tx, *txModel.MerchantID, txModel.DomainID, chainID, txModel.Token); err != nil {
		return err
	}
	key, active, err := r.nextSweepHoldGenerationKey(ctx, tx, job, txModel)
	if err != nil || active {
		return err
	}
	amountRaw, err := r.sweepLedgerAmount(ctx, tx, txModel)
	if err != nil {
		return err
	}
	if err := r.ensureAvailableBalance(ctx, tx, *txModel.MerchantID, txModel.DomainID, chainID, txModel.Token, amountRaw); err != nil {
		return err
	}
	now := time.Now()
	sweepJobID := job.ID
	entries := []models.LedgerEntry{
		{
			ID:                    uuid.New(),
			MerchantID:            *txModel.MerchantID,
			DomainID:              txModel.DomainID,
			WalletID:              txModel.WalletID,
			TransactionUniqueHash: txModel.UniqueHash,
			TransactionHash:       txModel.Hash,
			SweepJobID:            &sweepJobID,
			ChainID:               chainID,
			Token:                 txModel.Token,
			Symbol:                symbol,
			Decimals:              txModel.Decimals,
			EntryType:             models.LedgerEntryTypeSweepHold,
			Account:               models.LedgerAccountMerchantAvailable,
			Direction:             models.LedgerDirectionDebit,
			Status:                models.LedgerStatusPending,
			AmountRaw:             amountRaw,
			IdempotencyKey:        key,
			Reference:             job.ID.String(),
			PostedAt:              &now,
			CreatedAt:             now,
			UpdatedAt:             now,
		},
		{
			ID:                    uuid.New(),
			MerchantID:            *txModel.MerchantID,
			DomainID:              txModel.DomainID,
			WalletID:              txModel.WalletID,
			TransactionUniqueHash: txModel.UniqueHash,
			TransactionHash:       txModel.Hash,
			SweepJobID:            &sweepJobID,
			ChainID:               chainID,
			Token:                 txModel.Token,
			Symbol:                symbol,
			Decimals:              txModel.Decimals,
			EntryType:             models.LedgerEntryTypeSweepHold,
			Account:               models.LedgerAccountSweepTransit,
			Direction:             models.LedgerDirectionCredit,
			Status:                models.LedgerStatusPending,
			AmountRaw:             amountRaw,
			IdempotencyKey:        key,
			Reference:             job.ID.String(),
			PostedAt:              &now,
			CreatedAt:             now,
			UpdatedAt:             now,
		},
	}
	return r.appendLedgerEntries(ctx, tx, entries)
}

func (r *LedgerRepo) nextSweepHoldGenerationKey(ctx context.Context, tx *gorm.DB, job models.SweepJob, txModel models.Transaction) (string, bool, error) {
	if err := r.RequireSweepHoldForJobTransactionWithDB(ctx, tx, job, txModel); err == nil {
		return "", true, nil
	} else if !errors.Is(err, ErrLedgerReservationRequired) {
		return "", false, err
	}

	var rows []models.LedgerEntry
	if err := tx.WithContext(ctx).
		Where(map[string]any{"sweep_job_id": job.ID, "entry_type": models.LedgerEntryTypeSweepHold, "status": models.LedgerStatusPending}).
		Order(asc("created_at")).Order(asc("id")).
		Find(&rows).Error; err != nil {
		return "", false, err
	}
	if len(rows) == 0 {
		return sweepHoldGenerationKey(job.ID, 1), false, nil
	}

	// A normal release/void is a completed operational decision. Never create a
	// fresh reservation behind it; only a chain reorg followed by exact canonical
	// finality is allowed to advance the hold generation.
	var normalReleaseCount int64
	if err := tx.WithContext(ctx).
		Model(&models.LedgerEntry{}).
		Where(map[string]any{"sweep_job_id": job.ID, "entry_type": models.LedgerEntryTypeSweepRelease}).
		Where(ne("status", models.LedgerStatusVoided)).
		Count(&normalReleaseCount).Error; err != nil {
		return "", false, err
	}
	if normalReleaseCount > 0 {
		return "", false, ErrLedgerReservationRequired
	}
	if txModel.Status != models.TransactionStatusConfirmed || txModel.FinalizedAt == nil || txModel.ReorgedAt != nil {
		return "", false, ErrLedgerReservationRequired
	}

	byGeneration := make(map[int][]models.LedgerEntry)
	latestGeneration := 0
	for _, row := range rows {
		generation, ok := sweepHoldGenerationFromKey(job.ID, row.IdempotencyKey)
		if !ok {
			return "", false, ErrLedgerReservationRequired
		}
		byGeneration[generation] = append(byGeneration[generation], row)
		if generation > latestGeneration {
			latestGeneration = generation
		}
	}
	latest := byGeneration[latestGeneration]
	if err := validateHoldReleaseRows(latest, models.LedgerAccountSweepTransit); err != nil {
		return "", false, err
	}
	amountRaw, err := r.sweepLedgerAmount(ctx, tx, txModel)
	if err != nil {
		return "", false, err
	}
	requirement := ledgerHoldRequirement{
		strict: true, merchantID: *txModel.MerchantID, domainID: txModel.DomainID, walletID: txModel.WalletID,
		chainID: txModel.ChainID, token: txModel.Token, amountRaw: amountRaw,
		transitAccount: models.LedgerAccountSweepTransit,
	}
	for _, row := range latest {
		if !ledgerHoldEntryMatches(row, requirement) {
			return "", false, ErrLedgerReservationRequired
		}
		var reorgConsumers int64
		if err := tx.WithContext(ctx).
			Model(&models.LedgerEntry{}).
			Where(map[string]any{"reference": row.ID.String(), "entry_type": models.LedgerEntryTypeReorgReversal}).
			Where(ne("status", models.LedgerStatusVoided)).
			Count(&reorgConsumers).Error; err != nil {
			return "", false, err
		}
		if reorgConsumers != 1 {
			return "", false, ErrLedgerReservationRequired
		}
	}
	return sweepHoldGenerationKey(job.ID, latestGeneration+1), false, nil
}

func (r *LedgerRepo) VoidSweepHold(ctx context.Context, sweepJobID uuid.UUID) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return r.VoidSweepHoldWithDB(ctx, tx, sweepJobID)
	})
}

func (r *LedgerRepo) VoidSweepHoldWithDB(ctx context.Context, tx *gorm.DB, sweepJobID uuid.UUID) error {
	return r.releaseHeldEntries(ctx, tx, ledgerHoldReleaseRequest{
		idColumn:       "sweep_job_id",
		id:             sweepJobID,
		holdType:       models.LedgerEntryTypeSweepHold,
		releaseType:    models.LedgerEntryTypeSweepRelease,
		transitAccount: models.LedgerAccountSweepTransit,
		idempotencyKey: sweepHoldReleaseKey(sweepJobID),
		consumedIdempotencyKeys: []string{
			sweepReleaseKey(sweepJobID),
		},
		description: "Sweep hold release for ledger entry",
	})
}

func (r *LedgerRepo) ReleaseSweepHoldsForWithdrawalWithDB(ctx context.Context, tx *gorm.DB, request models.WithdrawalRequest) error {
	if tx == nil || request.ID == uuid.Nil || request.MerchantID == uuid.Nil || request.WalletID == uuid.Nil {
		return ErrLedgerReservationRequired
	}
	requested, ok := new(big.Int).SetString(strings.TrimSpace(request.AmountRaw), 10)
	if !ok || requested.Sign() <= 0 {
		return errors.New("withdrawal amount must be positive")
	}
	chainID, ok := ledgerChainIDFromName(request.Chain)
	if !ok {
		return errors.New("unsupported withdrawal chain")
	}
	if err := r.lockLedgerAsset(ctx, tx, request.MerchantID, request.DomainID, chainID, request.Token); err != nil {
		return err
	}

	db := tx.WithContext(ctx)
	// Recovery cannot spend a deposit a second time while a sweep is being
	// signed, awaits confirmations or still requires broadcast reconciliation.
	// Read without taking a job lock here: finalization locks the job before
	// the asset, and this transaction already owns the asset lock.
	inFlight := db.Model(&models.SweepJob{}).Select("id").
		Where(eq("sweep_jobs.id", column("ledger_entries.sweep_job_id"))).
		Where(clause.Or(
			eq("status", models.SweepJobStatusProcessing),
			clause.And(
				clause.Or(nonBlank("sweep_tx_hash"), eq("failure_category", models.SweepFailureCategoryBroadcastUncertain)),
				clause.Or(eq("recovery_action", nil), ne("recovery_action", models.SweepRecoveryActionReleaseHold)),
			),
		))
	pending := db.Model(&models.LedgerEntry{}).
		Select("id", "sweep_job_id", "amount_raw").
		Where(ne("sweep_job_id", nil)).
		Where(clause.Not(existsQuery(inFlight))).
		Where(map[string]any{
			"entry_type":  models.LedgerEntryTypeSweepHold,
			"account":     models.LedgerAccountSweepTransit,
			"merchant_id": request.MerchantID,
			"wallet_id":   request.WalletID,
			"chain_id":    chainID,
			"domain_id":   request.DomainID,
		}).
		Where(ledgerAssetToken(chainID, request.Token)).
		Order(asc("created_at")).Order(asc("sweep_job_id"))
	rows, err := unconsumedLedgerHolds(db, pending, models.LedgerEntryTypeSweepRelease)
	if err != nil {
		return err
	}
	// Preserve the first creation time per job and its ID tie-breaker.
	candidates := make([]uuid.UUID, 0, len(rows))
	amounts := make(map[uuid.UUID]*big.Int)
	for _, row := range rows {
		if row.SweepJobID == nil || *row.SweepJobID == uuid.Nil {
			continue
		}
		id := *row.SweepJobID
		if amounts[id] == nil {
			candidates = append(candidates, id)
			amounts[id] = new(big.Int)
		}
		amount, _ := new(big.Int).SetString(row.AmountRaw, 10)
		amounts[id].Add(amounts[id], amount)
	}
	released := big.NewInt(0)
	for _, id := range candidates {
		amount := amounts[id]
		if amount.Sign() <= 0 {
			continue
		}
		if err := r.VoidSweepHoldWithDB(ctx, tx, id); err != nil {
			return err
		}
		// VoidSweepHold is intentionally idempotent and returns nil when another
		// terminal entry already consumed the hold. Count only a release that this
		// recovery boundary can prove exists; a reorg reversal must contribute zero
		// recoverable balance.
		releaseExists, err := r.existsWithDB(ctx, tx, sweepHoldReleaseKey(id))
		if err != nil {
			return err
		}
		if !releaseExists {
			continue
		}
		released.Add(released, amount)
		if released.Cmp(requested) >= 0 {
			return nil
		}
	}
	return fmt.Errorf("%w: recoverable_sweep_locked=%s amount=%s", ErrInsufficientAvailableBalance, released.String(), requested.String())
}

func (r *LedgerRepo) PostSweepRelease(ctx context.Context, job models.SweepJob, txModel models.Transaction, sweepTxHash string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return r.PostSweepReleaseWithDB(ctx, tx, job, txModel, sweepTxHash)
	})
}

func (r *LedgerRepo) PostSweepReleaseWithDB(ctx context.Context, tx *gorm.DB, job models.SweepJob, txModel models.Transaction, sweepTxHash string) error {
	if job.ID == uuid.Nil || txModel.MerchantID == nil || txModel.WalletID == nil {
		return ErrLedgerReservationRequired
	}
	sweepTxHash = strings.TrimSpace(sweepTxHash)
	if sweepTxHash == "" {
		return errors.New("sweep transaction hash is required")
	}
	if err := validateSweepJobTransaction(job, txModel); err != nil {
		return err
	}
	if !positiveRawAmount(txModel.Amount) {
		return errors.New("sweep amount must be positive")
	}
	key := sweepReleaseKey(job.ID)
	exists, err := r.existsWithDB(ctx, tx, key)
	if err != nil || exists {
		return err
	}
	chainID := txModel.ChainID
	if err := r.lockLedgerAsset(ctx, tx, *txModel.MerchantID, txModel.DomainID, chainID, txModel.Token); err != nil {
		return err
	}
	if err := r.RequireSweepHoldForJobTransactionWithDB(ctx, tx, job, txModel); err != nil {
		return err
	}
	amountRaw, err := r.sweepLedgerAmount(ctx, tx, txModel)
	if err != nil {
		return err
	}
	symbol := strings.ToUpper(strings.TrimSpace(txModel.Symbol))
	if symbol == "" {
		symbol = strings.ToUpper(constants.ChainName(chainID))
	}
	now := time.Now()
	sweepJobID := job.ID
	entries := []models.LedgerEntry{
		{
			ID:                    uuid.New(),
			MerchantID:            *txModel.MerchantID,
			DomainID:              txModel.DomainID,
			WalletID:              txModel.WalletID,
			TransactionUniqueHash: txModel.UniqueHash,
			TransactionHash:       sweepTxHash,
			SweepJobID:            &sweepJobID,
			ChainID:               chainID,
			Token:                 txModel.Token,
			Symbol:                symbol,
			Decimals:              txModel.Decimals,
			EntryType:             models.LedgerEntryTypeSweepRelease,
			Account:               models.LedgerAccountMerchantAvailable,
			Direction:             models.LedgerDirectionCredit,
			Status:                models.LedgerStatusPosted,
			AmountRaw:             amountRaw,
			IdempotencyKey:        key,
			Reference:             job.ID.String(),
			PostedAt:              &now,
			CreatedAt:             now,
			UpdatedAt:             now,
		},
		{
			ID:                    uuid.New(),
			MerchantID:            *txModel.MerchantID,
			DomainID:              txModel.DomainID,
			WalletID:              txModel.WalletID,
			TransactionUniqueHash: txModel.UniqueHash,
			TransactionHash:       sweepTxHash,
			SweepJobID:            &sweepJobID,
			ChainID:               chainID,
			Token:                 txModel.Token,
			Symbol:                symbol,
			Decimals:              txModel.Decimals,
			EntryType:             models.LedgerEntryTypeSweepRelease,
			Account:               models.LedgerAccountSweepTransit,
			Direction:             models.LedgerDirectionDebit,
			Status:                models.LedgerStatusPosted,
			AmountRaw:             amountRaw,
			IdempotencyKey:        key,
			Reference:             job.ID.String(),
			PostedAt:              &now,
			CreatedAt:             now,
			UpdatedAt:             now,
		},
	}
	return r.appendLedgerEntries(ctx, tx, entries)
}

func validateSweepJobTransaction(job models.SweepJob, txModel models.Transaction) error {
	if job.TransactionUniqueHash == "" || txModel.UniqueHash == "" || job.TransactionUniqueHash != txModel.UniqueHash {
		return errors.New("sweep job transaction mismatch")
	}
	if txModel.MerchantID == nil || job.MerchantID == uuid.Nil || job.MerchantID != *txModel.MerchantID {
		return errors.New("sweep job merchant mismatch")
	}
	if txModel.WalletID == nil || job.WalletID == uuid.Nil || job.WalletID != *txModel.WalletID {
		return errors.New("sweep job wallet mismatch")
	}
	if job.ChainID != txModel.ChainID {
		return errors.New("sweep job chain mismatch")
	}
	if !paymentTokenMatches(txModel.ChainID, job.Token, txModel.Token) {
		return errors.New("sweep job token mismatch")
	}
	return nil
}

func (r *LedgerRepo) PostRefundDebit(ctx context.Context, refund models.Refund, session models.PaymentSession, txHash string) error {
	return r.PostRefundDebitWithDB(ctx, r.db, refund, session, txHash)
}

func (r *LedgerRepo) PostRefundDebitWithDB(ctx context.Context, tx *gorm.DB, refund models.Refund, session models.PaymentSession, txHash string) error {
	key := refundDebitKey(refund.ID)
	exists, err := r.existsWithDB(ctx, tx, key)
	if err != nil || exists {
		return err
	}
	if !positiveRawAmount(refund.AmountRaw) {
		return errors.New("refund amount must be positive")
	}
	chainID, symbol, decimals, err := ledgerRefundAssetFromSession(session)
	if err != nil {
		return err
	}
	if err := r.lockLedgerAsset(ctx, tx, refund.MerchantID, &refund.DomainID, chainID, session.SelectedToken); err != nil {
		return err
	}
	if err := r.RequireRefundHoldForRefundWithDB(ctx, tx, refund, session); err != nil {
		return err
	}
	now := time.Now()
	refundID := refund.ID
	paymentID := session.ID
	walletID := refundLedgerWalletID(refund, session)
	entries := []models.LedgerEntry{
		{
			ID:              uuid.New(),
			MerchantID:      refund.MerchantID,
			DomainID:        &refund.DomainID,
			WalletID:        &walletID,
			PaymentID:       &paymentID,
			RefundID:        &refundID,
			TransactionHash: txHash,
			ChainID:         chainID,
			Token:           session.SelectedToken,
			Symbol:          symbol,
			Decimals:        decimals,
			EntryType:       models.LedgerEntryTypeRefundDebit,
			Account:         models.LedgerAccountRefundTransit,
			Direction:       models.LedgerDirectionDebit,
			Status:          models.LedgerStatusPosted,
			AmountRaw:       refund.AmountRaw,
			IdempotencyKey:  key,
			Reference:       refund.ID.String(),
			PostedAt:        &now,
			CreatedAt:       now,
			UpdatedAt:       now,
		},
		{
			ID:              uuid.New(),
			MerchantID:      refund.MerchantID,
			DomainID:        &refund.DomainID,
			WalletID:        &walletID,
			PaymentID:       &paymentID,
			RefundID:        &refundID,
			TransactionHash: txHash,
			ChainID:         chainID,
			Token:           session.SelectedToken,
			Symbol:          symbol,
			Decimals:        decimals,
			EntryType:       models.LedgerEntryTypeRefundDebit,
			Account:         models.LedgerAccountPlatformClearing,
			Direction:       models.LedgerDirectionCredit,
			Status:          models.LedgerStatusPosted,
			AmountRaw:       refund.AmountRaw,
			IdempotencyKey:  key,
			Reference:       refund.ID.String(),
			PostedAt:        &now,
			CreatedAt:       now,
			UpdatedAt:       now,
		},
	}
	return r.appendLedgerEntries(ctx, tx, entries)
}

func ledgerChainIDFromName(name string) (constants.ChainID, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "bitcoin", "btc":
		return constants.Bitcoin, true
	case "ethereum", "eth":
		return constants.Ethereum, true
	case "base":
		return constants.Base, true
	case "arbitrum", "arb", "arbitrum-one":
		return constants.Arbitrum, true
	case "bnbchain", "bsc", "binance":
		return constants.Binance, true
	case "unichain":
		return constants.Unichain, true
	case "avalanche", "avax":
		return constants.Avalanche, true
	case "chiliz", "chz":
		return constants.Chiliz, true
	case "chiliz-spicy", "spicy":
		return constants.ChilizSpicy, true
	case "solana", "sol":
		return constants.Solana, true
	case "tron", "trx":
		return constants.TRON, true
	case "tron-testnet", "trx-testnet", "nile", "tron-nile", "trx-nile", "tron-shasta", "shasta":
		return constants.TRONTestnet, true
	default:
		return 0, false
	}
}

type LedgerBalanceRow struct {
	MerchantID uuid.UUID
	DomainID   *uuid.UUID
	WalletID   *uuid.UUID
	ChainID    int64
	Token      *string
	Symbol     string
	Decimals   uint8
	Account    string
	BalanceRaw string
}

type LedgerInvariantIssue struct {
	IdempotencyKey string
	MerchantID     uuid.UUID
	DomainID       *uuid.UUID
	ChainID        int64
	Token          *string
	Symbol         string
	NetRaw         string
}

// Keep only the wallets that could be on the requested page. The root
// represents the lowest balance, breaking ties by the largest wallet ID.
type rankedWallet struct {
	id     uuid.UUID
	amount *big.Int
}

type walletRanking []rankedWallet

func (h walletRanking) Len() int { return len(h) }
func (h walletRanking) Less(i, j int) bool {
	if order := h[i].amount.Cmp(h[j].amount); order != 0 {
		return order < 0
	}
	return bytes.Compare(h[i].id[:], h[j].id[:]) > 0
}
func (h walletRanking) Swap(i, j int)   { h[i], h[j] = h[j], h[i] }
func (h *walletRanking) Push(value any) { *h = append(*h, value.(rankedWallet)) }
func (h *walletRanking) Pop() any {
	last := len(*h) - 1
	item := (*h)[last]
	(*h)[last] = rankedWallet{}
	*h = (*h)[:last]
	return item
}

func (r *LedgerRepo) FindInvariantIssues(ctx context.Context, limit int) ([]LedgerInvariantIssue, error) {
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	var rows []LedgerInvariantIssue
	base := activeLedgerEntries(r.db.WithContext(ctx)).Where(ne("idempotency_key", ""))
	groups := []string{"idempotency_key", "merchant_id", "domain_id", "chain_id", "token", "symbol"}
	err := walkLedgerTotals(base, groups, func(key ledgerGroup, net *big.Int, _ int64) bool {
		if net.Sign() != 0 {
			row := key.balanceRow(net)
			rows = append(rows, LedgerInvariantIssue{
				IdempotencyKey: key.idempotency, MerchantID: row.MerchantID, DomainID: row.DomainID,
				ChainID: row.ChainID, Token: row.Token, Symbol: row.Symbol, NetRaw: row.BalanceRaw,
			})
		}
		return len(rows) < limit
	})
	return rows, err
}

func (r *LedgerRepo) WalletIDsWithPositiveAvailableBalance(ctx context.Context, chainID constants.ChainID, token *string, page, limit int) ([]uuid.UUID, int64, error) {
	if r == nil || r.db == nil {
		return nil, 0, gorm.ErrInvalidDB
	}
	if page < 1 {
		page = 1
	}
	if limit < 1 || limit > 200 {
		limit = 50
	}
	db := r.db.WithContext(ctx)
	active := activeLedgerEntries(db).
		Where(ne("wallet_id", nil)).Where(ne("wallet_id", uuid.Nil)).
		Where(eq("chain_id", chainID)).
		Where(in("account", []string{models.LedgerAccountMerchantAvailable, models.LedgerAccountSweepTransit})).
		Where(ledgerAssetToken(chainID, token))
	var total int64
	var ranking walletRanking
	err := walkLedgerTotals(active, []string{"wallet_id"}, func(key ledgerGroup, amount *big.Int, _ int64) bool {
		if amount.Sign() <= 0 {
			return true
		}
		total++
		// Divide instead of multiplying an untrusted page number by limit.
		if len(ranking)/limit < page {
			heap.Push(&ranking, rankedWallet{id: key.wallet.UUID, amount: new(big.Int).Set(amount)})
		} else if amount.Cmp(ranking[0].amount) > 0 {
			// The stream is ordered by wallet ID, so ties already favor earlier rows.
			ranking[0].id = key.wallet.UUID
			ranking[0].amount.Set(amount)
			heap.Fix(&ranking, 0)
		}
		return true
	})
	if err != nil {
		return nil, 0, err
	}
	if total == 0 || int64(page-1) > (total-1)/int64(limit) {
		return []uuid.UUID{}, total, nil
	}
	ids := make([]uuid.UUID, len(ranking)-(page-1)*limit)
	for i := len(ids) - 1; i >= 0; i-- {
		ids[i] = heap.Pop(&ranking).(rankedWallet).id
	}
	return ids, total, nil
}

func (r *LedgerRepo) WalletBalancesByWalletIDs(ctx context.Context, walletIDs []uuid.UUID) ([]LedgerBalanceRow, error) {
	if r == nil || r.db == nil {
		return nil, gorm.ErrInvalidDB
	}
	seen := make(map[uuid.UUID]struct{}, len(walletIDs))
	ids := make([]uuid.UUID, 0, len(walletIDs))
	for _, id := range walletIDs {
		if id == uuid.Nil {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return []LedgerBalanceRow{}, nil
	}
	if rows, ok, err := r.walletBalanceProjectionsByWalletIDs(ctx, ids); err != nil {
		return nil, err
	} else if ok {
		return rows, nil
	}

	query := activeLedgerEntries(r.db.WithContext(ctx)).Where(in("wallet_id", ids)).Order(asc("wallet_id"))
	return ledgerBalances(query, "merchant_id", "domain_id", "wallet_id")
}

func (r *LedgerRepo) MerchantBalances(ctx context.Context, merchantID uuid.UUID) ([]LedgerBalanceRow, error) {
	return r.scopeBalances(ctx, models.LedgerBalanceProjectionScopeMerchant, merchantID, nil, nil)
}

func (r *LedgerRepo) PlatformBalances(ctx context.Context) ([]LedgerBalanceRow, error) {
	return r.scopeBalances(ctx, models.LedgerBalanceProjectionScopePlatform, uuid.Nil, nil, nil)
}

func (r *LedgerRepo) DomainBalances(ctx context.Context, merchantID, domainID uuid.UUID) ([]LedgerBalanceRow, error) {
	return r.scopeBalances(ctx, models.LedgerBalanceProjectionScopeDomain, merchantID, &domainID, nil)
}

// MerchantDomainBalances keeps each ledger domain separate while refreshing
// the entire withdrawal form. Only missing or outdated projections need the journal.
func (r *LedgerRepo) MerchantDomainBalances(ctx context.Context, merchantID uuid.UUID, domainIDs []uuid.UUID) (map[uuid.UUID][]LedgerBalanceRow, error) {
	if r == nil || r.db == nil {
		return nil, gorm.ErrInvalidDB
	}
	result := make(map[uuid.UUID][]LedgerBalanceRow)
	if len(domainIDs) == 0 {
		return result, nil
	}
	var projections []models.LedgerBalanceProjection
	err := r.db.WithContext(ctx).
		Where(eq("scope_type", models.LedgerBalanceProjectionScopeDomain)).
		Where(eq("merchant_id", merchantID)).Where(in("domain_id", domainIDs)).
		Order(asc("chain_id")).Order(asc("symbol")).Order(asc("account")).
		Find(&projections).Error
	if err != nil && !isMissingLedgerBalanceProjectionTableError(err) {
		return nil, err
	}
	group := func(rows []LedgerBalanceRow) {
		for _, row := range rows {
			if row.DomainID != nil {
				result[*row.DomainID] = append(result[*row.DomainID], row)
			}
		}
	}
	if rows, valid := ledgerProjectionRows(projections); valid {
		group(rows)
	}
	var missing []uuid.UUID
	for _, id := range domainIDs {
		if len(result[id]) == 0 {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		query := activeLedgerEntries(r.db.WithContext(ctx)).Where(eq("merchant_id", merchantID)).Where(in("domain_id", missing))
		rows, err := ledgerBalances(query, "merchant_id", "domain_id")
		if err != nil {
			return nil, err
		}
		group(rows)
	}
	return result, nil
}

func (r *LedgerRepo) WalletBalances(ctx context.Context, merchantID, domainID, walletID uuid.UUID) ([]LedgerBalanceRow, error) {
	return r.scopeBalances(ctx, models.LedgerBalanceProjectionScopeWallet, merchantID, &domainID, &walletID)
}

func (r *LedgerRepo) scopeBalances(ctx context.Context, scopeType string, merchantID uuid.UUID, domainID, walletID *uuid.UUID) ([]LedgerBalanceRow, error) {
	scopeKey := ledgerBalanceProjectionScopeKey(scopeType, merchantID, domainID, walletID)
	rows, err := r.BalanceProjections(ctx, scopeType, scopeKey)
	if err != nil && !isMissingLedgerBalanceProjectionTableError(err) {
		return nil, err
	}
	if len(rows) > 0 {
		return rows, nil
	}
	return r.journalBalances(ctx, scopeType, merchantID, domainID, walletID)
}

func (r *LedgerRepo) journalBalances(ctx context.Context, scopeType string, merchantID uuid.UUID, domainID, walletID *uuid.UUID) ([]LedgerBalanceRow, error) {
	query := activeLedgerEntries(r.db.WithContext(ctx))
	switch scopeType {
	case models.LedgerBalanceProjectionScopePlatform:
		query = query.Where(in("account", ledgerPlatformAccounts()))
		return ledgerBalances(query)
	case models.LedgerBalanceProjectionScopeMerchant:
		return ledgerBalances(query.Where(eq("merchant_id", merchantID)), "merchant_id")
	case models.LedgerBalanceProjectionScopeDomain:
		query = query.Where(map[string]any{"merchant_id": merchantID, "domain_id": domainID})
		return ledgerBalances(query, "merchant_id", "domain_id")
	case models.LedgerBalanceProjectionScopeWallet:
		query = query.Where(map[string]any{"merchant_id": merchantID, "domain_id": domainID, "wallet_id": walletID})
		return ledgerBalances(query, "merchant_id", "domain_id", "wallet_id")
	default:
		return nil, gorm.ErrInvalidData
	}
}

func ledgerBalances(query *gorm.DB, dimensions ...string) ([]LedgerBalanceRow, error) {
	platform := len(dimensions) == 0
	dimensions = append(dimensions, "chain_id", "symbol", "account", "token", "decimals")
	var rows []LedgerBalanceRow
	err := walkLedgerTotals(query, dimensions, func(key ledgerGroup, net *big.Int, _ int64) bool {
		if !platform || net.Sign() != 0 {
			rows = append(rows, key.balanceRow(net))
		}
		return true
	})
	return rows, err
}

func (r *LedgerRepo) RebuildBalanceProjections(ctx context.Context) (int64, error) {
	if r == nil || r.db == nil {
		return 0, gorm.ErrInvalidDB
	}
	var written int64
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		now := time.Now().Truncate(time.Microsecond)
		projections, err := r.ledgerProjectionAggregates(ctx, tx, now)
		if err != nil {
			return err
		}
		if len(projections) > 0 {
			if err := tx.Clauses(ledgerProjectionUpsert()).CreateInBatches(&projections, 500).Error; err != nil {
				return err
			}
		}
		if err := tx.Where(ne("projected_at", now)).Delete(&models.LedgerBalanceProjection{}).Error; err != nil {
			return err
		}
		written = int64(len(projections))
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return 0, err
	}
	return written, nil
}

// Fold one ordered snapshot of the journal. Each wallet-level subtotal
// contributes to the same scope keys as the incremental update path.
func (r *LedgerRepo) ledgerProjectionAggregates(ctx context.Context, tx *gorm.DB, now time.Time) ([]models.LedgerBalanceProjection, error) {
	type subtotal struct {
		balance big.Int
		count   int64
	}
	totals := make(map[ledgerProjectionRefreshKey]*subtotal)
	groups := []string{"merchant_id", "domain_id", "wallet_id", "chain_id", "token", "symbol", "decimals", "account"}
	err := walkLedgerTotals(activeLedgerEntries(tx.WithContext(ctx)), groups, func(group ledgerGroup, net *big.Int, count int64) bool {
		row := group.balanceRow(net)
		entry := models.LedgerEntry{
			MerchantID: row.MerchantID, DomainID: row.DomainID, WalletID: row.WalletID,
			ChainID: constants.ChainID(row.ChainID), Token: row.Token, Symbol: row.Symbol,
			Decimals: row.Decimals, Account: row.Account,
		}
		for _, key := range ledgerProjectionKeys(entry) {
			total := totals[key]
			if total == nil {
				total = new(subtotal)
				totals[key] = total
			}
			total.balance.Add(&total.balance, net)
			total.count += count
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	projections := make([]models.LedgerBalanceProjection, 0, len(totals))
	for _, key := range sortedLedgerProjectionKeys(totals) {
		total := totals[key]
		if key.ScopeType == models.LedgerBalanceProjectionScopePlatform && total.balance.Sign() == 0 {
			continue
		}
		projections = append(projections, key.projection(total.balance.String(), total.count, now))
	}
	return projections, nil
}

func (r *LedgerRepo) BalanceProjections(ctx context.Context, scopeType string, scopeKey string) ([]LedgerBalanceRow, error) {
	if r == nil || r.db == nil {
		return nil, gorm.ErrInvalidDB
	}
	scopeType = strings.TrimSpace(scopeType)
	scopeKey = strings.TrimSpace(scopeKey)
	if scopeType == "" || scopeKey == "" {
		return []LedgerBalanceRow{}, nil
	}
	var projections []models.LedgerBalanceProjection
	if err := r.db.WithContext(ctx).
		Where(map[string]any{"scope_type": scopeType, "scope_key": scopeKey}).
		Order(asc("chain_id")).Order(asc("symbol")).Order(asc("account")).
		Find(&projections).Error; err != nil {
		return nil, err
	}
	rows, valid := ledgerProjectionRows(projections)
	if valid || len(projections) == 0 {
		return rows, nil
	}
	// Old base58 fingerprints may merge multiple assets. Reading a mixture of
	// old and current rows would double count, so reload this whole scope.
	first := projections[0]
	var merchantID uuid.UUID
	if first.MerchantID != nil {
		merchantID = *first.MerchantID
	}
	if ledgerBalanceProjectionScopeKey(scopeType, merchantID, first.DomainID, first.WalletID) != scopeKey {
		return nil, gorm.ErrInvalidData
	}
	return r.journalBalances(ctx, scopeType, merchantID, first.DomainID, first.WalletID)
}

func (r *LedgerRepo) walletBalanceProjectionsByWalletIDs(ctx context.Context, walletIDs []uuid.UUID) ([]LedgerBalanceRow, bool, error) {
	var projections []models.LedgerBalanceProjection
	if err := r.db.WithContext(ctx).
		Where(map[string]any{"scope_type": models.LedgerBalanceProjectionScopeWallet, "wallet_id": walletIDs}).
		Order(asc("wallet_id")).Order(asc("chain_id")).Order(asc("symbol")).Order(asc("account")).
		Find(&projections).Error; err != nil {
		if isMissingLedgerBalanceProjectionTableError(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if len(projections) == 0 {
		return nil, false, nil
	}
	rows, valid := ledgerProjectionRows(projections)
	if !valid {
		return nil, false, nil
	}
	covered := make(map[uuid.UUID]struct{}, len(walletIDs))
	for _, row := range rows {
		if row.WalletID != nil {
			covered[*row.WalletID] = struct{}{}
		}
	}
	return rows, len(covered) == len(walletIDs), nil
}

func ledgerProjectionRows(projections []models.LedgerBalanceProjection) ([]LedgerBalanceRow, bool) {
	rows := make([]LedgerBalanceRow, 0, len(projections))
	for _, projection := range projections {
		if projection.TokenFingerprint != ledgerBalanceProjectionTokenFingerprint(projection.ChainID, projection.Token) {
			return nil, false
		}
		row := LedgerBalanceRow{
			DomainID:   projection.DomainID,
			WalletID:   projection.WalletID,
			ChainID:    int64(projection.ChainID),
			Token:      projection.Token,
			Symbol:     projection.Symbol,
			Decimals:   projection.Decimals,
			Account:    projection.Account,
			BalanceRaw: projection.BalanceRaw,
		}
		if projection.MerchantID != nil {
			row.MerchantID = *projection.MerchantID
		}
		rows = append(rows, row)
	}
	return rows, true
}

func isMissingLedgerBalanceProjectionTableError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "ledger_balance_projections") &&
		(strings.Contains(msg, "does not exist") || strings.Contains(msg, "no such table"))
}

func ledgerBalanceProjectionScopeKey(scopeType string, merchantID uuid.UUID, domainID *uuid.UUID, walletID *uuid.UUID) string {
	switch strings.TrimSpace(scopeType) {
	case models.LedgerBalanceProjectionScopeMerchant:
		return "merchant:" + merchantID.String()
	case models.LedgerBalanceProjectionScopeDomain:
		if domainID == nil {
			return ""
		}
		return "domain:" + merchantID.String() + ":" + domainID.String()
	case models.LedgerBalanceProjectionScopeWallet:
		if domainID == nil || walletID == nil {
			return ""
		}
		return "wallet:" + merchantID.String() + ":" + domainID.String() + ":" + walletID.String()
	case models.LedgerBalanceProjectionScopePlatform:
		return "platform"
	default:
		return ""
	}
}

// Even an all-lowercase base58 token receives the marker. Without it readers
// cannot distinguish an upgraded row from a historical, case-folded balance.
const ledgerExactTokenPrefix = "exact:"

func ledgerBalanceProjectionTokenFingerprint(chainID constants.ChainID, token *string) string {
	if token == nil || strings.TrimSpace(*token) == "" {
		return "native"
	}
	value := NormalizeWalletLookupAddress(chainID, *token)
	if walletAddressCaseInsensitive(chainID) {
		return value
	}
	return ledgerExactTokenPrefix + value
}

func (r *LedgerRepo) OpenInvariantReconciliationJobs(ctx context.Context, reconciliation *ReconciliationRepo, limit int) (int, error) {
	if r == nil || r.db == nil || reconciliation == nil {
		return 0, gorm.ErrInvalidDB
	}
	issues, err := r.FindInvariantIssues(ctx, limit)
	if err != nil {
		return 0, err
	}
	createdCount := 0
	for _, issue := range issues {
		merchantID := issue.MerchantID
		scope := ReconciliationScope{
			ChainID:      constants.ChainID(issue.ChainID),
			Reason:       "ledger_invariant",
			MerchantID:   &merchantID,
			DomainID:     issue.DomainID,
			ScopeKey:     ledgerInvariantScopeKey(issue),
			ResourceType: "ledger_invariant",
			ResourceID:   issue.IdempotencyKey,
			AffectedResourceIDs: []string{
				issue.IdempotencyKey,
			},
			Evidence: map[string]any{
				"idempotency_key": issue.IdempotencyKey,
				"merchant_id":     issue.MerchantID.String(),
				"domain_id":       uuidPtrString(issue.DomainID),
				"chain_id":        issue.ChainID,
				"token":           stringPtrValue(issue.Token),
				"symbol":          issue.Symbol,
				"net_raw":         issue.NetRaw,
			},
		}
		_, created, err := reconciliation.CreateScopedOpenIfMissing(ctx, scope)
		if err != nil {
			return createdCount, err
		}
		if created {
			createdCount++
		}
	}
	return createdCount, nil
}

func ledgerInvariantScopeKey(issue LedgerInvariantIssue) string {
	return fmt.Sprintf(
		"ledger_invariant:%s:%s:%s:%d:%s:%s",
		issue.IdempotencyKey,
		issue.MerchantID.String(),
		uuidPtrString(issue.DomainID),
		issue.ChainID,
		stringPtrValue(issue.Token),
		issue.Symbol,
	)
}

func uuidPtrString(id *uuid.UUID) string {
	if id == nil {
		return ""
	}
	return id.String()
}

func stringPtrValue(value *string) string {
	if value == nil {
		return ""
	}
	return strings.TrimSpace(*value)
}
