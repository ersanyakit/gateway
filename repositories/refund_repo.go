package repositories

import (
	"context"
	"errors"
	"math/big"
	"strings"
	"time"

	"core/constants"
	"core/models"
	webhooksvc "core/services/webhook"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type RefundRepo struct {
	db       *gorm.DB
	finality transferFinalityPage
}

func NewRefundRepo(db *gorm.DB) *RefundRepo {
	return &RefundRepo{db: db}
}

func (r *RefundRepo) CountByStatus(ctx context.Context, statuses ...string) (map[string]int64, error) {
	counts := make(map[string]int64, len(statuses))
	for _, status := range statuses {
		counts[status] = 0
	}
	if r == nil || r.db == nil {
		return counts, gorm.ErrInvalidDB
	}
	if len(statuses) == 0 {
		return counts, nil
	}
	type row struct {
		Status string
		Count  int64
	}
	var rows []row
	if err := r.db.WithContext(ctx).
		Model(&models.Refund{}).
		Clauses(project(field("status"), rowCount("count"))).
		Where(in("status", statuses)).
		Group("status").
		Find(&rows).Error; err != nil {
		return counts, err
	}
	for _, row := range rows {
		counts[row.Status] = row.Count
	}
	return counts, nil
}

var (
	ErrRefundPaymentInvalid = errors.New("refund requires the original paid payment, merchant, domain and asset")
	ErrRefundAmountInvalid  = errors.New("refund amount_raw must be a positive integer")
	ErrRefundLimitExceeded  = errors.New("refund amount exceeds refundable payment amount")
	ErrRefundDestination    = errors.New("refund requires a single verified original sender. Mixed or unverified deposits need manual review")
)

// MatchedAmountRaw is the settled total, including all applied installments.
// Older fixed-price checkouts may only have their original exact amount.
func RefundLimitRaw(session models.PaymentSession) (*big.Int, error) {
	raw := strings.TrimSpace(session.MatchedAmountRaw)
	if raw == "" && !models.IsDonationLinkType(session.LinkType) && paymentSettlementPolicy(session) == models.PaymentSettlementPolicySingle {
		raw = strings.TrimSpace(session.ExpectedAmountRaw)
	}
	if !positiveRawAmount(raw) {
		return nil, ErrRefundPaymentInvalid
	}
	limit, _ := new(big.Int).SetString(raw, 10)
	return limit, nil
}

func (r *RefundRepo) Create(ctx context.Context, refund *models.Refund) error {
	return r.create(ctx, refund, nil)
}

func (r *RefundRepo) CreateWithHold(ctx context.Context, refund *models.Refund, session models.PaymentSession, ledger *LedgerRepo, guards ...OutboundPolicyGuard[models.Refund]) error {
	if ledger == nil {
		return ErrLedgerReservationRequired
	}
	return r.create(ctx, refund, &session, guards...)
}

func (r *RefundRepo) create(ctx context.Context, refund *models.Refund, session *models.PaymentSession, guards ...OutboundPolicyGuard[models.Refund]) error {
	if refund == nil {
		return gorm.ErrInvalidData
	}
	if refund.ID == uuid.Nil {
		refund.ID = uuid.New()
	}
	if refund.Status == "" {
		refund.Status = models.RefundStatusPending
	}
	if refund.Status != models.RefundStatusPending {
		return gorm.ErrInvalidData
	}
	if session != nil {
		applyRefundSessionMetadata(refund, *session)
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := runOutboundPolicyGuards(ctx, tx, refund.MerchantID, refund.Chain, refund.Token, *refund, guards); err != nil {
			return err
		}
		current, err := lockRefundPayment(ctx, tx, refund, session, false, "")
		if err != nil {
			return err
		}
		if err := tx.Create(refund).Error; err != nil {
			return err
		}
		if session != nil {
			if err := NewLedgerRepo(tx).CreateRefundHoldWithDB(ctx, tx, *refund, current); err != nil {
				return err
			}
		}
		return recordRefundLifecycleWithDB(ctx, tx, constants.WebhookEventRefundRequestedV1, *refund)
	})
}

