package repositories

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"core/models"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const platformFeeKeyPrefix = "platform-fee:"

type PlatformFeeRepo struct{ db *gorm.DB }

func NewPlatformFeeRepo(db *gorm.DB) *PlatformFeeRepo { return &PlatformFeeRepo{db: db} }

// Get returns the default rates until an administrator saves other ones.
func (r *PlatformFeeRepo) Get(ctx context.Context) (models.PlatformFeeSetting, error) {
	if r == nil || r.db == nil {
		return models.PlatformFeeSetting{}, gorm.ErrInvalidDB
	}
	return platformFeeSetting(ctx, r.db)
}

func platformFeeSetting(ctx context.Context, db *gorm.DB) (models.PlatformFeeSetting, error) {
	setting := models.DefaultPlatformFeeSetting()
	var rows []models.PlatformFeeSetting
	if err := db.WithContext(ctx).Where(eq("id", setting.ID)).Limit(1).Find(&rows).Error; err != nil {
		return models.PlatformFeeSetting{}, err
	}
	if len(rows) == 0 {
		return setting, nil
	}
	return rows[0], rows[0].Validate()
}

func (r *PlatformFeeRepo) Update(ctx context.Context, paymentBps, withdrawalBps, refundBps uint32, actor string) (models.PlatformFeeSetting, error) {
	if r == nil || r.db == nil {
		return models.PlatformFeeSetting{}, gorm.ErrInvalidDB
	}
	setting := models.DefaultPlatformFeeSetting()
	setting.PaymentBps, setting.WithdrawalBps, setting.RefundBps = paymentBps, withdrawalBps, refundBps
	setting.UpdatedBy = strings.TrimSpace(actor)
	if err := setting.Validate(); err != nil {
		return setting, err
	}
	err := r.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "id"}},
		DoUpdates: clause.AssignmentColumns([]string{"payment_bps", "withdrawal_bps", "refund_bps", "updated_by", "updated_at"}),
	}).Create(&setting).Error
	return setting, err
}

// platformFee quotes the commission inside the caller's transaction.
func (r *LedgerRepo) platformFee(ctx context.Context, tx *gorm.DB, operation, amountRaw string) (*big.Int, error) {
	// VerifySchema refuses to start the gateway without this table.
	if !tx.Migrator().HasTable(&models.PlatformFeeSetting{}) {
		return new(big.Int), nil
	}
	setting, err := platformFeeSetting(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("read platform fee: %w", err)
	}
	return models.PlatformFeeRaw(amountRaw, setting.Bps(operation)), nil
}

// platformFeeEntries charges the merchant whose available balance the base
// entry moves. The rows share the base entry's scope and transaction, so a
// chain reorg reverses the commission together with the deposit.
func platformFeeEntries(base models.LedgerEntry, operation string, fee *big.Int) []models.LedgerEntry {
	if fee == nil || fee.Sign() <= 0 {
		return nil
	}
	base.EntryType = models.LedgerEntryTypePlatformFee
	base.Status = models.LedgerStatusPosted
	base.AmountRaw = fee.String()
	base.IdempotencyKey = platformFeeKeyPrefix + base.ID.String()
	base.Description = "Platform fee: " + operation
	charge, income := base, base
	charge.ID, income.ID = uuid.New(), uuid.New()
	charge.Account, charge.Direction = models.LedgerAccountMerchantAvailable, models.LedgerDirectionDebit
	income.Account, income.Direction = models.LedgerAccountPlatformFees, models.LedgerDirectionCredit
	return []models.LedgerEntry{charge, income}
}

func (r *LedgerRepo) withPaymentFee(ctx context.Context, tx *gorm.DB, entries []models.LedgerEntry) ([]models.LedgerEntry, error) {
	for _, entry := range entries {
		if entry.Account != models.LedgerAccountMerchantAvailable {
			continue
		}
		fee, err := r.platformFee(ctx, tx, models.PlatformFeePayment, entry.AmountRaw)
		if err != nil {
			return nil, err
		}
		return append(entries, platformFeeEntries(entry, models.PlatformFeePayment, fee)...), nil
	}
	return entries, nil
}

