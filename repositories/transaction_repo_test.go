package repositories

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"core/constants"
	"core/helpers"
	"core/models"
	webhooksvc "core/services/webhook"
	"core/types"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func TestTransactionUniqueHashIncludesChainHashAndLogIndex(t *testing.T) {
	repo := NewTransactionRepo(nil)
	unique, err := repo.UniqueHash(types.TransactionParam{
		ChainID:  constants.Ethereum,
		Hash:     helpers.StrPtr("0xabc"),
		LogIndex: helpers.StrPtr("log:1"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if unique != "1-0xabc-log:1" {
		t.Fatalf("unique hash = %q", unique)
	}
}

func TestTransactionUniqueHashNormalizesHashAndLogIndex(t *testing.T) {
	repo := NewTransactionRepo(nil)
	unique, err := repo.UniqueHash(types.TransactionParam{
		ChainID:  constants.Ethereum,
		Hash:     helpers.StrPtr("  0xABCDEF  "),
		LogIndex: helpers.StrPtr(" LOG:0x0a "),
	})
	if err != nil {
		t.Fatal(err)
	}
	if unique != "1-0xabcdef-log:10" {
		t.Fatalf("unique hash = %q", unique)
	}
}

func TestTransactionUniqueHashNormalizesNilAndEmptyLogIndex(t *testing.T) {
	repo := NewTransactionRepo(nil)
	nilLogIndex, err := repo.UniqueHash(types.TransactionParam{
		ChainID: constants.Bitcoin,
		Hash:    helpers.StrPtr("btc-hash"),
	})
	if err != nil {
		t.Fatal(err)
	}
	emptyLogIndex, err := repo.UniqueHash(types.TransactionParam{
		ChainID:  constants.Bitcoin,
		Hash:     helpers.StrPtr("btc-hash"),
		LogIndex: helpers.StrPtr("   "),
	})
	if err != nil {
		t.Fatal(err)
	}
	if nilLogIndex != "0-btc-hash-" {
		t.Fatalf("unique hash = %q", nilLogIndex)
	}
	if emptyLogIndex != nilLogIndex {
		t.Fatalf("empty logIndex unique hash = %q, want %q", emptyLogIndex, nilLogIndex)
	}
}

func TestTransactionUniqueHashRequiresHash(t *testing.T) {
	repo := NewTransactionRepo(nil)
	if _, err := repo.UniqueHash(types.TransactionParam{ChainID: constants.Ethereum}); err == nil {
		t.Fatal("missing hash should fail")
	}
	if _, err := repo.UniqueHash(types.TransactionParam{ChainID: constants.Ethereum, Hash: helpers.StrPtr("   ")}); err == nil {
		t.Fatal("blank hash should fail")
	}
}

func TestTransactionRepoBindWalletRejectsNilWallet(t *testing.T) {
	repo := NewTransactionRepo(nil)
	if _, err := repo.BindWallet(context.Background(), "1-0xhash-", "deposit", nil); err == nil || !strings.Contains(err.Error(), "wallet is required") {
		t.Fatalf("BindWallet nil wallet error = %v", err)
	}
}

func TestTransactionRepoLegacyFinalitySkipsDepositOwnedRows(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(&models.Transaction{}, &models.Deposit{}); err != nil {
		t.Fatal(err)
	}
	ctx, walletID := t.Context(), uuid.New()
	for i, status := range []string{models.DepositStatusConfirming, models.DepositStatusReorged, ""} {
		hash, index := fmt.Sprintf("0xabc%d", i), "log:10"
		row := models.Transaction{
			ID: uuid.New(), WalletID: &walletID, ChainID: constants.Ethereum, Hash: hash, LogIndex: &index,
			UniqueHash: "1-" + hash + "-log:10", Status: models.TransactionStatusPendingConfirmation,
			BlockNumber: "100", BlockHash: "0xblock", Symbol: "USDC", FromAddress: "from", ToAddress: "to", Amount: "10",
		}
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
		if status == "" {
			continue
		}
		fact := models.ChainFact{ChainID: row.ChainID, TxHash: hash, LogIndex: "LOG:0x0a"}
		deposit := models.Deposit{
			ID: uuid.New(), WalletID: &walletID, ChainFactEventID: hash, ChainID: row.ChainID, Status: status,
			TransactionUniqueHash: depositTransactionUniqueHash(fact),
		}
		if err := db.Create(&deposit).Error; err != nil {
			t.Fatal(err)
		}
	}
	rows, err := NewTransactionRepo(db).ListPendingFinality(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Hash != "0xabc2" {
		t.Fatalf("expected only the legacy transaction, got %+v", rows)
	}
}

func TestTransactionRepoFindFinalizedByHashRequiresFinality(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(&models.Transaction{}); err != nil {
		t.Fatalf("automigrate transactions: %v", err)
	}
	ctx := context.Background()
	now := time.Now()
	pending := models.Transaction{
		ID:                    uuid.New(),
		ChainID:               constants.Ethereum,
		UniqueHash:            "1-0xoutbound-pending-",
		Hash:                  "0xoutbound",
		BlockNumber:           "100",
		BlockHash:             "0xblock",
		Symbol:                "ETH",
		FromAddress:           "0xfrom",
		ToAddress:             "0xto",
		Amount:                "10",
		Status:                models.TransactionStatusPendingConfirmation,
		Confirmations:         1,
		ConfirmationsRequired: 12,
		CreatedAt:             now,
		UpdatedAt:             now,
	}
	finalizedAt := now.Add(time.Minute)
	finalized := pending
	finalized.ID = uuid.New()
	finalized.UniqueHash = "1-0xoutbound-final-"
	finalized.Hash = "0xfinalized"
	finalized.Status = models.TransactionStatusConfirmed
	finalized.Confirmations = 12
	finalized.FinalizedAt = &finalizedAt
	if err := db.WithContext(ctx).Create(&[]models.Transaction{pending, finalized}).Error; err != nil {
		t.Fatalf("seed transactions: %v", err)
	}
	repo := NewTransactionRepo(db)
	if _, err := repo.FindFinalizedByHash(ctx, constants.Ethereum, "0xoutbound"); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("pending hash lookup err = %v, want gorm.ErrRecordNotFound", err)
	}
	got, err := repo.FindFinalizedByHash(ctx, constants.Ethereum, " 0xFINALIZED ")
	if err != nil {
		t.Fatalf("find finalized by hash: %v", err)
	}
	if got.UniqueHash != finalized.UniqueHash {
		t.Fatalf("finalized lookup = %s, want %s", got.UniqueHash, finalized.UniqueHash)
	}
}

func TestTransactionRepoFindFailedByHashRequiresFailedStatus(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(&models.Transaction{}); err != nil {
		t.Fatalf("automigrate transactions: %v", err)
	}
	ctx := context.Background()
	now := time.Now()
	confirmed := models.Transaction{
		ID:          uuid.New(),
		ChainID:     constants.Ethereum,
		UniqueHash:  "1-0xoutbound-confirmed-",
		Hash:        "0xoutbound",
		BlockNumber: "100",
		BlockHash:   "0xblock",
		Symbol:      "ETH",
		FromAddress: "0xfrom",
		ToAddress:   "0xto",
		Amount:      "10",
		Status:      models.TransactionStatusConfirmed,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	failed := confirmed
	failed.ID = uuid.New()
	failed.UniqueHash = "1-0xfailed-"
	failed.Hash = "0xfailed"
	failed.Status = models.TransactionStatusFailed
	if err := db.WithContext(ctx).Create(&[]models.Transaction{confirmed, failed}).Error; err != nil {
		t.Fatalf("seed transactions: %v", err)
	}
	repo := NewTransactionRepo(db)
	if _, err := repo.FindFailedByHash(ctx, constants.Ethereum, "0xoutbound"); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("confirmed hash lookup err = %v, want gorm.ErrRecordNotFound", err)
	}
	got, err := repo.FindFailedByHash(ctx, constants.Ethereum, " 0xFAILED ")
	if err != nil {
		t.Fatalf("find failed by hash: %v", err)
	}
	if got.UniqueHash != failed.UniqueHash {
		t.Fatalf("failed lookup = %s, want %s", got.UniqueHash, failed.UniqueHash)
	}
}

func TestTransactionInitialStatusDefersConfirmedUntilFinality(t *testing.T) {
	confirmed := models.TransactionStatusConfirmed
	if got := transactionInitialStatus(&confirmed); got != models.TransactionStatusPendingConfirmation {
		t.Fatalf("initial confirmed status = %q, want %q", got, models.TransactionStatusPendingConfirmation)
	}
}

func TestTransactionInitialStatusKeepsTerminalStatuses(t *testing.T) {
	failed := models.TransactionStatusFailed
	if got := transactionInitialStatus(&failed); got != models.TransactionStatusFailed {
		t.Fatalf("initial failed status = %q, want failed", got)
	}
	reorged := models.TransactionStatusReorged
	if got := transactionInitialStatus(&reorged); got != models.TransactionStatusReorged {
		t.Fatalf("initial reorged status = %q, want reorged", got)
	}
}

func TestTransactionRepoListByMerchantPageFiltersAndPaginates(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(&models.Transaction{}); err != nil {
		t.Fatalf("automigrate transactions: %v", err)
	}
	ctx := context.Background()
	merchantID := uuid.New()
	otherMerchantID := uuid.New()
	now := time.Now()
	rows := []models.Transaction{
		transactionRepoMerchantPageRow(merchantID, "1-0xold-", "0xold", now.Add(-3*time.Minute)),
		transactionRepoMerchantPageRow(merchantID, "1-0xmiddle-", "0xmiddle", now.Add(-2*time.Minute)),
		transactionRepoMerchantPageRow(merchantID, "1-0xnew-", "0xnew", now.Add(-1*time.Minute)),
		transactionRepoMerchantPageRow(otherMerchantID, "1-0xother-", "0xother", now),
	}
	if err := db.WithContext(ctx).Create(&rows).Error; err != nil {
		t.Fatalf("seed transactions: %v", err)
	}

	page, total, err := NewTransactionRepo(db).ListByMerchantPage(ctx, merchantID, 2, 2)
	if err != nil {
		t.Fatalf("list merchant page: %v", err)
	}
	if total != 3 {
		t.Fatalf("total = %d, want 3", total)
	}
	if len(page) != 1 {
		t.Fatalf("page len = %d, want 1", len(page))
	}
	if page[0].Hash != "0xold" {
		t.Fatalf("page hash = %s, want descending second page old transaction", page[0].Hash)
	}
}

func transactionRepoMerchantPageRow(merchantID uuid.UUID, uniqueHash string, hash string, createdAt time.Time) models.Transaction {
	return models.Transaction{
		ID:                    uuid.New(),
		ChainID:               constants.Ethereum,
		UniqueHash:            uniqueHash,
		Hash:                  hash,
		BlockNumber:           "100",
		BlockHash:             "0xblock",
		Symbol:                "ETH",
		Decimals:              18,
		FromAddress:           "0xfrom",
		ToAddress:             "0xto",
		Amount:                "1000000000000000000",
		Status:                models.TransactionStatusConfirmed,
		Confirmations:         12,
		ConfirmationsRequired: 12,
		MerchantID:            &merchantID,
		CreatedAt:             createdAt,
		UpdatedAt:             createdAt,
	}
}

func TestTransactionBlockIdentityChanged(t *testing.T) {
	tx := models.Transaction{BlockNumber: "100", BlockHash: "0xABC"}
	if transactionBlockIdentityChanged(tx, "100", "0xabc") {
		t.Fatal("same block number and hash should not be identity change")
	}
	if !transactionBlockIdentityChanged(tx, "101", "0xABC") {
		t.Fatal("different block number should be identity change")
	}
	if !transactionBlockIdentityChanged(tx, "100", "0xDEF") {
		t.Fatal("different non-empty block hash should be identity change")
	}
}

func TestTransactionBlockIdentityIgnoresMissingHash(t *testing.T) {
	tx := models.Transaction{BlockNumber: "100", BlockHash: ""}
	if transactionBlockIdentityChanged(tx, "100", "0xabc") {
		t.Fatal("missing stored block hash should not force identity change")
	}
}

func TestTransactionReorgReasonIsBounded(t *testing.T) {
	reason := transactionReorgReason("tx_block_identity_changed_with_a_long_prefix", constants.Ethereum, strings.Repeat("9", 200))
	if len(reason) > 120 {
		t.Fatalf("reason length = %d, want <= 120", len(reason))
	}
}

func TestTransactionRepoReorgsFinalizedTransactionWhenBlockIdentityChanges(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(
		&models.Block{},
		&models.Transaction{},
		&models.ChainFact{},
		&models.Deposit{},
		&models.LedgerEntry{},
		&models.LedgerBalanceProjection{},
		&models.PaymentSession{},
		&models.PaymentDepositAllocation{},
		&models.SweepJob{},
		&models.MoneyEventOutbox{},
		&models.ReconciliationJob{},
	); err != nil {
		t.Fatalf("automigrate reorg identity models: %v", err)
	}

	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	merchantID := uuid.New()
	domainID := uuid.New()
	walletID := uuid.New()
	oldTx := transactionReorgTestTx(merchantID, domainID, walletID, "1-0xidentity-0", "0xidentity", "0xwallet", now)
	if err := db.WithContext(ctx).Create(&oldTx).Error; err != nil {
		t.Fatalf("seed finalized transaction: %v", err)
	}
	credit := testLedgerEntryWithType("identity-original-credit:"+uuid.NewString(), merchantID, &domainID, &walletID, models.LedgerEntryTypeDepositAvailable, models.LedgerAccountMerchantAvailable, models.LedgerDirectionCredit, models.LedgerStatusPosted, oldTx.Amount)
	debit := testLedgerEntryWithType("identity-original-debit:"+uuid.NewString(), merchantID, &domainID, &walletID, models.LedgerEntryTypeDepositAvailable, models.LedgerAccountPlatformClearing, models.LedgerDirectionDebit, models.LedgerStatusPosted, oldTx.Amount)
	for _, entry := range []*models.LedgerEntry{&credit, &debit} {
		entry.TransactionUniqueHash = oldTx.UniqueHash
		entry.TransactionHash = oldTx.Hash
	}
	if err := db.WithContext(ctx).Create(&[]models.LedgerEntry{credit, debit}).Error; err != nil {
		t.Fatalf("seed finalized transaction ledger: %v", err)
	}

	reappeared := types.TransactionParam{
		Context:   ctx,
		ChainID:   constants.Ethereum,
		Hash:      helpers.StrPtr(oldTx.Hash),
		Block:     helpers.StrPtr("101"),
		BlockHash: helpers.StrPtr("0xnew-identity-block"),
		From:      helpers.StrPtr(oldTx.FromAddress),
		To:        helpers.StrPtr(oldTx.ToAddress),
		Symbol:    helpers.StrPtr(oldTx.Symbol),
		Decimals:  oldTx.Decimals,
		Amount:    helpers.StrPtr(oldTx.Amount),
		LogIndex:  helpers.StrPtr("0"),
		Status:    helpers.StrPtr(models.TransactionStatusConfirmed),
	}
	if err := NewTransactionRepo(db).Create(reappeared); err != nil {
		t.Fatalf("create reappeared transaction: %v", err)
	}

	var corrected models.Transaction
	if err := db.WithContext(ctx).First(&corrected, eq("id", oldTx.ID)).Error; err != nil {
		t.Fatalf("load corrected transaction: %v", err)
	}
	if corrected.Status != models.TransactionStatusPendingConfirmation {
		t.Fatalf("corrected transaction status/event = %q/%q", corrected.Status, corrected.EventType)
	}
	if corrected.FinalizedAt != nil || corrected.ReorgedAt != nil || corrected.BlockNumber != "101" || corrected.BlockHash != "0xnew-identity-block" ||
		!strings.HasPrefix(corrected.CorrectionReason, transactionReappearanceMarkerPrefix) {
		t.Fatalf("correction metadata = %#v", corrected)
	}
	requireTransactionRepoCount(t, db, &models.ReconciliationJob{}, 1, clause.And(eq("chain_id", constants.Ethereum), eq("from_block", int64(100)), eq("to_block", int64(100))))
	requireTransactionRepoCount(t, db, &models.MoneyEventOutbox{}, 1, clause.And(eq("aggregate_id", oldTx.ID.String()), eq("event_type", constants.WebhookEventTransactionReorged)))
	requireTransactionRepoCount(t, db, &models.MoneyEventOutbox{}, 0, clause.And(eq("aggregate_id", oldTx.ID.String()), eq("event_type", constants.WebhookEventTransactionRestored)))
	requireTransactionRepoCount(t, db, &models.LedgerEntry{}, 0, clause.And(eq("transaction_unique_hash", oldTx.UniqueHash), clause.Like{Column: column("description"), Value: "Canonical reappearance restoration%"}))

	finalized, err := NewTransactionRepo(db).MarkFinality(ctx, oldTx.UniqueHash, 12, 12, true)
	if err != nil {
		t.Fatalf("finalize reappeared transaction: %v", err)
	}
	if finalized.Status != models.TransactionStatusConfirmed || finalized.FinalizedAt == nil || finalized.EventType != constants.WebhookEventTransactionRestored {
		t.Fatalf("finalized reappearance = %#v", finalized)
	}
	firstFinalizedAt := *finalized.FinalizedAt
	requireTransactionRepoCount(t, db, &models.MoneyEventOutbox{}, 1, clause.And(eq("aggregate_id", oldTx.ID.String()), eq("event_type", constants.WebhookEventTransactionRestored)))
	requireTransactionRepoCount(t, db, &models.LedgerEntry{}, 2, clause.And(eq("transaction_unique_hash", oldTx.UniqueHash), clause.Like{Column: column("description"), Value: "Canonical reappearance restoration%"}))
	repeated, err := NewTransactionRepo(db).MarkFinality(ctx, oldTx.UniqueHash, 13, 12, true)
	if err != nil {
		t.Fatalf("repeat reappearance finality: %v", err)
	}
	if repeated.FinalizedAt == nil || !repeated.FinalizedAt.Equal(firstFinalizedAt) || repeated.EventType != constants.WebhookEventTransactionRestored {
		t.Fatalf("repeat finality mutated immutable projection: first=%s repeated=%#v", firstFinalizedAt, repeated)
	}
	requireTransactionRepoCount(t, db, &models.MoneyEventOutbox{}, 1, clause.And(eq("aggregate_id", oldTx.ID.String()), eq("event_type", constants.WebhookEventTransactionRestored)))
	requireTransactionRepoCount(t, db, &models.LedgerEntry{}, 2, clause.And(eq("transaction_unique_hash", oldTx.UniqueHash), clause.Like{Column: column("description"), Value: "Canonical reappearance restoration%"}))
}

func TestTransactionRepoReorgCorrectionIsAtomicAndIdempotent(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(
		&models.Merchant{},
		&models.Domain{},
		&models.Wallet{},
		&models.Block{},
		&models.Transaction{},
		&models.ChainFact{},
		&models.Deposit{},
		&models.LedgerEntry{},
		&models.PaymentSession{},
		&models.PaymentDepositAllocation{},
		&models.SweepJob{},
		&models.MoneyEventOutbox{},
		&models.ReconciliationJob{},
	); err != nil {
		t.Fatalf("automigrate reorg correction models: %v", err)
	}

	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	merchantID := uuid.New()
	domainID := uuid.New()
	walletID := uuid.New()
	merchant := models.Merchant{
		ID:        merchantID,
		Name:      "Reorg Correction Merchant",
		Email:     "reorg-" + uuid.NewString() + "@example.test",
		CreatedAt: now,
		UpdatedAt: now,
	}
	domain := models.Domain{
		ID:            domainID,
		MerchantID:    merchantID,
		DomainURL:     "reorg-correction.example.test",
		APIKey:        "pk_" + uuid.NewString(),
		APISecret:     "secret",
		HDAccountID:   9301,
		WebhookURL:    "https://merchant.example.test/webhooks",
		WebhookSecret: "whsec",
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	wallet := models.Wallet{
		ID:              walletID,
		HDAccountID:     9301,
		HDAddressId:     1,
		MerchantID:      merchantID,
		DomainID:        domainID,
		ProductID:       "checkout:reorg",
		UserID:          "user-" + uuid.NewString(),
		EthereumAddress: "0x" + strings.ReplaceAll(uuid.NewString(), "-", ""),
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := db.WithContext(ctx).Create(&merchant).Error; err != nil {
		t.Fatalf("seed merchant: %v", err)
	}
	if err := db.WithContext(ctx).Create(&domain).Error; err != nil {
		t.Fatalf("seed domain: %v", err)
	}
	if err := db.WithContext(ctx).Create(&wallet).Error; err != nil {
		t.Fatalf("seed wallet: %v", err)
	}

	oldOne := transactionReorgTestTx(merchantID, domainID, walletID, "1-0xold-one-0", "0xold-one", wallet.EthereumAddress, now)
	oldTwo := transactionReorgTestTx(merchantID, domainID, walletID, "1-0xold-two-0", "0xold-two", wallet.EthereumAddress, now)
	if err := db.WithContext(ctx).Create(&[]models.Transaction{oldOne, oldTwo}).Error; err != nil {
		t.Fatalf("seed old transactions: %v", err)
	}
	oldBlock := models.Block{
		ID:         uuid.New(),
		ChainID:    constants.Ethereum,
		Number:     100,
		Hash:       "0xold-block",
		ParentHash: "0xparent",
		Processed:  true,
		Canonical:  true,
		Status:     models.BlockStatusCanonical,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if err := db.WithContext(ctx).Create(&oldBlock).Error; err != nil {
		t.Fatalf("seed old canonical block: %v", err)
	}

	fact := transactionReorgTestChainFact(oldOne, wallet.EthereumAddress, now)
	deposit := transactionReorgTestDeposit(fact, oldOne.UniqueHash, merchantID, domainID, walletID, wallet.ProductID, wallet.UserID, now)
	if err := db.WithContext(ctx).Create(&fact).Error; err != nil {
		t.Fatalf("seed chain fact: %v", err)
	}
	if err := db.WithContext(ctx).Create(&deposit).Error; err != nil {
		t.Fatalf("seed deposit: %v", err)
	}

	originalCredit := testLedgerEntryWithType("reorg-test:credit", merchantID, &domainID, &walletID, models.LedgerEntryTypeDepositAvailable, models.LedgerAccountMerchantAvailable, models.LedgerDirectionCredit, models.LedgerStatusPosted, "100")
	originalDebit := testLedgerEntryWithType("reorg-test:debit", merchantID, &domainID, &walletID, models.LedgerEntryTypeDepositAvailable, models.LedgerAccountPlatformClearing, models.LedgerDirectionDebit, models.LedgerStatusPosted, "100")
	originalCredit.TransactionUniqueHash = oldOne.UniqueHash
	originalCredit.TransactionHash = oldOne.Hash
	originalDebit.TransactionUniqueHash = oldOne.UniqueHash
	originalDebit.TransactionHash = oldOne.Hash
	if err := db.WithContext(ctx).Create(&[]models.LedgerEntry{originalCredit, originalDebit}).Error; err != nil {
		t.Fatalf("seed ledger originals: %v", err)
	}

	txUniqueHash := oldOne.UniqueHash
	txHash := oldOne.Hash
	webhookSentAt := now.Add(-time.Minute)
	session := models.PaymentSession{
		ID:                   uuid.New(),
		SessionToken:         "reorg-session-" + uuid.NewString(),
		MerchantID:           merchantID,
		DomainID:             domainID,
		WalletID:             walletID,
		OrderID:              "order-" + uuid.NewString(),
		ProductID:            wallet.ProductID,
		UserID:               wallet.UserID,
		Amount:               "100.00",
		Currency:             "USD",
		Status:               models.PaymentStatusOverpaid,
		PaymentOutcome:       models.PaymentOutcomeOverpaid,
		PaymentOutcomeReason: "amount exceeds expected",
		MatchedAmountRaw:     "100",
		ExcessAmountRaw:      "5",
		TxUniqueHash:         &txUniqueHash,
		TxHash:               &txHash,
		PaidAt:               &webhookSentAt,
		ConfirmedAt:          &webhookSentAt,
		WebhookEvent:         constants.WebhookEventPaymentOverpaid,
		WebhookSentAt:        &webhookSentAt,
		WebhookAttempts:      2,
		WebhookLastError:     "previous delivery failed",
		CreatedAt:            now,
		UpdatedAt:            now,
	}
	if err := db.WithContext(ctx).Create(&session).Error; err != nil {
		t.Fatalf("seed payment session: %v", err)
	}

	nextRunAt := now.Add(-time.Minute)
	lockedUntil := now.Add(time.Minute)
	deadLetterCandidate := models.SweepJob{
		ID:                    uuid.New(),
		TransactionUniqueHash: oldOne.UniqueHash,
		TransactionHash:       oldOne.Hash,
		WalletID:              walletID,
		MerchantID:            merchantID,
		ChainID:               constants.Ethereum,
		Status:                models.SweepJobStatusFailed,
		Attempts:              3,
		LastError:             "temporary rpc error",
		NextRunAt:             &nextRunAt,
		LockedUntil:           &lockedUntil,
		CreatedAt:             now,
		UpdatedAt:             now,
	}
	succeededSweep := models.SweepJob{
		ID:                    uuid.New(),
		TransactionUniqueHash: oldTwo.UniqueHash,
		TransactionHash:       oldTwo.Hash,
		WalletID:              walletID,
		MerchantID:            merchantID,
		ChainID:               constants.Ethereum,
		Status:                models.SweepJobStatusSucceeded,
		SweepTxHash:           "0xsweep",
		CreatedAt:             now,
		UpdatedAt:             now,
	}
	if err := db.WithContext(ctx).Create(&[]models.SweepJob{deadLetterCandidate, succeededSweep}).Error; err != nil {
		t.Fatalf("seed sweep jobs: %v", err)
	}

	repo := NewTransactionRepo(db)
	reorgTrigger := types.TransactionParam{
		Context:    ctx,
		ChainID:    constants.Ethereum,
		Hash:       helpers.StrPtr("0xnew-canonical"),
		Block:      helpers.StrPtr("100"),
		BlockHash:  helpers.StrPtr("0xnew-block"),
		ParentHash: helpers.StrPtr("0xparent"),
		From:       helpers.StrPtr("0xsender"),
		To:         helpers.StrPtr(wallet.EthereumAddress),
		Symbol:     helpers.StrPtr("ETH"),
		Decimals:   18,
		Amount:     helpers.StrPtr("100"),
		LogIndex:   helpers.StrPtr("0"),
	}
	if err := repo.Create(reorgTrigger); err != nil {
		t.Fatalf("create canonical replacement transaction: %v", err)
	}
	if err := repo.Create(reorgTrigger); err != nil {
		t.Fatalf("duplicate canonical replacement transaction: %v", err)
	}

	var correctedTx models.Transaction
	if err := db.WithContext(ctx).First(&correctedTx, eq("id", oldOne.ID)).Error; err != nil {
		t.Fatalf("load corrected transaction: %v", err)
	}
	if correctedTx.Status != models.TransactionStatusReorged || correctedTx.EventType != constants.WebhookEventTransactionReorged {
		t.Fatalf("corrected transaction status/event = %q/%q", correctedTx.Status, correctedTx.EventType)
	}
	if correctedTx.OriginalEventID != oldOne.UniqueHash+":"+constants.WebhookEventNativeTransfer || correctedTx.OriginalResourceID != oldOne.ID.String() || correctedTx.CorrectionReason == "" {
		t.Fatalf("correction reference fields = %#v", correctedTx)
	}
	if correctedTx.WebhookSentAt != nil || correctedTx.WebhookAttempts != 0 || correctedTx.WebhookLastError != "" || correctedTx.WebhookLockedUntil != nil {
		t.Fatalf("transaction webhook retry fields not reset: %#v", correctedTx)
	}

	var correctedFact models.ChainFact
	if err := db.WithContext(ctx).First(&correctedFact, eq("event_id", fact.EventID)).Error; err != nil {
		t.Fatalf("load corrected chain fact: %v", err)
	}
	if correctedFact.Status != models.ChainFactStatusReorged || correctedFact.ReorgedAt == nil || correctedFact.CorrectionReason == "" {
		t.Fatalf("chain fact correction state = %#v", correctedFact)
	}

	var correctedDeposit models.Deposit
	if err := db.WithContext(ctx).First(&correctedDeposit, eq("id", deposit.ID)).Error; err != nil {
		t.Fatalf("load corrected deposit: %v", err)
	}
	if correctedDeposit.Status != models.DepositStatusReorged || correctedDeposit.ReorgedAt == nil || correctedDeposit.CorrectionReason == "" {
		t.Fatalf("deposit correction state = %#v", correctedDeposit)
	}

	requireLedgerCount(t, db, 2, clause.And(eq("entry_type", models.LedgerEntryTypeReorgReversal), eq("transaction_unique_hash", oldOne.UniqueHash)))
	requireLedgerCount(t, db, 2, clause.And(eq("transaction_unique_hash", oldOne.UniqueHash), eq("status", models.LedgerStatusPosted), eq("entry_type", models.LedgerEntryTypeDepositAvailable)))

	var correctedSession models.PaymentSession
	if err := db.WithContext(ctx).First(&correctedSession, eq("id", session.ID)).Error; err != nil {
		t.Fatalf("load corrected payment session: %v", err)
	}
	if correctedSession.Status != models.PaymentStatusFailed || correctedSession.WebhookEvent != constants.WebhookEventPaymentFailed || correctedSession.PaidAt != nil || correctedSession.ConfirmedAt != nil {
		t.Fatalf("payment correction state = %#v", correctedSession)
	}
	if correctedSession.WebhookSentAt != nil || correctedSession.WebhookAttempts != 0 || correctedSession.WebhookLastError != "" {
		t.Fatalf("payment webhook retry fields not reset: %#v", correctedSession)
	}

	var blockedSweep models.SweepJob
	if err := db.WithContext(ctx).First(&blockedSweep, eq("id", deadLetterCandidate.ID)).Error; err != nil {
		t.Fatalf("load blocked sweep: %v", err)
	}
	if blockedSweep.Status != models.SweepJobStatusDeadLetter || blockedSweep.NextRunAt != nil || blockedSweep.LockedUntil != nil {
		t.Fatalf("blocked sweep state = %#v", blockedSweep)
	}
	var alreadySucceeded models.SweepJob
	if err := db.WithContext(ctx).First(&alreadySucceeded, eq("id", succeededSweep.ID)).Error; err != nil {
		t.Fatalf("load succeeded sweep: %v", err)
	}
	if alreadySucceeded.Status != models.SweepJobStatusDeadLetter ||
		alreadySucceeded.SweepTxHash != "0xsweep" ||
		alreadySucceeded.FailureCategory != models.SweepFailureCategoryBroadcastUncertain ||
		alreadySucceeded.OperatorAction != models.SweepOperatorActionReconcileBroadcast ||
		alreadySucceeded.NextRunAt != nil || alreadySucceeded.LockedUntil != nil {
		t.Fatalf("succeeded sweep should route to reconciliation without blind retry: %#v", alreadySucceeded)
	}
	requireTransactionRepoCount(t, db, &models.MoneyEventOutbox{}, 1, eq("event_id", deadLetterCandidate.ID.String()+":"+constants.WebhookEventSweepDeadLetteredV1))
	requireTransactionRepoCount(t, db, &models.MoneyEventOutbox{}, 1, eq("event_id", succeededSweep.ID.String()+":"+constants.WebhookEventSweepDeadLetteredV1))

	reason := transactionReorgReason("reorg_detected", constants.Ethereum, "100")
	requireTransactionRepoCount(t, db, &models.ReconciliationJob{}, 1, clause.And(eq("chain_id", constants.Ethereum), eq("from_block", int64(100)), eq("to_block", int64(100)), eq("reason", reason)))
	requireLedgerCount(t, db, 2, clause.And(eq("entry_type", models.LedgerEntryTypeReorgReversal), eq("transaction_unique_hash", oldOne.UniqueHash)))

	var correctedBlock models.Block
	if err := db.WithContext(ctx).First(&correctedBlock, eq("hash", oldBlock.Hash)).Error; err != nil {
		t.Fatalf("load corrected old block: %v", err)
	}
	if correctedBlock.Canonical || correctedBlock.Status != models.BlockStatusReorged || correctedBlock.ReorgedAt == nil || correctedBlock.SupersededByHash != "0xnew-block" {
		t.Fatalf("old block correction state = %#v", correctedBlock)
	}
	var canonicalBlock models.Block
	if err := db.WithContext(ctx).First(&canonicalBlock, eq("hash", "0xnew-block")).Error; err != nil {
		t.Fatalf("load new canonical block: %v", err)
	}
	if !canonicalBlock.Canonical || canonicalBlock.Status != models.BlockStatusCanonical || canonicalBlock.ReorgedAt != nil || canonicalBlock.Number != 100 {
		t.Fatalf("new canonical block state = %#v", canonicalBlock)
	}

	pending, err := repo.ListPendingWebhooks(ctx, 10)
	if err != nil {
		t.Fatalf("list pending webhook corrections: %v", err)
	}
	if len(pending) != 2 {
		t.Fatalf("pending reorg webhooks = %d, want 2 rows=%#v", len(pending), pending)
	}
	for _, row := range pending {
		if row.Status != models.TransactionStatusReorged || row.EventType != constants.WebhookEventTransactionReorged || row.OriginalEventID == "" || row.CorrectionReason == "" {
			t.Fatalf("pending correction webhook row = %#v", row)
		}
	}
	locked, err := repo.ListPendingWebhooks(ctx, 10)
	if err != nil {
		t.Fatalf("list locked webhook corrections: %v", err)
	}
	if len(locked) != 0 {
		t.Fatalf("locked correction webhooks returned again: %#v", locked)
	}
}

func TestTransactionRepoSameHeightCanonicalReplacementReorgsOldTransactionAndOrphanFact(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(
		&models.Block{},
		&models.Transaction{},
		&models.ChainFact{},
		&models.Deposit{},
		&models.LedgerEntry{},
		&models.PaymentSession{},
		&models.PaymentDepositAllocation{},
		&models.SweepJob{},
		&models.ReconciliationJob{},
	); err != nil {
		t.Fatalf("automigrate same-height replacement models: %v", err)
	}

	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	oldBlock := models.Block{
		ID:         uuid.New(),
		ChainID:    constants.Ethereum,
		Number:     100,
		Hash:       "0xold-same-height-block",
		ParentHash: "0xshared-parent",
		Processed:  true,
		Canonical:  true,
		Status:     models.BlockStatusCanonical,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if err := db.WithContext(ctx).Create(&oldBlock).Error; err != nil {
		t.Fatalf("seed old canonical block: %v", err)
	}

	oldTx := transactionReorgTestTx(
		uuid.New(),
		uuid.New(),
		uuid.New(),
		"1-0xold-same-height-tx-0",
		"0xold-same-height-tx",
		"0xwallet",
		now,
	)
	oldTx.BlockHash = oldBlock.Hash
	if err := db.WithContext(ctx).Create(&oldTx).Error; err != nil {
		t.Fatalf("seed old-block transaction: %v", err)
	}

	orphanFactSource := oldTx
	orphanFactSource.Hash = "0xorphan-chain-fact-tx"
	orphanFactSource.UniqueHash = "1-0xorphan-chain-fact-tx-7"
	orphanLogIndex := "7"
	orphanFactSource.LogIndex = &orphanLogIndex
	orphanFact := transactionReorgTestChainFact(orphanFactSource, "0xwallet", now)
	if err := db.WithContext(ctx).Create(&orphanFact).Error; err != nil {
		t.Fatalf("seed old-block orphan chain fact: %v", err)
	}
	var orphanTransactionCount int64
	if err := db.WithContext(ctx).
		Model(&models.Transaction{}).
		Where(clause.And(eq("chain_id", orphanFact.ChainID), eq("hash", orphanFact.TxHash))).
		Count(&orphanTransactionCount).Error; err != nil {
		t.Fatalf("count orphan fact transactions: %v", err)
	}
	if orphanTransactionCount != 0 {
		t.Fatalf("orphan chain fact unexpectedly has %d transaction rows", orphanTransactionCount)
	}

	replacementHash := "0xreplacement-same-height-block"
	repo := NewTransactionRepo(db)
	if err := repo.ObserveScannedBlock(ctx, constants.Ethereum, oldBlock.Number, replacementHash, oldBlock.ParentHash); err != nil {
		t.Fatalf("observe same-height canonical replacement: %v", err)
	}

	var replacementTransactionCount int64
	if err := db.WithContext(ctx).
		Model(&models.Transaction{}).
		Where(clause.And(eq("chain_id", constants.Ethereum), eq("block_hash", replacementHash))).
		Count(&replacementTransactionCount).Error; err != nil {
		t.Fatalf("count replacement-block transactions: %v", err)
	}
	if replacementTransactionCount != 0 {
		t.Fatalf("replacement block unexpectedly has %d transaction rows", replacementTransactionCount)
	}

	var correctedTx models.Transaction
	if err := db.WithContext(ctx).First(&correctedTx, eq("id", oldTx.ID)).Error; err != nil {
		t.Fatalf("load corrected old transaction: %v", err)
	}
	expectedReason := transactionReorgReason("reorg_detected", constants.Ethereum, "100")
	if correctedTx.Status != models.TransactionStatusReorged || correctedTx.EventType != constants.WebhookEventTransactionReorged || correctedTx.ReorgedAt == nil {
		t.Fatalf("old transaction was not reorged by block replacement: %#v", correctedTx)
	}
	if correctedTx.CorrectionReason != expectedReason {
		t.Fatalf("old transaction correction reason = %q, want %q", correctedTx.CorrectionReason, expectedReason)
	}

	var correctedFact models.ChainFact
	if err := db.WithContext(ctx).First(&correctedFact, eq("id", orphanFact.ID)).Error; err != nil {
		t.Fatalf("load corrected orphan chain fact: %v", err)
	}
	if correctedFact.Status != models.ChainFactStatusReorged || correctedFact.ReorgedAt == nil || correctedFact.CorrectionReason != expectedReason {
		t.Fatalf("orphan chain fact was not reorged by block replacement: %#v", correctedFact)
	}

	var correctedOldBlock models.Block
	if err := db.WithContext(ctx).First(&correctedOldBlock, eq("id", oldBlock.ID)).Error; err != nil {
		t.Fatalf("load replaced canonical block: %v", err)
	}
	if correctedOldBlock.Canonical || correctedOldBlock.Status != models.BlockStatusReorged || correctedOldBlock.ReorgedAt == nil || correctedOldBlock.SupersededByHash != replacementHash {
		t.Fatalf("old canonical block replacement state = %#v", correctedOldBlock)
	}
	var replacementBlock models.Block
	if err := db.WithContext(ctx).First(&replacementBlock, clause.And(eq("chain_id", constants.Ethereum), eq("hash", replacementHash))).Error; err != nil {
		t.Fatalf("load replacement canonical block: %v", err)
	}
	if !replacementBlock.Canonical || replacementBlock.Status != models.BlockStatusCanonical || replacementBlock.Number != oldBlock.Number {
		t.Fatalf("replacement canonical block state = %#v", replacementBlock)
	}
}

func TestTransactionRepoAuthoritativeObservationRepairsTransactionsAfterBlockRowsAlreadyDeduplicated(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(
		&models.Block{}, &models.Transaction{}, &models.ChainFact{}, &models.Deposit{},
		&models.LedgerEntry{}, &models.PaymentSession{}, &models.PaymentDepositAllocation{},
		&models.SweepJob{}, &models.ReconciliationJob{},
	); err != nil {
		t.Fatalf("automigrate deduplicated block repair models: %v", err)
	}
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	const height int64 = 222
	providerHash := "0xprovider-canonical"
	discardedBlock := models.Block{
		ID: uuid.New(), ChainID: constants.Ethereum, Number: height, Hash: "0xdiscarded-duplicate",
		ParentHash: "0xparent", Processed: true, Canonical: true, Status: models.BlockStatusReorged,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := db.Create(&discardedBlock).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&models.Block{}).Where(eq("id", discardedBlock.ID)).Update("canonical", false).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&models.Block{
		ID: uuid.New(), ChainID: constants.Ethereum, Number: height, Hash: providerHash,
		ParentHash: "0xparent", Processed: true, Canonical: true, Status: models.BlockStatusCanonical,
		CreatedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatal(err)
	}
	orphan := transactionReorgTestTx(uuid.New(), uuid.New(), uuid.New(), "1-0xlegacy-duplicate-0", "0xlegacy-duplicate", "0xwallet", now)
	orphan.BlockNumber = strconv.FormatInt(height, 10)
	orphan.BlockHash = "0xdiscarded-duplicate"
	if err := db.Create(&orphan).Error; err != nil {
		t.Fatal(err)
	}

	if err := NewTransactionRepo(db).ObserveCanonicalBlock(ctx, constants.Ethereum, height, providerHash, "0xparent"); err != nil {
		t.Fatalf("observe already-deduplicated canonical block: %v", err)
	}
	var repaired models.Transaction
	if err := db.First(&repaired, eq("id", orphan.ID)).Error; err != nil {
		t.Fatal(err)
	}
	if repaired.Status != models.TransactionStatusReorged || repaired.ReorgedAt == nil {
		t.Fatalf("discarded duplicate transaction was not repaired: %#v", repaired)
	}
}

func TestTransactionRepoParentHashMismatchReorgsCanonicalBlockRange(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(
		&models.Block{},
		&models.Transaction{},
		&models.ChainFact{},
		&models.Deposit{},
		&models.LedgerEntry{},
		&models.PaymentSession{},
		&models.PaymentDepositAllocation{},
		&models.SweepJob{},
		&models.ReconciliationJob{},
	); err != nil {
		t.Fatalf("automigrate parent reorg models: %v", err)
	}

	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	merchantID := uuid.New()
	domainID := uuid.New()
	walletID := uuid.New()
	parentBlock := models.Block{
		ID:         uuid.New(),
		ChainID:    constants.Ethereum,
		Number:     100,
		Hash:       "0xold-parent",
		ParentHash: "0xgrandparent",
		Processed:  true,
		Canonical:  true,
		Status:     models.BlockStatusCanonical,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	childBlock := models.Block{
		ID:         uuid.New(),
		ChainID:    constants.Ethereum,
		Number:     101,
		Hash:       "0xold-child",
		ParentHash: parentBlock.Hash,
		Processed:  true,
		Canonical:  true,
		Status:     models.BlockStatusCanonical,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if err := db.WithContext(ctx).Create(&[]models.Block{parentBlock, childBlock}).Error; err != nil {
		t.Fatalf("seed canonical block range: %v", err)
	}

	parentTx := transactionReorgTestTx(merchantID, domainID, walletID, "1-0xold-parent-tx-0", "0xold-parent-tx", "0xwallet", now)
	parentTx.BlockHash = parentBlock.Hash
	childTx := transactionReorgTestTx(merchantID, domainID, walletID, "1-0xold-child-tx-0", "0xold-child-tx", "0xwallet", now)
	childTx.BlockNumber = "101"
	childTx.BlockHash = childBlock.Hash
	if err := db.WithContext(ctx).Create(&[]models.Transaction{parentTx, childTx}).Error; err != nil {
		t.Fatalf("seed canonical range transactions: %v", err)
	}

	repo := NewTransactionRepo(db)
	trigger := types.TransactionParam{
		Context:    ctx,
		ChainID:    constants.Ethereum,
		Hash:       helpers.StrPtr("0xnew-child-tx"),
		Block:      helpers.StrPtr("101"),
		BlockHash:  helpers.StrPtr("0xnew-child"),
		ParentHash: helpers.StrPtr("0xnew-parent"),
		From:       helpers.StrPtr("0xsender"),
		To:         helpers.StrPtr("0xwallet"),
		Symbol:     helpers.StrPtr("ETH"),
		Decimals:   18,
		Amount:     helpers.StrPtr("100"),
		LogIndex:   helpers.StrPtr("0"),
	}
	if err := repo.Create(trigger); err != nil {
		t.Fatalf("create transaction on mismatched parent: %v", err)
	}
	if err := repo.Create(trigger); err != nil {
		t.Fatalf("duplicate mismatched parent transaction: %v", err)
	}

	for _, oldTx := range []models.Transaction{parentTx, childTx} {
		var corrected models.Transaction
		if err := db.WithContext(ctx).First(&corrected, eq("id", oldTx.ID)).Error; err != nil {
			t.Fatalf("load corrected tx %s: %v", oldTx.UniqueHash, err)
		}
		if corrected.Status != models.TransactionStatusReorged || corrected.EventType != constants.WebhookEventTransactionReorged || corrected.ReorgedAt == nil {
			t.Fatalf("corrected parent-range tx = %#v", corrected)
		}
		if !strings.HasPrefix(corrected.CorrectionReason, "parent_mismatch:") {
			t.Fatalf("correction reason = %q, want parent_mismatch prefix", corrected.CorrectionReason)
		}
	}

	for _, oldBlock := range []models.Block{parentBlock, childBlock} {
		var correctedBlock models.Block
		if err := db.WithContext(ctx).First(&correctedBlock, eq("id", oldBlock.ID)).Error; err != nil {
			t.Fatalf("load corrected block %s: %v", oldBlock.Hash, err)
		}
		if correctedBlock.Canonical || correctedBlock.Status != models.BlockStatusReorged || correctedBlock.ReorgedAt == nil || correctedBlock.SupersededByHash != "0xnew-parent" {
			t.Fatalf("corrected parent-range block = %#v", correctedBlock)
		}
	}
	var newBlock models.Block
	if err := db.WithContext(ctx).First(&newBlock, eq("hash", "0xnew-child")).Error; err != nil {
		t.Fatalf("load new child block: %v", err)
	}
	if !newBlock.Canonical || newBlock.Status != models.BlockStatusCanonical || newBlock.ParentHash != "0xnew-parent" || newBlock.Number != 101 {
		t.Fatalf("new child canonical block = %#v", newBlock)
	}

	reason := transactionReorgReason("parent_mismatch", constants.Ethereum, "100")
	requireTransactionRepoCount(t, db, &models.ReconciliationJob{}, 1, clause.And(eq("chain_id", constants.Ethereum), eq("from_block", int64(100)), eq("to_block", int64(101)), eq("reason", reason)))
}

func TestTransactionRepoConcurrentObserversLeaveOneCanonicalBlockPerHeight(t *testing.T) {
	db := openRepositoryTestDB(t)
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(8)
	}
	if err := db.AutoMigrate(&models.Block{}, &models.ChainFact{}, &models.Transaction{}); err != nil {
		t.Fatalf("automigrate canonical observer models: %v", err)
	}
	repo := NewTransactionRepo(db)
	ctx := context.Background()
	const height int64 = 777
	hashes := []string{"0xcanonical-a", "0xcanonical-b"}
	start := make(chan struct{})
	errs := make(chan error, len(hashes))
	var wg sync.WaitGroup
	for _, hash := range hashes {
		hash := hash
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs <- repo.ObserveCanonicalBlock(ctx, constants.Ethereum, height, hash, "0xparent")
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent canonical observer: %v", err)
		}
	}
	var canonical []models.Block
	if err := db.Where(clause.And(eq("chain_id", constants.Ethereum), eq("number", height), eq("canonical", true))).Find(&canonical).Error; err != nil {
		t.Fatal(err)
	}
	if len(canonical) != 1 {
		t.Fatalf("canonical rows = %#v, want exactly one", canonical)
	}
}

func TestTransactionRepoMarkFinalityPersistsDetectedEventInSameTransaction(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(&models.Transaction{}); err != nil {
		t.Fatalf("automigrate transaction: %v", err)
	}
	merchantID := uuid.New()
	domainID := uuid.New()
	walletID := uuid.New()
	logIndex := "log:1"
	txModel := models.Transaction{
		ID:                    uuid.New(),
		ChainID:               constants.Ethereum,
		Hash:                  "0xdetected",
		LogIndex:              &logIndex,
		BlockNumber:           "123",
		BlockHash:             "0xblock",
		Symbol:                "ETH",
		Decimals:              18,
		FromAddress:           "0xfrom",
		ToAddress:             "0xto",
		Amount:                "100",
		UniqueHash:            "1-0xdetected-log:1",
		Status:                models.TransactionStatusPendingConfirmation,
		EventType:             constants.WebhookEventNativeTransfer,
		WalletID:              &walletID,
		MerchantID:            &merchantID,
		DomainID:              &domainID,
		ConfirmationsRequired: 12,
		CreatedAt:             time.Now().UTC(),
	}
	if err := db.Create(&txModel).Error; err != nil {
		t.Fatal(err)
	}
	repo := NewTransactionRepo(db)
	finalized, err := repo.MarkFinality(context.Background(), txModel.UniqueHash, 12, 12, true)
	if err != nil {
		t.Fatal(err)
	}
	eventID := webhooksvc.TransactionEventID(*finalized)
	requireTransactionRepoCount(t, db, &models.MoneyEventOutbox{}, 1, eq("event_id", eventID))
	if _, err := repo.MarkFinality(context.Background(), txModel.UniqueHash, 13, 12, true); err != nil {
		t.Fatal(err)
	}
	requireTransactionRepoCount(t, db, &models.MoneyEventOutbox{}, 1, eq("event_id", eventID))
}

func TestTransactionRepoMarkFinalityCanonicalizesUnknownHistoricalEventType(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(&models.Transaction{}); err != nil {
		t.Fatalf("automigrate transaction: %v", err)
	}
	merchantID := uuid.New()
	domainID := uuid.New()
	walletID := uuid.New()
	logIndex := "log:7"
	txModel := models.Transaction{
		ID: uuid.New(), ChainID: constants.Ethereum, Hash: "0xhistorical", LogIndex: &logIndex,
		BlockNumber: "124", BlockHash: "0xblock", Symbol: "ETH", Decimals: 18,
		FromAddress: "0xfrom", ToAddress: "0xto", Amount: "100",
		UniqueHash: "1-0xhistorical-log:7", Status: models.TransactionStatusPendingConfirmation,
		EventType: "merchant_specific_legacy_event", WalletID: &walletID, MerchantID: &merchantID,
		DomainID: &domainID, ConfirmationsRequired: 12, CreatedAt: time.Now().UTC(),
	}
	if err := db.Create(&txModel).Error; err != nil {
		t.Fatal(err)
	}
	finalized, err := NewTransactionRepo(db).MarkFinality(context.Background(), txModel.UniqueHash, 12, 12, true)
	if err != nil {
		t.Fatal(err)
	}
	var event models.MoneyEventOutbox
	if err := db.First(&event, clause.And(eq("aggregate_type", "transaction"), eq("aggregate_id", finalized.ID.String()))).Error; err != nil {
		t.Fatal(err)
	}
	if event.EventType != constants.WebhookEventTransactionDetected {
		t.Fatalf("event type = %q", event.EventType)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(event.PayloadJSON), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["source_event_type"] != txModel.EventType {
		t.Fatalf("source event type = %#v", payload["source_event_type"])
	}
}

func transactionReorgTestTx(merchantID, domainID, walletID uuid.UUID, uniqueHash, hash, toAddress string, now time.Time) models.Transaction {
	logIndex := "0"
	finalizedAt := now.Add(-time.Minute)
	return models.Transaction{
		ID:                    uuid.New(),
		ChainID:               constants.Ethereum,
		UniqueHash:            uniqueHash,
		Hash:                  hash,
		LogIndex:              &logIndex,
		BlockNumber:           "100",
		BlockHash:             "0xold-block",
		Symbol:                "ETH",
		Decimals:              18,
		FromAddress:           "0xsender",
		ToAddress:             toAddress,
		Amount:                "100",
		Status:                models.TransactionStatusConfirmed,
		Confirmations:         12,
		ConfirmationsRequired: 12,
		FinalizedAt:           &finalizedAt,
		EventType:             constants.WebhookEventNativeTransfer,
		WalletID:              &walletID,
		MerchantID:            &merchantID,
		DomainID:              &domainID,
		ProductID:             "checkout:reorg",
		UserID:                "user-reorg",
		WebhookSentAt:         &finalizedAt,
		WebhookAttempts:       4,
		WebhookLastError:      "previous transaction webhook error",
		WebhookLockedUntil:    &finalizedAt,
		CreatedAt:             now,
		UpdatedAt:             now,
	}
}

func transactionReorgTestChainFact(txModel models.Transaction, observedAddress string, now time.Time) models.ChainFact {
	logIndex := ""
	if txModel.LogIndex != nil {
		logIndex = *txModel.LogIndex
	}
	return models.ChainFact{
		ID:                    uuid.New(),
		EventID:               ChainFactEventID(txModel.ChainID, txModel.Hash, logIndex),
		ChainID:               txModel.ChainID,
		BlockNumber:           100,
		BlockHash:             txModel.BlockHash,
		TxHash:                txModel.Hash,
		LogIndex:              logIndex,
		ObservedAddress:       observedAddress,
		Direction:             models.ChainFactDirectionTo,
		Symbol:                txModel.Symbol,
		Decimals:              txModel.Decimals,
		AmountRaw:             txModel.Amount,
		Confirmations:         txModel.Confirmations,
		ConfirmationsRequired: txModel.ConfirmationsRequired,
		Finalized:             true,
		Status:                models.ChainFactStatusObserved,
		SourceEventType:       txModel.EventType,
		RawMetadataJSON:       `{}`,
		CreatedAt:             now,
		UpdatedAt:             now,
	}
}

func transactionReorgTestDeposit(fact models.ChainFact, uniqueHash string, merchantID, domainID, walletID uuid.UUID, productID, userID string, now time.Time) models.Deposit {
	return models.Deposit{
		ID:                    uuid.New(),
		ChainFactID:           fact.ID,
		ChainFactEventID:      fact.EventID,
		Status:                models.DepositStatusFinalized,
		WalletID:              &walletID,
		MerchantID:            &merchantID,
		DomainID:              &domainID,
		ProductID:             productID,
		UserID:                userID,
		ChainID:               fact.ChainID,
		BlockNumber:           fact.BlockNumber,
		BlockHash:             fact.BlockHash,
		TxHash:                fact.TxHash,
		LogIndex:              fact.LogIndex,
		ObservedAddress:       fact.ObservedAddress,
		Direction:             fact.Direction,
		Token:                 fact.Token,
		Symbol:                fact.Symbol,
		Decimals:              fact.Decimals,
		AmountRaw:             fact.AmountRaw,
		Confirmations:         fact.Confirmations,
		ConfirmationsRequired: fact.ConfirmationsRequired,
		TransactionUniqueHash: uniqueHash,
		SourceEventType:       fact.SourceEventType,
		DetectedAt:            now.Add(-2 * time.Minute),
		FinalizedAt:           &now,
		CreatedAt:             now,
		UpdatedAt:             now,
	}
}

func requireTransactionRepoCount(t *testing.T, db *gorm.DB, model any, want int64, filter clause.Expression) {
	t.Helper()
	var count int64
	if err := db.Model(model).Where(filter).Count(&count).Error; err != nil {
		t.Fatalf("count %T: %v", model, err)
	}
	if count != want {
		t.Fatalf("count %T filter=%v = %d, want %d", model, filter, count, want)
	}
}

func TestScannedUnrelatedBlocksDoNotGrowArchive(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(&models.Block{}, &models.Transaction{}, &models.ChainFact{}, &models.Deposit{}); err != nil {
		t.Fatal(err)
	}
	repo := NewTransactionRepo(db)
	ctx := context.Background()
	for height := int64(1); height <= 100; height++ {
		if err := repo.ObserveScannedBlock(ctx, constants.Ethereum, height, fmt.Sprintf("block-%d", height), fmt.Sprintf("block-%d", height-1)); err != nil {
			t.Fatal(err)
		}
	}
	for _, model := range []any{&models.Block{}, &models.Transaction{}, &models.ChainFact{}, &models.Deposit{}} {
		var count int64
		if err := db.Model(model).Count(&count).Error; err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("unrelated scan persisted %d rows in %T", count, model)
		}
	}
	if err := repo.EnsureOwnedBlock(ctx, constants.Ethereum, 101, "owned-block", "block-100"); err != nil {
		t.Fatal(err)
	}
	if err := repo.ObserveScannedBlock(ctx, constants.Ethereum, 102, "block-102", "owned-block"); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := db.Model(&models.Block{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("want only owned block evidence, got %d", count)
	}
}

func TestOwnedBlockDelayedEventCannotReplaceCanonicalEvidence(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(&models.Block{}); err != nil {
		t.Fatal(err)
	}
	repo := NewTransactionRepo(db)
	ctx := context.Background()
	if err := repo.EnsureOwnedBlock(ctx, constants.Ethereum, 100, "canonical", "parent"); err != nil {
		t.Fatal(err)
	}
	if err := repo.EnsureOwnedBlock(ctx, constants.Ethereum, 100, "stale", "old-parent"); err != nil {
		t.Fatal(err)
	}
	var blocks []models.Block
	if err := db.Find(&blocks).Error; err != nil {
		t.Fatal(err)
	}
	if len(blocks) != 1 || blocks[0].Hash != "canonical" {
		t.Fatalf("delayed event changed evidence: %+v", blocks)
	}
}

func TestTransactionDepositSummariesAreExactScopedAndGrouped(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(&models.Transaction{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	repo := NewTransactionRepo(db)
	merchantID, domainID, walletID := uuid.New(), uuid.New(), uuid.New()
	now := time.Now().UTC().Truncate(time.Microsecond)
	var rows []models.Transaction
	for i, amount := range []string{"100000000000000000000000000000001", "0002", "3", "0", "0000", "-1", "1.25", "invalid", "5", "6", "7"} {
		key := fmt.Sprintf("summary-%d", i)
		row := transactionReorgTestTx(merchantID, domainID, walletID, key, key, "wallet", now.Add(time.Duration(i)*time.Second))
		row.Amount = amount
		row.UserID = "alice"
		rows = append(rows, row)
	}
	rows[2].UserID = "bob"
	rows[8].Status = models.TransactionStatusReorged
	rows[9].WalletID = nil
	otherMerchant, otherDomain, otherWallet := uuid.New(), uuid.New(), uuid.New()
	rows[10].MerchantID, rows[10].DomainID, rows[10].WalletID = &otherMerchant, &otherDomain, &otherWallet
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	const sum = "100000000000000000000000000000006"
	totals, err := repo.MerchantDepositSummary(ctx, merchantID)
	if err != nil || len(totals) != 1 || totals[0].AmountRaw != sum || totals[0].TransactionCount != 3 || totals[0].UserCount != 2 {
		t.Fatalf("merchant summary = %#v, %v", totals, err)
	}
	if totals[0].FirstDepositAt == nil || !totals[0].FirstDepositAt.Equal(now) || totals[0].LastDepositAt == nil || !totals[0].LastDepositAt.Equal(now.Add(2*time.Second)) {
		t.Fatalf("unexpected timestamp range: %#v", totals[0])
	}
	grouped, symbol, domain, merchant := true, "eTh", domainID.String(), merchantID.String()
	params := types.DepositSummaryParams{Context: ctx, DomainID: &domain, MerchantID: &merchant, Symbol: &symbol, GroupByUser: &grouped}
	users, err := repo.DomainDepositSummary(params)
	if err != nil || len(users) != 2 || users[0].DomainID != domainID || users[0].UserID != "alice" || users[0].AmountRaw != "100000000000000000000000000000003" || users[1].UserID != "bob" || users[1].AmountRaw != "3" {
		t.Fatalf("grouped summary = %#v, %v", users, err)
	}
	merchant = otherMerchant.String()
	if result, err := repo.DomainDepositSummary(params); err != nil || len(result) != 0 {
		t.Fatalf("mismatched tenant received summary = %#v, %v", result, err)
	}
	wallets, err := repo.AllWalletDeposits(ctx)
	if err != nil || len(wallets) != 2 {
		t.Fatalf("wallet summary = %#v, %v", wallets, err)
	}
	for _, balance := range wallets {
		if balance.WalletID == walletID && (balance.Deposited != sum || balance.TxCount != 3) {
			t.Fatalf("unexpected wallet amount: %#v", balance)
		}
	}
}