// Serialize the authoritative limit check with creation. A domain may hold
// funds from many payments, so checking its available balance alone is unsafe.
func lockRefundPayment(ctx context.Context, tx *gorm.DB, refund *models.Refund, expected *models.PaymentSession, recorded bool, destination string) (models.PaymentSession, error) {
	var current models.PaymentSession
	if refund.PaymentID == uuid.Nil || refund.MerchantID == uuid.Nil || refund.DomainID == uuid.Nil {
		return current, ErrRefundPaymentInvalid
	}
	if !positiveRawAmount(refund.AmountRaw) {
		return current, ErrRefundAmountInvalid
	}
	err := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).
		Where(map[string]any{"id": refund.PaymentID, "merchant_id": refund.MerchantID, "domain_id": refund.DomainID}).
		Take(&current).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return current, ErrRefundPaymentInvalid
	}
	if err != nil {
		return current, err
	}
	if current.Status != models.PaymentStatusPaid || current.SelectedChainID == nil || !constants.IsSupportedChainID(*current.SelectedChainID) {
		return current, ErrRefundPaymentInvalid
	}
	chain := *current.SelectedChainID
	if expected != nil && (expected.ID != current.ID || expected.MerchantID != current.MerchantID ||
		expected.DomainID != current.DomainID || expected.WalletID != current.WalletID ||
		stringPtrValue(expected.TxUniqueHash) != stringPtrValue(current.TxUniqueHash) ||
		expected.SelectedChainID == nil || *expected.SelectedChainID != chain ||
		!paymentTokenMatches(chain, expected.SelectedToken, current.SelectedToken) ||
		!strings.EqualFold(strings.TrimSpace(expected.SelectedSymbol), strings.TrimSpace(current.SelectedSymbol)) ||
		expected.SelectedDecimals != current.SelectedDecimals) {
		return current, ErrRefundPaymentInvalid
	}
	applyRefundSessionMetadata(refund, current)
	_, symbol, decimals, err := ledgerRefundAssetFromSession(current)
	if err != nil || !strings.EqualFold(strings.TrimSpace(refund.Chain), constants.ChainName(chain)) ||
		!paymentTokenMatches(chain, refund.Token, current.SelectedToken) ||
		!strings.EqualFold(strings.TrimSpace(refund.Symbol), symbol) || refund.Decimals != decimals {
		return current, ErrRefundPaymentInvalid
	}
	if refund.WalletID != nil && *refund.WalletID != current.WalletID {
		var source models.Wallet
		err := tx.Select("id").Where(eq("merchant_id", current.MerchantID)).Take(&source, eq("id", *refund.WalletID)).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return current, ErrRefundPaymentInvalid
		}
		if err != nil {
			return current, err
		}
	}
	limit, err := RefundLimitRaw(current)
	if err != nil {
		return current, err
	}
	total, err := NewRefundRepo(tx).ActiveTotalRawByPayment(ctx, current.ID)
	if err != nil {
		return current, err
	}
	if !recorded {
		amount, _ := new(big.Int).SetString(refund.AmountRaw, 10)
		total.Add(total, amount)
	}
	if total.Cmp(limit) > 0 {
		return current, ErrRefundLimitExceeded
	}
	if err := verifyRefundSender(tx, current, limit, destination); err != nil {
		return current, err
	}
	return current, nil
}

// The checkout's terminal transaction identifies only its final installment.
// Never send the whole refund to that address if other payers contributed.
func verifyRefundSender(tx *gorm.DB, session models.PaymentSession, limit *big.Int, destination string) error {
	query := tx.Model(&models.Transaction{})
	if paymentSettlementPolicy(session) == models.PaymentSettlementPolicyAggregate {
		query = query.Clauses(joinOn("payment_deposit_allocations", "payment_deposit_allocations.transaction_unique_hash", "transactions.unique_hash")).
			Where(eq("payment_deposit_allocations.payment_session_id", session.ID)).
			Where(eq("payment_deposit_allocations.status", models.PaymentDepositAllocationStatusApplied)).
			Where(eq("payment_deposit_allocations.reorged_at", nil))
	} else if hash := stringPtrValue(session.TxUniqueHash); hash != "" {
		query = query.Where(eq("unique_hash", hash))
	} else {
		// Older single-payment records may have no transaction link. The
		// admin approval flow separately requires that link before broadcast.
		return nil
	}
	var deposits []models.Transaction
	if err := query.Find(&deposits).Error; err != nil {
		return err
	}
	chain := *session.SelectedChainID
	sender := NormalizeWalletLookupAddress(chain, destination)
	total := new(big.Int)
	for _, deposit := range deposits {
		from := NormalizeWalletLookupAddress(chain, deposit.FromAddress)
		if from == "" || (sender != "" && from != sender) ||
			deposit.Status != models.TransactionStatusConfirmed || deposit.ReorgedAt != nil ||
			(deposit.MerchantID != nil && *deposit.MerchantID != session.MerchantID) ||
			(deposit.DomainID != nil && *deposit.DomainID != session.DomainID) ||
			deposit.WalletID == nil || *deposit.WalletID != session.WalletID ||
			!paymentSessionChainMatchesTransaction(session, deposit) ||
			!paymentSessionAssetMatchesTransaction(session, deposit) || !positiveRawAmount(deposit.Amount) {
			return ErrRefundDestination
		}
		sender = from
		amount, _ := new(big.Int).SetString(deposit.Amount, 10)
		total.Add(total, amount)
	}
	if total.Cmp(limit) != 0 {
		return ErrRefundDestination
	}
	return nil
}