// refundPlatformFee returns the commission of a transfer that never reached
// its recipient. A debited transfer was completed and keeps its commission.
func (r *LedgerRepo) refundPlatformFee(ctx context.Context, tx *gorm.DB, idColumn string, id uuid.UUID, debitKey string) error {
	debited, err := r.existsWithDB(ctx, tx, debitKey)
	if err != nil || debited {
		return err
	}
	var charges []models.LedgerEntry
	if err := tx.WithContext(ctx).Where(eq(idColumn, id)).
		Where(eq("entry_type", models.LedgerEntryTypePlatformFee)).Where(eq("reference", id.String())).
		Order(asc("id")).Find(&charges).Error; err != nil || len(charges) == 0 {
		return err
	}
	if err := r.lockLedgerEntryAssetsStable(ctx, tx, charges); err != nil {
		return err
	}
	key := "platform-fee-release:" + id.String()
	exists, err := r.existsWithDB(ctx, tx, key)
	if err != nil || exists {
		return err
	}
	now := time.Now()
	releases := make([]models.LedgerEntry, 0, len(charges))
	for _, charge := range charges {
		release := charge
		release.ID = uuid.New()
		release.Direction = reverseLedgerDirection(charge.Direction)
		release.IdempotencyKey = key
		release.Reference = charge.ID.String()
		release.Description = "Platform fee release"
		release.PostedAt, release.CreatedAt, release.UpdatedAt = &now, now, now
		releases = append(releases, release)
	}
	return r.appendLedgerEntries(ctx, tx, releases)
}

// sweepLedgerAmount is what the deposit left available to the merchant. The
// chain transfer still moves the gross amount, commission included.
func (r *LedgerRepo) sweepLedgerAmount(ctx context.Context, tx *gorm.DB, txModel models.Transaction) (string, error) {
	var charges []models.LedgerEntry
	if err := tx.WithContext(ctx).Where(eq("transaction_unique_hash", txModel.UniqueHash)).
		Where(eq("entry_type", models.LedgerEntryTypePlatformFee)).
		Where(eq("account", models.LedgerAccountMerchantAvailable)).Find(&charges).Error; err != nil {
		return "", err
	}
	net, ok := new(big.Int).SetString(strings.TrimSpace(txModel.Amount), 10)
	if !ok {
		return "", errors.New("sweep amount must be positive")
	}
	for _, charge := range charges {
		fee, ok := new(big.Int).SetString(charge.AmountRaw, 10)
		if !ok {
			return "", errors.New("invalid platform fee entry")
		}
		net.Sub(net, fee)
	}
	if net.Sign() <= 0 {
		return "", errors.New("sweep amount must be positive")
	}
	return net.String(), nil
}

// PostNetworkFee records gas paid from a gateway wallet as a platform cost.
// A transaction is charged once however often its finality is processed.
func (r *LedgerRepo) PostNetworkFee(ctx context.Context, outbound models.OutboundTransaction, fee models.NetworkFee) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return r.PostNetworkFeeWithDB(ctx, tx, outbound, fee)
	})
}

func (r *LedgerRepo) PostNetworkFeeWithDB(ctx context.Context, tx *gorm.DB, outbound models.OutboundTransaction, fee models.NetworkFee) error {
	hash := strings.TrimSpace(outbound.TxHash)
	symbol := strings.ToUpper(strings.TrimSpace(fee.Symbol))
	if outbound.MerchantID == uuid.Nil || hash == "" || symbol == "" || !validRawAmount(fee.AmountRaw) {
		return errors.New("incomplete network fee")
	}
	if !positiveRawAmount(fee.AmountRaw) {
		return nil
	}
	key := fmt.Sprintf("network-fee:%d:%s", outbound.ChainID, hash)
	if err := r.lockLedgerAsset(ctx, tx, outbound.MerchantID, outbound.DomainID, outbound.ChainID, nil); err != nil {
		return err
	}
	exists, err := r.existsWithDB(ctx, tx, key)
	if err != nil || exists {
		return err
	}
	now := time.Now()
	base := models.LedgerEntry{
		MerchantID: outbound.MerchantID, DomainID: outbound.DomainID, TransactionHash: hash,
		ChainID: outbound.ChainID, Symbol: symbol, Decimals: fee.Decimals,
		EntryType: models.LedgerEntryTypeNetworkFee, Status: models.LedgerStatusPosted,
		AmountRaw: fee.AmountRaw, IdempotencyKey: key, Reference: outbound.ResourceID.String(),
		Description: "Network fee: " + outbound.ResourceType, PostedAt: &now, CreatedAt: now, UpdatedAt: now,
	}
	if outbound.WalletID != uuid.Nil {
		walletID := outbound.WalletID
		base.WalletID = &walletID
	}
	cost, spent := base, base
	cost.ID, spent.ID = uuid.New(), uuid.New()
	cost.Account, cost.Direction = models.LedgerAccountPlatformFees, models.LedgerDirectionDebit
	spent.Account, spent.Direction = models.LedgerAccountPlatformClearing, models.LedgerDirectionCredit
	return r.appendLedgerEntries(ctx, tx, []models.LedgerEntry{cost, spent})
}