func (r *RefundRepo) ListByMerchant(ctx context.Context, merchantID uuid.UUID, limit int) ([]models.Refund, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var refunds []models.Refund
	err := r.db.WithContext(ctx).
		Where(eq("merchant_id", merchantID)).
		Order(desc("created_at")).
		Limit(limit).
		Find(&refunds).Error
	return refunds, err
}

func (r *RefundRepo) ListPage(ctx context.Context, page, limit int, status string) ([]models.Refund, int64, error) {
	if page < 1 {
		page = 1
	}
	if limit < 1 || limit > 200 {
		limit = 50
	}
	q := r.db.WithContext(ctx).Model(&models.Refund{})
	if status != "" {
		q = q.Where(eq("status", status))
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var refunds []models.Refund
	err := q.Order(desc("created_at")).Limit(limit).Offset((page - 1) * limit).Find(&refunds).Error
	return refunds, total, err
}

func (r *RefundRepo) ListByMerchantPage(ctx context.Context, merchantID uuid.UUID, page, limit int) ([]models.Refund, int64, error) {
	if page < 1 {
		page = 1
	}
	if limit < 1 || limit > 100 {
		limit = 20
	}
	q := r.db.WithContext(ctx).Model(&models.Refund{}).Where(eq("merchant_id", merchantID))
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var refunds []models.Refund
	err := q.Order(desc("created_at")).Limit(limit).Offset((page - 1) * limit).Find(&refunds).Error
	return refunds, total, err
}

func (r *RefundRepo) ListByDomainPage(ctx context.Context, merchantID, domainID uuid.UUID, page, limit int) ([]models.Refund, int64, error) {
	if page < 1 {
		page = 1
	}
	if limit < 1 || limit > 100 {
		limit = 20
	}
	q := r.db.WithContext(ctx).Model(&models.Refund{}).Where(clause.And(eq("merchant_id", merchantID), eq("domain_id", domainID)))
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var refunds []models.Refund
	err := q.Order(desc("created_at")).Limit(limit).Offset((page - 1) * limit).Find(&refunds).Error
	return refunds, total, err
}

func (r *RefundRepo) Find(ctx context.Context, id uuid.UUID) (*models.Refund, error) {
	var refund models.Refund
	if err := r.db.WithContext(ctx).First(&refund, eq("id", id)).Error; err != nil {
		return nil, err
	}
	return &refund, nil
}

func (r *RefundRepo) FindByDomain(ctx context.Context, merchantID, domainID, id uuid.UUID) (*models.Refund, error) {
	var refund models.Refund
	if err := r.db.WithContext(ctx).
		Where(clause.And(eq("merchant_id", merchantID), eq("domain_id", domainID), eq("id", id))).
		First(&refund).Error; err != nil {
		return nil, err
	}
	return &refund, nil
}

func (r *RefundRepo) FindByDomainIdempotencyKey(ctx context.Context, merchantID, domainID uuid.UUID, key string) (*models.Refund, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, gorm.ErrRecordNotFound
	}
	var refund models.Refund
	if err := r.db.WithContext(ctx).
		Where(clause.And(eq("merchant_id", merchantID), eq("domain_id", domainID), eq("idempotency_key", key))).
		Order(desc("created_at")).
		First(&refund).Error; err != nil {
		return nil, err
	}
	return &refund, nil
}

func (r *RefundRepo) ActiveTotalRawByPayment(ctx context.Context, paymentID uuid.UUID) (*big.Int, error) {
	// A failed broadcast still reserves funds until a definitive chain result.
	var amounts []string
	err := r.db.WithContext(ctx).Model(&models.Refund{}).
		Where(eq("payment_id", paymentID)).
		Where(clause.Or(
			in("status", []string{models.RefundStatusPending, models.RefundStatusProcessing, models.RefundStatusApproved, models.RefundStatusSucceeded}),
			clause.And(eq("status", models.RefundStatusFailed), nonBlank("tx_hash"), eq("finalized_at", nil)),
		)).Pluck("amount_raw", &amounts).Error
	if err != nil {
		return nil, err
	}
	total := new(big.Int)
	for _, raw := range amounts {
		if !positiveRawAmount(raw) {
			return nil, gorm.ErrInvalidData
		}
		amount, _ := new(big.Int).SetString(raw, 10)
		total.Add(total, amount)
	}
	return total, nil
}

func (r *RefundRepo) SumActiveAmountRawByMerchantSince(ctx context.Context, merchantID uuid.UUID, chain string, token *string, symbol string, since time.Time, excludeIDs ...uuid.UUID) (*big.Int, error) {
	return sumOutboundVelocity(ctx, r.db, &models.Refund{}, []string{models.RefundStatusPending, models.RefundStatusProcessing, models.RefundStatusApproved, models.RefundStatusSucceeded}, merchantID, chain, token, symbol, since, excludeIDs)
}

func (r *RefundRepo) ListProcessingWithTxHash(ctx context.Context, limit int) ([]models.Refund, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var refunds []models.Refund
	err := r.db.WithContext(ctx).
		Where(eq("status", models.RefundStatusProcessing)).
		Where(ne("tx_hash", "")).
		Order(asc("updated_at")).
		Limit(limit).
		Find(&refunds).Error
	return refunds, err
}

func (r *RefundRepo) ClaimPending(ctx context.Context, id uuid.UUID, reviewedBy string) (*models.Refund, error) {
	var claimed models.Refund
	now := time.Now()
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var refund models.Refund
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			First(&refund, clause.And(eq("id", id), eq("status", models.RefundStatusPending))).Error; err != nil {
			return err
		}
		if _, err := lockRefundPayment(ctx, tx, &refund, nil, true, refund.ToAddress); err != nil {
			return err
		}
		result := tx.Model(&models.Refund{}).
			Where(clause.And(eq("id", id), eq("status", models.RefundStatusPending))).
			Updates(map[string]any{
				"status":      models.RefundStatusProcessing,
				"reviewed_by": reviewedBy,
				"reviewed_at": &now,
				"error":       "",
			})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		refund.Status = models.RefundStatusProcessing
		refund.ReviewedBy = reviewedBy
		refund.ReviewedAt = &now
		refund.Error = ""
		claimed = refund
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &claimed, nil
}

func (r *RefundRepo) ClaimPendingWithHold(ctx context.Context, id uuid.UUID, reviewedBy string, session models.PaymentSession, ledger *LedgerRepo) (*models.Refund, error) {
	return r.ClaimPendingWithHoldAndSource(ctx, id, reviewedBy, session, models.Wallet{}, "", ledger)
}

func (r *RefundRepo) ClaimPendingWithHoldAndSource(ctx context.Context, id uuid.UUID, reviewedBy string, session models.PaymentSession, sourceWallet models.Wallet, toAddress string, ledger *LedgerRepo) (*models.Refund, error) {
	if ledger == nil {
		return nil, ErrLedgerReservationRequired
	}
	var claimed models.Refund
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var refund models.Refund
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			First(&refund, clause.And(eq("id", id), eq("status", models.RefundStatusPending))).Error; err != nil {
			return err
		}
		applyRefundSessionMetadata(&refund, session)
		walletID := sourceWallet.ID
		if walletID != uuid.Nil {
			refund.WalletID = &walletID
		}
		current, err := lockRefundPayment(ctx, tx, &refund, &session, true, toAddress)
		if err != nil {
			return err
		}
		now := time.Now()
		if err := NewLedgerRepo(tx).CreateRefundHoldWithDB(ctx, tx, refund, current); err != nil {
			return err
		}
		if walletID != uuid.Nil {
			if err := NewLedgerRepo(tx).AlignRefundHoldWalletWithDB(ctx, tx, refund.ID, walletID); err != nil {
				return err
			}
		}
		updates := map[string]any{
			"status":      models.RefundStatusProcessing,
			"reviewed_by": reviewedBy,
			"reviewed_at": &now,
			"chain":       refund.Chain,
			"token":       refund.Token,
			"symbol":      refund.Symbol,
			"decimals":    refund.Decimals,
			"to_address":  strings.TrimSpace(toAddress),
			"error":       "",
		}
		if walletID != uuid.Nil {
			updates["wallet_id"] = &walletID
		}
		result := tx.Model(&models.Refund{}).
			Where(clause.And(eq("id", id), eq("status", models.RefundStatusPending))).
			Updates(updates)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		refund.Status = models.RefundStatusProcessing
		refund.ReviewedBy = reviewedBy
		refund.ReviewedAt = &now
		refund.ToAddress = strings.TrimSpace(toAddress)
		refund.Error = ""
		claimed = refund
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &claimed, nil
}

func (r *RefundRepo) ClaimPendingWithHoldAndSourceForOutbound(ctx context.Context, id uuid.UUID, reviewedBy string, session models.PaymentSession, sourceWallet models.Wallet, toAddress string, ledger *LedgerRepo, outbound *OutboundTransactionRepo, guards ...OutboundPolicyGuard[models.Refund]) (*models.Refund, *models.OutboundTransaction, error) {
	if ledger == nil {
		return nil, nil, ErrLedgerReservationRequired
	}
	if outbound == nil {
		return nil, nil, ErrOutboundTransactionInvalid
	}
	var claimed models.Refund
	var outboundTx *models.OutboundTransaction
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var refund models.Refund
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			First(&refund, clause.And(eq("id", id), eq("status", models.RefundStatusPending))).Error; err != nil {
			return err
		}
		applyRefundSessionMetadata(&refund, session)
		walletID := sourceWallet.ID
		if walletID != uuid.Nil {
			refund.WalletID = &walletID
		}
		refund.ToAddress = strings.TrimSpace(toAddress)
		if err := runOutboundPolicyGuards(ctx, tx, refund.MerchantID, refund.Chain, refund.Token, refund, guards); err != nil {
			return err
		}
		current, err := lockRefundPayment(ctx, tx, &refund, &session, true, toAddress)
		if err != nil {
			return err
		}
		now := time.Now()
		if err := NewLedgerRepo(tx).CreateRefundHoldWithDB(ctx, tx, refund, current); err != nil {
			return err
		}
		if walletID != uuid.Nil {
			if err := NewLedgerRepo(tx).AlignRefundHoldWalletWithDB(ctx, tx, refund.ID, walletID); err != nil {
				return err
			}
		}
		updates := map[string]any{
			"status":      models.RefundStatusProcessing,
			"reviewed_by": reviewedBy,
			"reviewed_at": &now,
			"chain":       refund.Chain,
			"token":       refund.Token,
			"symbol":      refund.Symbol,
			"decimals":    refund.Decimals,
			"to_address":  refund.ToAddress,
			"error":       "",
		}
		if walletID != uuid.Nil {
			updates["wallet_id"] = &walletID
		}
		result := tx.Model(&models.Refund{}).
			Where(clause.And(eq("id", id), eq("status", models.RefundStatusPending))).
			Updates(updates)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		refund.Status = models.RefundStatusProcessing
		refund.ReviewedBy = reviewedBy
		refund.ReviewedAt = &now
		refund.Error = ""

		created, _, err := NewOutboundTransactionRepo(tx).CreateForRefund(ctx, refund, reviewedBy)
		if err != nil {
			return err
		}
		outboundTx = created
		claimed = refund
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return &claimed, outboundTx, nil
}

func (r *RefundRepo) RecordBroadcast(ctx context.Context, id uuid.UUID, reviewedBy string, txHash string) error {
	txHash = strings.TrimSpace(txHash)
	if txHash == "" {
		return ErrTxHashRequired
	}
	now := time.Now()
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var refund models.Refund
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			First(&refund, clause.And(eq("id", id), eq("status", models.RefundStatusProcessing))).Error; err != nil {
			return err
		}
		if refund.TxHash != "" {
			return checkBroadcastHash(refund.Chain, refund.TxHash, txHash)
		}
		result := tx.Model(&models.Refund{}).
			Where(clause.And(eq("id", id), eq("status", models.RefundStatusProcessing))).
			Updates(map[string]any{
				"reviewed_by":    reviewedBy,
				"reviewed_at":    &now,
				"tx_hash":        txHash,
				"broadcasted_at": &now,
				"error":          "",
				"updated_at":     now,
			})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		refund.ReviewedBy = reviewedBy
		refund.ReviewedAt = &now
		refund.TxHash = txHash
		refund.BroadcastedAt = &now
		refund.Error = ""
		refund.UpdatedAt = now
		return recordRefundLifecycleWithDB(ctx, tx, constants.WebhookEventRefundBroadcastV1, refund)
	})
}

func applyRefundSessionMetadata(refund *models.Refund, session models.PaymentSession) {
	if refund == nil || session.SelectedChainID == nil {
		return
	}
	if strings.TrimSpace(refund.Chain) == "" {
		refund.Chain = constants.ChainName(*session.SelectedChainID)
	}
	if refund.Token == nil {
		refund.Token = session.SelectedToken
	}
	if strings.TrimSpace(refund.Symbol) == "" {
		refund.Symbol = strings.ToUpper(strings.TrimSpace(session.SelectedSymbol))
	}
	if strings.TrimSpace(refund.Symbol) == "" {
		refund.Symbol = strings.ToUpper(constants.ChainName(*session.SelectedChainID))
	}
	if refund.Decimals == 0 {
		refund.Decimals = session.SelectedDecimals
	}
}

func (r *RefundRepo) MarkSucceeded(ctx context.Context, id uuid.UUID, reviewedBy string, txHash string) error {
	txHash = strings.TrimSpace(txHash)
	if txHash == "" {
		return ErrTxHashRequired
	}
	now := time.Now()
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var refund models.Refund
		statuses := []string{models.RefundStatusProcessing, models.RefundStatusApproved}
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&refund, clause.And(eq("id", id), in("status", statuses))).Error; err != nil {
			return err
		}
		if err := checkBroadcastHash(refund.Chain, refund.TxHash, txHash); err != nil {
			return err
		}
		result := tx.Model(&models.Refund{}).
			Where(clause.And(eq("id", id), in("status", statuses))).
			Updates(map[string]any{
				"status":       models.RefundStatusSucceeded,
				"reviewed_by":  reviewedBy,
				"reviewed_at":  &now,
				"tx_hash":      txHash,
				"finalized_at": &now,
				"error":        "",
				"updated_at":   now,
			})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		refund.Status = models.RefundStatusSucceeded
		refund.ReviewedBy = reviewedBy
		refund.ReviewedAt = &now
		refund.TxHash = txHash
		refund.FinalizedAt = &now
		refund.Error = ""
		refund.UpdatedAt = now
		return recordRefundLifecycleWithDB(ctx, tx, constants.WebhookEventRefundSucceededV1, refund)
	})
}

func (r *RefundRepo) MarkSucceededWithLedger(ctx context.Context, id uuid.UUID, reviewedBy string, txHash string, session models.PaymentSession, ledger *LedgerRepo) error {
	if ledger == nil {
		return ErrLedgerReservationRequired
	}
	txHash = strings.TrimSpace(txHash)
	if txHash == "" {
		return ErrTxHashRequired
	}
	now := time.Now()
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var refund models.Refund
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).
			First(&refund, clause.And(eq("id", id), in("status", []string{models.RefundStatusProcessing, models.RefundStatusApproved}))).Error; err != nil {
			return err
		}
		if err := checkBroadcastHash(refund.Chain, refund.TxHash, txHash); err != nil {
			return err
		}
		if err := NewLedgerRepo(tx).PostRefundDebitWithDB(ctx, tx, refund, session, txHash); err != nil {
			return err
		}
		result := tx.Model(&models.Refund{}).
			Where(clause.And(eq("id", id), in("status", []string{models.RefundStatusProcessing, models.RefundStatusApproved}))).
			Updates(map[string]any{
				"status":       models.RefundStatusSucceeded,
				"reviewed_by":  reviewedBy,
				"reviewed_at":  &now,
				"tx_hash":      txHash,
				"finalized_at": &now,
				"error":        "",
				"updated_at":   now,
			})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		refund.Status = models.RefundStatusSucceeded
		refund.ReviewedBy = reviewedBy
		refund.ReviewedAt = &now
		refund.TxHash = txHash
		refund.FinalizedAt = &now
		refund.Error = ""
		refund.UpdatedAt = now
		return recordRefundLifecycleWithDB(ctx, tx, constants.WebhookEventRefundSucceededV1, refund)
	})
}

func (r *RefundRepo) MarkRejected(ctx context.Context, id uuid.UUID, reviewedBy string, reason string) error {
	now := time.Now()
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var refund models.Refund
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			First(&refund, clause.And(eq("id", id), eq("status", models.RefundStatusPending))).Error; err != nil {
			return err
		}
		result := tx.Model(&models.Refund{}).
			Where(clause.And(eq("id", id), eq("status", models.RefundStatusPending))).
			Updates(map[string]any{
				"status":      models.RefundStatusRejected,
				"reviewed_by": reviewedBy,
				"reviewed_at": &now,
				"error":       reason,
				"updated_at":  now,
			})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		if err := NewLedgerRepo(tx).VoidRefundHoldWithDB(ctx, tx, id); err != nil {
			return err
		}
		refund.Status = models.RefundStatusRejected
		refund.ReviewedBy = reviewedBy
		refund.ReviewedAt = &now
		refund.Error = reason
		refund.UpdatedAt = now
		return recordRefundLifecycleWithDB(ctx, tx, constants.WebhookEventRefundRejectedV1, refund)
	})
}

func (r *RefundRepo) MarkFailed(ctx context.Context, id uuid.UUID, reviewedBy string, errText string) error {
	now := time.Now()
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var refund models.Refund
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			First(&refund, clause.And(eq("id", id), in("status", []string{models.RefundStatusPending, models.RefundStatusProcessing, models.RefundStatusApproved}))).Error; err != nil {
			return err
		}
		result := tx.Model(&models.Refund{}).
			Where(clause.And(eq("id", id), in("status", []string{models.RefundStatusPending, models.RefundStatusProcessing, models.RefundStatusApproved}))).
			Updates(map[string]any{
				"status":      models.RefundStatusFailed,
				"reviewed_by": reviewedBy,
				"reviewed_at": &now,
				"error":       errText,
				"updated_at":  now,
			})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		if strings.TrimSpace(refund.TxHash) == "" {
			if err := NewLedgerRepo(tx).VoidRefundHoldWithDB(ctx, tx, id); err != nil {
				return err
			}
		}
		refund.Status = models.RefundStatusFailed
		refund.ReviewedBy = reviewedBy
		refund.ReviewedAt = &now
		refund.Error = errText
		refund.UpdatedAt = now
		return recordRefundLifecycleWithDB(ctx, tx, constants.WebhookEventRefundFailedV1, refund)
	})
}

func (r *RefundRepo) MarkFailedFinalWithLedgerRelease(ctx context.Context, id uuid.UUID, reviewedBy string, errText string, ledger *LedgerRepo) error {
	if ledger == nil {
		return ErrLedgerReservationRequired
	}
	now := time.Now()
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var refund models.Refund
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).
			First(&refund, clause.And(eq("id", id), in("status", []string{models.RefundStatusProcessing, models.RefundStatusApproved}), ne("tx_hash", ""))).Error; err != nil {
			return err
		}
		result := tx.Model(&models.Refund{}).
			Where(clause.And(eq("id", id), in("status", []string{models.RefundStatusProcessing, models.RefundStatusApproved}))).
			Updates(map[string]any{
				"status":       models.RefundStatusFailed,
				"reviewed_by":  reviewedBy,
				"reviewed_at":  &now,
				"finalized_at": &now,
				"error":        errText,
				"updated_at":   now,
			})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		if err := NewLedgerRepo(tx).VoidRefundHoldWithDB(ctx, tx, id); err != nil {
			return err
		}
		refund.Status = models.RefundStatusFailed
		refund.ReviewedBy = reviewedBy
		refund.ReviewedAt = &now
		refund.FinalizedAt = &now
		refund.Error = errText
		refund.UpdatedAt = now
		return recordRefundLifecycleWithDB(ctx, tx, constants.WebhookEventRefundFailedV1, refund)
	})
}

func (r *RefundRepo) SetProcessingError(ctx context.Context, id uuid.UUID, errText string) error {
	result := r.db.WithContext(ctx).Model(&models.Refund{}).
		Where(clause.And(eq("id", id), eq("status", models.RefundStatusProcessing))).
		Update("error", errText)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

func recordRefundLifecycleWithDB(ctx context.Context, tx *gorm.DB, eventType string, refund models.Refund) error {
	payload := webhooksvc.NewRefundPayload(eventType, refund)
	_, _, err := NewMoneyEventOutboxRepo(tx).RecordLifecycleWithDB(ctx, tx, payload)
	return err
}
