package repositories

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"core/constants"
	"core/models"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func seedRefundPayment(t *testing.T, db *gorm.DB, session *models.PaymentSession) {
	t.Helper()
	if err := db.AutoMigrate(&models.PaymentSession{}); err != nil {
		t.Fatal(err)
	}
	session.Status = models.PaymentStatusPaid
	session.ExpectedAmountRaw = "100"
	session.MatchedAmountRaw = "100"
	session.SessionToken = uuid.NewString()
	session.OrderID = uuid.NewString()
	if err := db.Create(session).Error; err != nil {
		t.Fatal(err)
	}
}

func refundTestPayment(t *testing.T, db *gorm.DB) (models.PaymentSession, *LedgerRepo) {
	t.Helper()
	if err := db.AutoMigrate(&models.Merchant{}, &models.Domain{}, &models.Wallet{}, &models.Refund{}, &models.LedgerEntry{}); err != nil {
		t.Fatal(err)
	}
	merchantID, domainID, walletID := seedWithdrawalOwner(t, db)
	chainID := constants.Ethereum
	session := models.PaymentSession{ID: uuid.New(), MerchantID: merchantID, DomainID: domainID, WalletID: walletID,
		SelectedChainID: &chainID, SelectedSymbol: "ETH", SelectedDecimals: 18}
	seedRefundPayment(t, db, &session)
	ledger := NewLedgerRepo(db)
	// Other payments supply more than the current checkout's refundable amount.
	deposit := ledgerTestTransaction(merchantID, domainID, walletID, uuid.NewString(), "1000")
	if err := ledger.PostStandaloneDepositAvailable(context.Background(), deposit); err != nil {
		t.Fatal(err)
	}
	return session, ledger
}

func refundForPayment(session models.PaymentSession, amount string) *models.Refund {
	return &models.Refund{ID: uuid.New(), MerchantID: session.MerchantID, DomainID: session.DomainID,
		PaymentID: session.ID, AmountRaw: amount, IdempotencyKey: uuid.NewString()}
}

func TestConcurrentRefundsUsePaymentLimitAcrossDistinctRequests(t *testing.T) {
	db := openRepositoryTestDB(t)
	session, ledger := refundTestPayment(t, db)
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(8)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	repo := NewRefundRepo(db)
	start := make(chan struct{})
	errs := make(chan error, 8)
	for range 8 {
		go func() {
			refund := refundForPayment(session, "30")
			<-start
			errs <- repo.CreateWithHold(ctx, refund, session, ledger)
		}()
	}
	close(start)
	success, denied := 0, 0
	for range 8 {
		switch err := <-errs; {
		case err == nil:
			success++
		case errors.Is(err, ErrRefundLimitExceeded):
			denied++
		default:
			t.Errorf("unexpected refund error: %v", err)
		}
	}
	if success != 3 || denied != 5 {
		t.Fatalf("success=%d denied=%d", success, denied)
	}
	requireRecordCount(t, db, &models.Refund{}, eq("payment_id", session.ID), 3)
	requireLedgerCount(t, db, 6, eq("entry_type", models.LedgerEntryTypeRefundHold))
	requireRecordCount(t, db, &models.MoneyEventOutbox{}, eq("event_type", constants.WebhookEventRefundRequestedV1), 3)
	if err := repo.CreateWithHold(ctx, refundForPayment(session, "10"), session, ledger); err != nil {
		t.Fatal(err)
	}
	if err := repo.CreateWithHold(ctx, refundForPayment(session, "1"), session, ledger); !errors.Is(err, ErrRefundLimitExceeded) {
		t.Fatalf("over-refund: %v", err)
	}
	total, err := repo.ActiveTotalRawByPayment(ctx, session.ID)
	if err != nil || total.String() != "100" {
		t.Fatalf("total=%v err=%v", total, err)
	}
}

func TestRefundLocksPersistedPaymentScopeAndStatus(t *testing.T) {
	db := openRepositoryTestDB(t)
	session, ledger := refundTestPayment(t, db)
	ctx := context.Background()
	repo := NewRefundRepo(db)
	_, _, foreignWalletID := seedWithdrawalOwner(t, db)
	otherChain := constants.Solana
	token := "0x123"
	for _, tc := range []struct {
		name   string
		change func(*models.PaymentSession, *models.Refund)
	}{
		{"wrong domain", func(s *models.PaymentSession, r *models.Refund) { s.DomainID = uuid.New(); r.DomainID = s.DomainID }},
		{"wrong merchant", func(s *models.PaymentSession, r *models.Refund) {
			s.MerchantID = uuid.New()
			r.MerchantID = s.MerchantID
		}},
		{"different payment", func(s *models.PaymentSession, r *models.Refund) { r.PaymentID = uuid.New() }},
		{"foreign wallet", func(s *models.PaymentSession, r *models.Refund) { r.WalletID = &foreignWalletID }},
		{"stale chain", func(s *models.PaymentSession, r *models.Refund) { s.SelectedChainID = &otherChain }},
		{"wrong token", func(s *models.PaymentSession, r *models.Refund) { r.Token = &token }},
		{"wrong decimals", func(s *models.PaymentSession, r *models.Refund) { r.Decimals = 6 }},
		{"wrong symbol", func(s *models.PaymentSession, r *models.Refund) { r.Symbol = "USDC" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := session
			refund := refundForPayment(session, "1")
			tc.change(&snapshot, refund)
			if err := repo.CreateWithHold(ctx, refund, snapshot, ledger); !errors.Is(err, ErrRefundPaymentInvalid) {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
	if err := repo.CreateWithHold(ctx, refundForPayment(session, "+10"), session, ledger); !errors.Is(err, ErrRefundAmountInvalid) {
		t.Fatalf("signed amount: %v", err)
	}
	refund := refundForPayment(session, "20")
	if err := repo.CreateWithHold(ctx, refund, session, ledger); err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&session).Update("status", models.PaymentStatusFailed).Error; err != nil {
		t.Fatal(err)
	}
	session.Status = models.PaymentStatusPaid // Original caller snapshot predates the reorg.
	if err := repo.CreateWithHold(ctx, refundForPayment(session, "1"), session, ledger); !errors.Is(err, ErrRefundPaymentInvalid) {
		t.Fatalf("stale payment accepted: %v", err)
	}
	if _, err := repo.ClaimPendingWithHold(ctx, refund.ID, "operator", session, ledger); !errors.Is(err, ErrRefundPaymentInvalid) {
		t.Fatalf("stale approval accepted: %v", err)
	}
	requireRecordCount(t, db, &models.Refund{}, eq("status", models.RefundStatusPending), 1)
	requireLedgerCount(t, db, 2, eq("entry_type", models.LedgerEntryTypeRefundHold))
}

func TestRefundTotalIncludesUnresolvedBroadcastUntilFinalFailure(t *testing.T) {
	db := openRepositoryTestDB(t)
	session, ledger := refundTestPayment(t, db)
	repo := NewRefundRepo(db)
	ctx := context.Background()
	uncertain := refundForPayment(session, "80")
	uncertain.Status = models.RefundStatusFailed
	uncertain.TxHash = "0xuncertain"
	if err := db.Create(uncertain).Error; err != nil {
		t.Fatal(err)
	}
	if err := repo.CreateWithHold(ctx, refundForPayment(session, "21"), session, ledger); !errors.Is(err, ErrRefundLimitExceeded) {
		t.Fatalf("second refund allowed before final failure: %v", err)
	}
	if err := db.Model(uncertain).Update("finalized_at", time.Now()).Error; err != nil {
		t.Fatal(err)
	}
	if err := repo.CreateWithHold(ctx, refundForPayment(session, "100"), session, ledger); err != nil {
		t.Fatal(err)
	}
}

func TestRefundRequiresMatchingConfirmedOriginalTransaction(t *testing.T) {
	db := openRepositoryTestDB(t)
	session, ledger := refundTestPayment(t, db)
	if err := db.AutoMigrate(&models.Transaction{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	repo := NewRefundRepo(db)
	deposit := ledgerTestTransaction(session.MerchantID, session.DomainID, session.WalletID, uuid.NewString(), "100")
	if err := db.Create(&deposit).Error; err != nil {
		t.Fatal(err)
	}
	session.TxUniqueHash = &deposit.UniqueHash
	if err := db.Model(&session).Update("tx_unique_hash", session.TxUniqueHash).Error; err != nil {
		t.Fatal(err)
	}
	refund := refundForPayment(session, "25")
	if err := repo.CreateWithHold(ctx, refund, session, ledger); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ClaimPendingWithHoldAndSource(ctx, refund.ID, "operator", session, models.Wallet{}, "0xwrong", ledger); !errors.Is(err, ErrRefundDestination) {
		t.Fatalf("incorrect refund destination accepted: %v", err)
	}
	if err := db.Model(&deposit).Update("status", models.TransactionStatusReorged).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ClaimPendingWithHoldAndSource(ctx, refund.ID, "operator", session, models.Wallet{}, deposit.FromAddress, ledger); !errors.Is(err, ErrRefundDestination) {
		t.Fatalf("reorged payment approved: %v", err)
	}
	requireRecordCount(t, db, &models.Refund{}, eq("status", models.RefundStatusPending), 1)
}

func TestAggregateRefundRequiresSingleVerifiedSender(t *testing.T) {
	db := openRepositoryTestDB(t)
	session, ledger := refundTestPayment(t, db)
	if err := db.AutoMigrate(&models.Transaction{}, &models.PaymentDepositAllocation{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&session).Update("settlement_policy", models.PaymentSettlementPolicyAggregate).Error; err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	repo := NewRefundRepo(db)
	first := ledgerTestTransaction(session.MerchantID, session.DomainID, session.WalletID, uuid.NewString(), "65")
	second := ledgerTestTransaction(session.MerchantID, session.DomainID, session.WalletID, uuid.NewString(), "35")
	first.FromAddress, second.FromAddress = "0xAbC", "0xdef"
	for _, deposit := range []models.Transaction{first, second} {
		if err := db.Create(&deposit).Error; err != nil {
			t.Fatal(err)
		}
		allocation := paymentDepositAllocationFromDecision(session.ID, deposit, nil, paymentMatchDecision{AllocationStatus: models.PaymentDepositAllocationStatusApplied}, time.Now())
		if err := db.Create(&allocation).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.CreateWithHold(ctx, refundForPayment(session, "70"), session, ledger); !errors.Is(err, ErrRefundDestination) {
		t.Fatalf("mixed senders accepted: %v", err)
	}
	requireLedgerCount(t, db, 0, eq("entry_type", models.LedgerEntryTypeRefundHold))
	if err := db.Model(&second).Update("from_address", "0xabc").Error; err != nil {
		t.Fatal(err)
	}
	refund := refundForPayment(session, "100")
	if err := repo.CreateWithHold(ctx, refund, session, ledger); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ClaimPendingWithHoldAndSource(ctx, refund.ID, "operator", session, models.Wallet{}, "0xwrong", ledger); !errors.Is(err, ErrRefundDestination) {
		t.Fatalf("incorrect destination approved: %v", err)
	}
	if _, err := repo.ClaimPendingWithHoldAndSource(ctx, refund.ID, "operator", session, models.Wallet{}, "0xabc", ledger); err != nil {
		t.Fatal(err)
	}
}

func TestRefundRepoHoldPathsRequireLedger(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(&models.Refund{}); err != nil {
		t.Fatalf("automigrate refunds: %v", err)
	}
	ctx := context.Background()
	merchantID := uuid.New()
	domainID := uuid.New()
	chainID := constants.Ethereum
	session := models.PaymentSession{
		ID:               uuid.New(),
		MerchantID:       merchantID,
		DomainID:         domainID,
		WalletID:         uuid.New(),
		SelectedChainID:  &chainID,
		SelectedSymbol:   "ETH",
		SelectedDecimals: 18,
	}
	refund := &models.Refund{
		ID:         uuid.New(),
		MerchantID: merchantID,
		DomainID:   domainID,
		PaymentID:  session.ID,
		AmountRaw:  "10",
		Status:     models.RefundStatusPending,
	}

	err := NewRefundRepo(db).CreateWithHold(ctx, refund, session, nil)
	if !errors.Is(err, ErrLedgerReservationRequired) {
		t.Fatalf("CreateWithHold err = %v, want ErrLedgerReservationRequired", err)
	}

	if err := db.WithContext(ctx).Create(refund).Error; err != nil {
		t.Fatalf("seed refund: %v", err)
	}
	_, err = NewRefundRepo(db).ClaimPendingWithHold(ctx, refund.ID, "admin@example.com", session, nil)
	if !errors.Is(err, ErrLedgerReservationRequired) {
		t.Fatalf("ClaimPendingWithHold err = %v, want ErrLedgerReservationRequired", err)
	}
}

func TestRefundRepoSumActiveAmountRawByMerchantSince(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(&models.Merchant{}, &models.Domain{}, &models.Wallet{}, &models.Refund{}); err != nil {
		t.Fatalf("automigrate refund tables: %v", err)
	}
	ctx := context.Background()
	merchantID, domainID, _ := seedWithdrawalOwner(t, db)
	otherMerchantID, otherDomainID, _ := seedWithdrawalOwner(t, db)
	now := time.Now().UTC()
	rows := []models.Refund{
		{ID: uuid.New(), MerchantID: merchantID, DomainID: domainID, PaymentID: uuid.New(), Chain: "ethereum", Symbol: "ETH", AmountRaw: "10", Status: models.RefundStatusPending, CreatedAt: now},
		{ID: uuid.New(), MerchantID: merchantID, DomainID: domainID, PaymentID: uuid.New(), Chain: "Ethereum", Symbol: "ETH", AmountRaw: "15", Status: models.RefundStatusProcessing, CreatedAt: now},
		{ID: uuid.New(), MerchantID: merchantID, DomainID: domainID, PaymentID: uuid.New(), Chain: "ethereum", Symbol: "ETH", AmountRaw: "50", Status: models.RefundStatusRejected, CreatedAt: now},
		{ID: uuid.New(), MerchantID: merchantID, DomainID: domainID, PaymentID: uuid.New(), Chain: "polygon", Symbol: "POL", AmountRaw: "20", Status: models.RefundStatusPending, CreatedAt: now},
		{ID: uuid.New(), MerchantID: merchantID, DomainID: domainID, PaymentID: uuid.New(), Chain: "ethereum", Symbol: "ETH", AmountRaw: "40", Status: models.RefundStatusPending, CreatedAt: now.Add(-48 * time.Hour)},
		{ID: uuid.New(), MerchantID: otherMerchantID, DomainID: otherDomainID, PaymentID: uuid.New(), Chain: "ethereum", Symbol: "ETH", AmountRaw: "60", Status: models.RefundStatusPending, CreatedAt: now},
	}
	if err := db.WithContext(ctx).Create(&rows).Error; err != nil {
		t.Fatalf("seed refunds: %v", err)
	}

	total, err := NewRefundRepo(db).SumActiveAmountRawByMerchantSince(ctx, merchantID, " ethereum ", nil, "ETH", now.Add(-24*time.Hour))
	if err != nil {
		t.Fatalf("sum refunds: %v", err)
	}
	if total.String() != "25" {
		t.Fatalf("refund active total = %s, want 25", total.String())
	}
}

func TestRefundRepoMarkFailedReleasesPreBroadcastHold(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(&models.Merchant{}, &models.Domain{}, &models.Wallet{}, &models.Refund{}, &models.LedgerEntry{}); err != nil {
		t.Fatalf("automigrate refund hold tables: %v", err)
	}
	ctx := context.Background()
	merchantID, domainID, walletID := seedWithdrawalOwner(t, db)
	chainID := constants.Ethereum
	prefix := "refund-pre-broadcast-failure-" + uuid.NewString()
	depositTx := ledgerTestTransaction(merchantID, domainID, walletID, prefix+":deposit", "100")
	ledgerRepo := NewLedgerRepo(db)
	if err := ledgerRepo.PostStandaloneDepositAvailable(ctx, depositTx); err != nil {
		t.Fatalf("post available balance: %v", err)
	}
	session := models.PaymentSession{
		ID:               uuid.New(),
		MerchantID:       merchantID,
		DomainID:         domainID,
		WalletID:         walletID,
		SelectedChainID:  &chainID,
		SelectedSymbol:   "ETH",
		SelectedDecimals: 18,
	}
	seedRefundPayment(t, db, &session)
	refund := &models.Refund{
		ID:         uuid.New(),
		MerchantID: merchantID,
		DomainID:   domainID,
		PaymentID:  session.ID,
		AmountRaw:  "25",
		Status:     models.RefundStatusPending,
	}
	repo := NewRefundRepo(db)
	if err := repo.CreateWithHold(ctx, refund, session, ledgerRepo); err != nil {
		t.Fatalf("create refund with hold: %v", err)
	}
	requireLedgerCount(t, db, 2, clause.And(eq("refund_id", refund.ID), eq("entry_type", models.LedgerEntryTypeRefundHold), eq("status", models.LedgerStatusPending)))

	if err := repo.MarkFailed(ctx, refund.ID, "admin@example.com", "pre-broadcast signer failure"); err != nil {
		t.Fatalf("mark failed: %v", err)
	}
	requireLedgerCount(t, db, 2, clause.And(eq("refund_id", refund.ID), eq("entry_type", models.LedgerEntryTypeRefundHold), eq("status", models.LedgerStatusPending)))
	requireLedgerCount(t, db, 0, clause.And(eq("refund_id", refund.ID), eq("entry_type", models.LedgerEntryTypeRefundHold), eq("status", models.LedgerStatusVoided)))
	requireLedgerCount(t, db, 2, clause.And(eq("refund_id", refund.ID), eq("entry_type", models.LedgerEntryTypeRefundRelease), eq("idempotency_key", refundReleaseKey(refund.ID))))
	if err := ledgerRepo.VoidRefundHold(ctx, refund.ID); err != nil {
		t.Fatalf("duplicate void refund hold: %v", err)
	}
	requireLedgerCount(t, db, 2, clause.And(eq("refund_id", refund.ID), eq("entry_type", models.LedgerEntryTypeRefundRelease), eq("idempotency_key", refundReleaseKey(refund.ID))))
}

func TestRefundRepoClaimPendingPersistsSourceWalletAndBroadcastMetadata(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(&models.Merchant{}, &models.Domain{}, &models.Wallet{}, &models.Refund{}, &models.LedgerEntry{}); err != nil {
		t.Fatalf("automigrate refund lifecycle tables: %v", err)
	}
	ctx := context.Background()
	merchantID, domainID, walletID := seedWithdrawalOwner(t, db)
	chainID := constants.Ethereum
	ledgerRepo := NewLedgerRepo(db)
	depositTx := ledgerTestTransaction(merchantID, domainID, walletID, "refund-source-"+uuid.NewString()+":deposit", "100")
	if err := ledgerRepo.PostStandaloneDepositAvailable(ctx, depositTx); err != nil {
		t.Fatalf("post available balance: %v", err)
	}
	session := models.PaymentSession{
		ID:               uuid.New(),
		MerchantID:       merchantID,
		DomainID:         domainID,
		WalletID:         walletID,
		SelectedChainID:  &chainID,
		SelectedToken:    nil,
		SelectedSymbol:   "ETH",
		SelectedDecimals: 18,
	}
	seedRefundPayment(t, db, &session)
	refund := &models.Refund{
		ID:             uuid.New(),
		MerchantID:     merchantID,
		DomainID:       domainID,
		PaymentID:      session.ID,
		AmountRaw:      "25",
		Status:         models.RefundStatusPending,
		IdempotencyKey: "refund-key",
		CorrelationID:  "corr-refund",
	}
	repo := NewRefundRepo(db)
	if err := repo.CreateWithHold(ctx, refund, session, ledgerRepo); err != nil {
		t.Fatalf("create refund with hold: %v", err)
	}
	sourceWallet := models.Wallet{ID: walletID, MerchantID: merchantID, DomainID: domainID}

	claimed, err := repo.ClaimPendingWithHoldAndSource(ctx, refund.ID, "admin@example.com", session, sourceWallet, " 0xoriginal-sender ", ledgerRepo)
	if err != nil {
		t.Fatalf("claim refund: %v", err)
	}
	if claimed.WalletID == nil || *claimed.WalletID != walletID || claimed.Chain != "ethereum" || claimed.Symbol != "ETH" || claimed.ToAddress != "0xoriginal-sender" {
		t.Fatalf("claimed source metadata = %#v", claimed)
	}
	if err := repo.RecordBroadcast(ctx, refund.ID, "admin@example.com", " "); !errors.Is(err, ErrRefundTxHashRequired) {
		t.Fatalf("blank refund tx err = %v, want ErrRefundTxHashRequired", err)
	}
	if err := repo.RecordBroadcast(ctx, refund.ID, "admin@example.com", " 0xrefund "); err != nil {
		t.Fatalf("record refund broadcast: %v", err)
	}
	var after models.Refund
	if err := db.WithContext(ctx).First(&after, eq("id", refund.ID)).Error; err != nil {
		t.Fatal(err)
	}
	if after.Status != models.RefundStatusProcessing || after.TxHash != "0xrefund" || after.BroadcastedAt == nil || after.FinalizedAt != nil {
		t.Fatalf("refund broadcast state = status:%s tx:%q broadcasted:%v finalized:%v", after.Status, after.TxHash, after.BroadcastedAt, after.FinalizedAt)
	}
}

func TestRefundRepoClaimPendingUsesSourceWalletForLedgerHoldAndDebit(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(&models.Merchant{}, &models.Domain{}, &models.Wallet{}, &models.Refund{}, &models.LedgerEntry{}); err != nil {
		t.Fatalf("automigrate refund source wallet tables: %v", err)
	}
	ctx := context.Background()
	merchantID, domainID, sessionWalletID := seedWithdrawalOwner(t, db)
	sourceWalletID := uuid.New()
	sourceWallet := models.Wallet{
		ID:              sourceWalletID,
		MerchantID:      merchantID,
		DomainID:        domainID,
		ProductID:       "refund-source",
		UserID:          "refund-source",
		HDAccountID:     2,
		HDAddressId:     0,
		EthereumAddress: "0xsource" + sourceWalletID.String(),
	}
	if err := db.WithContext(ctx).Create(&sourceWallet).Error; err != nil {
		t.Fatalf("seed source wallet: %v", err)
	}
	chainID := constants.Ethereum
	ledgerRepo := NewLedgerRepo(db)
	depositTx := ledgerTestTransaction(merchantID, domainID, sourceWalletID, "refund-source-wallet-"+uuid.NewString()+":deposit", "100")
	if err := ledgerRepo.PostStandaloneDepositAvailable(ctx, depositTx); err != nil {
		t.Fatalf("post available balance: %v", err)
	}
	session := models.PaymentSession{
		ID:               uuid.New(),
		MerchantID:       merchantID,
		DomainID:         domainID,
		WalletID:         sessionWalletID,
		SelectedChainID:  &chainID,
		SelectedSymbol:   "ETH",
		SelectedDecimals: 18,
	}
	seedRefundPayment(t, db, &session)
	refund := &models.Refund{
		ID:         uuid.New(),
		MerchantID: merchantID,
		DomainID:   domainID,
		PaymentID:  session.ID,
		AmountRaw:  "25",
		Status:     models.RefundStatusPending,
	}
	repo := NewRefundRepo(db)
	if err := repo.CreateWithHold(ctx, refund, session, ledgerRepo); err != nil {
		t.Fatalf("create refund with hold: %v", err)
	}
	if _, err := repo.ClaimPendingWithHoldAndSource(ctx, refund.ID, "admin@example.com", session, sourceWallet, "0xoriginal-sender", ledgerRepo); err != nil {
		t.Fatalf("claim refund: %v", err)
	}
	requireLedgerCount(t, db, 2, clause.And(eq("refund_id", refund.ID), eq("entry_type", models.LedgerEntryTypeRefundHold), eq("status", models.LedgerStatusPending), eq("wallet_id", sourceWalletID)))
	requireLedgerCount(t, db, 2, clause.And(eq("refund_id", refund.ID), eq("entry_type", models.LedgerEntryTypeRefundHold), eq("status", models.LedgerStatusPending), eq("wallet_id", sessionWalletID)))
	requireLedgerCount(t, db, 2, clause.And(eq("refund_id", refund.ID), eq("entry_type", models.LedgerEntryTypeRefundRelease), eq("wallet_id", sessionWalletID)))
	if err := repo.RecordBroadcast(ctx, refund.ID, "admin@example.com", "0xrefund"); err != nil {
		t.Fatalf("record refund broadcast: %v", err)
	}
	if err := repo.MarkSucceededWithLedger(ctx, refund.ID, "admin@example.com", "0xrefund", session, ledgerRepo); err != nil {
		t.Fatalf("mark refund succeeded: %v", err)
	}
	requireLedgerCount(t, db, 2, clause.And(eq("refund_id", refund.ID), eq("entry_type", models.LedgerEntryTypeRefundDebit), eq("status", models.LedgerStatusPosted), eq("wallet_id", sourceWalletID)))
	requireLedgerCount(t, db, 0, clause.And(eq("refund_id", refund.ID), eq("entry_type", models.LedgerEntryTypeRefundDebit), eq("status", models.LedgerStatusPosted), eq("wallet_id", sessionWalletID)))
}

func TestRefundRepoFinalizationSetsTerminalTimestampAndIsIdempotent(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(&models.Merchant{}, &models.Domain{}, &models.Wallet{}, &models.Refund{}, &models.LedgerEntry{}); err != nil {
		t.Fatalf("automigrate refund finalization tables: %v", err)
	}
	ctx := context.Background()
	merchantID, domainID, walletID := seedWithdrawalOwner(t, db)
	chainID := constants.Ethereum
	ledgerRepo := NewLedgerRepo(db)
	depositTx := ledgerTestTransaction(merchantID, domainID, walletID, "refund-finalize-"+uuid.NewString()+":deposit", "100")
	if err := ledgerRepo.PostStandaloneDepositAvailable(ctx, depositTx); err != nil {
		t.Fatalf("post available balance: %v", err)
	}
	session := models.PaymentSession{
		ID:               uuid.New(),
		MerchantID:       merchantID,
		DomainID:         domainID,
		WalletID:         walletID,
		SelectedChainID:  &chainID,
		SelectedSymbol:   "ETH",
		SelectedDecimals: 18,
	}
	seedRefundPayment(t, db, &session)
	refund := &models.Refund{
		ID:         uuid.New(),
		MerchantID: merchantID,
		DomainID:   domainID,
		PaymentID:  session.ID,
		AmountRaw:  "25",
		Status:     models.RefundStatusPending,
	}
	repo := NewRefundRepo(db)
	if err := repo.CreateWithHold(ctx, refund, session, ledgerRepo); err != nil {
		t.Fatalf("create refund with hold: %v", err)
	}
	if _, err := repo.ClaimPendingWithHoldAndSource(ctx, refund.ID, "admin@example.com", session, models.Wallet{ID: walletID, MerchantID: merchantID, DomainID: domainID}, "0xto", ledgerRepo); err != nil {
		t.Fatalf("claim refund: %v", err)
	}
	if err := repo.RecordBroadcast(ctx, refund.ID, "admin@example.com", "0xrefund"); err != nil {
		t.Fatalf("record refund broadcast: %v", err)
	}

	if err := repo.MarkSucceededWithLedger(ctx, refund.ID, "admin@example.com", "0xother", session, ledgerRepo); !errors.Is(err, ErrTxHashConflict) {
		t.Fatalf("refund finalized with conflicting hash: %v", err)
	}
	requireLedgerCount(t, db, 0, clause.And(eq("refund_id", refund.ID), eq("entry_type", models.LedgerEntryTypeRefundDebit)))
	if err := repo.MarkSucceededWithLedger(ctx, refund.ID, "admin@example.com", "0xrefund", session, ledgerRepo); err != nil {
		t.Fatalf("mark refund succeeded: %v", err)
	}
	var succeeded models.Refund
	if err := db.WithContext(ctx).First(&succeeded, eq("id", refund.ID)).Error; err != nil {
		t.Fatal(err)
	}
	if succeeded.Status != models.RefundStatusSucceeded || succeeded.FinalizedAt == nil || succeeded.TxHash != "0xrefund" {
		t.Fatalf("succeeded state = status:%s tx:%q finalized:%v", succeeded.Status, succeeded.TxHash, succeeded.FinalizedAt)
	}
	requireLedgerCount(t, db, 2, clause.And(eq("refund_id", refund.ID), eq("entry_type", models.LedgerEntryTypeRefundDebit)))
	if err := repo.MarkSucceededWithLedger(ctx, refund.ID, "admin@example.com", "0xrefund", session, ledgerRepo); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("duplicate refund finalization err = %v, want gorm.ErrRecordNotFound", err)
	}
	requireLedgerCount(t, db, 2, clause.And(eq("refund_id", refund.ID), eq("entry_type", models.LedgerEntryTypeRefundDebit)))
}

func TestRefundRepoMarkFailedPreservesHoldAfterBroadcast(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(&models.Refund{}, &models.LedgerEntry{}); err != nil {
		t.Fatalf("automigrate refund hold tables: %v", err)
	}
	ctx := context.Background()
	merchantID := uuid.New()
	domainID := uuid.New()
	walletID := uuid.New()
	refund := models.Refund{
		ID:         uuid.New(),
		MerchantID: merchantID,
		DomainID:   domainID,
		PaymentID:  uuid.New(),
		AmountRaw:  "10",
		Status:     models.RefundStatusProcessing,
		TxHash:     "0xbroadcast",
	}
	if err := db.WithContext(ctx).Create(&refund).Error; err != nil {
		t.Fatalf("seed refund: %v", err)
	}
	holdRows := []models.LedgerEntry{
		testLedgerEntryWithType("refund-hold-a-"+uuid.NewString(), merchantID, &domainID, &walletID, models.LedgerEntryTypeRefundHold, models.LedgerAccountMerchantAvailable, models.LedgerDirectionDebit, models.LedgerStatusPending, "10"),
		testLedgerEntryWithType("refund-hold-b-"+uuid.NewString(), merchantID, &domainID, &walletID, models.LedgerEntryTypeRefundHold, models.LedgerAccountRefundTransit, models.LedgerDirectionCredit, models.LedgerStatusPending, "10"),
	}
	for i := range holdRows {
		holdRows[i].RefundID = &refund.ID
		holdRows[i].ChainID = constants.Ethereum
	}
	if err := db.WithContext(ctx).Create(&holdRows).Error; err != nil {
		t.Fatalf("seed refund holds: %v", err)
	}

	if err := NewRefundRepo(db).MarkFailed(ctx, refund.ID, "admin@example.com", "post-broadcast failure"); err != nil {
		t.Fatalf("mark failed: %v", err)
	}
	requireLedgerCount(t, db, 2, clause.And(eq("refund_id", refund.ID), eq("entry_type", models.LedgerEntryTypeRefundHold), eq("status", models.LedgerStatusPending)))
}

func TestRefundRepoRecordBroadcastRequiresTxHashAndStoresTimestamp(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(&models.Refund{}); err != nil {
		t.Fatalf("automigrate refund tables: %v", err)
	}
	ctx := context.Background()
	refund := models.Refund{
		ID:         uuid.New(),
		MerchantID: uuid.New(),
		DomainID:   uuid.New(),
		PaymentID:  uuid.New(),
		AmountRaw:  "10",
		Status:     models.RefundStatusProcessing,
	}
	if err := db.WithContext(ctx).Create(&refund).Error; err != nil {
		t.Fatalf("seed refund: %v", err)
	}
	repo := NewRefundRepo(db)
	if err := repo.RecordBroadcast(ctx, refund.ID, "admin@example.com", ""); !errors.Is(err, ErrTxHashRequired) {
		t.Fatalf("blank tx hash err = %v, want ErrTxHashRequired", err)
	}
	if err := repo.RecordBroadcast(ctx, refund.ID, "admin@example.com", "0xrefund"); err != nil {
		t.Fatalf("record broadcast: %v", err)
	}
	if err := repo.RecordBroadcast(ctx, refund.ID, "retry", "0xrefund"); err != nil {
		t.Fatalf("retry same refund broadcast: %v", err)
	}
	if err := repo.RecordBroadcast(ctx, refund.ID, "retry", "0xother"); !errors.Is(err, ErrTxHashConflict) {
		t.Fatalf("conflicting refund broadcast: %v", err)
	}
	if err := repo.MarkSucceeded(ctx, refund.ID, "retry", "0xother"); !errors.Is(err, ErrTxHashConflict) {
		t.Fatalf("conflicting refund finality: %v", err)
	}
	var after models.Refund
	if err := db.WithContext(ctx).First(&after, eq("id", refund.ID)).Error; err != nil {
		t.Fatal(err)
	}
	if after.TxHash != "0xrefund" || after.BroadcastedAt == nil || after.ReviewedBy != "admin@example.com" {
		t.Fatalf("broadcast metadata not persisted: tx=%q broadcasted_at=%v", after.TxHash, after.BroadcastedAt)
	}
	if after.Status != models.RefundStatusProcessing {
		t.Fatalf("broadcast must remain non-terminal processing, got %s", after.Status)
	}
}

func TestRefundLifecycleTransitionsRecordAtomicOutboxEvents(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(&models.Merchant{}, &models.Domain{}, &models.Wallet{}, &models.Refund{}, &models.LedgerEntry{}); err != nil {
		t.Fatalf("automigrate refund lifecycle tables: %v", err)
	}
	ctx := context.Background()
	merchantID, domainID, walletID := seedWithdrawalOwner(t, db)
	repo := NewRefundRepo(db)
	newRefund := func(status string) models.Refund {
		return models.Refund{
			ID:             uuid.New(),
			MerchantID:     merchantID,
			DomainID:       domainID,
			PaymentID:      uuid.New(),
			AmountRaw:      "10",
			Status:         status,
			IdempotencyKey: "business-" + uuid.NewString(),
			CorrelationID:  "correlation-" + uuid.NewString(),
		}
	}

	refund := newRefund(models.RefundStatusPending)
	chainID := constants.Ethereum
	seedRefundPayment(t, db, &models.PaymentSession{ID: refund.PaymentID, MerchantID: merchantID, DomainID: domainID, WalletID: walletID, SelectedChainID: &chainID, SelectedSymbol: "ETH", SelectedDecimals: 18})
	if err := repo.Create(ctx, &refund); err != nil {
		t.Fatalf("create refund: %v", err)
	}
	if err := db.WithContext(ctx).Model(&models.Refund{}).Where(eq("id", refund.ID)).Update("status", models.RefundStatusProcessing).Error; err != nil {
		t.Fatal(err)
	}
	if err := repo.RecordBroadcast(ctx, refund.ID, "admin@example.com", "0xrefund"); err != nil {
		t.Fatalf("record refund broadcast: %v", err)
	}
	if err := repo.MarkSucceeded(ctx, refund.ID, "admin@example.com", "0xrefund"); err != nil {
		t.Fatalf("succeed refund: %v", err)
	}
	if err := repo.MarkSucceeded(ctx, refund.ID, "admin@example.com", "0xrefund"); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("duplicate success error = %v", err)
	}

	rejected := newRefund(models.RefundStatusPending)
	failed := newRefund(models.RefundStatusPending)
	if err := db.WithContext(ctx).Create(&[]models.Refund{rejected, failed}).Error; err != nil {
		t.Fatal(err)
	}
	if err := repo.MarkRejected(ctx, rejected.ID, "admin@example.com", "policy rejected"); err != nil {
		t.Fatalf("reject refund: %v", err)
	}
	if err := repo.MarkFailed(ctx, failed.ID, "worker", "signer failed"); err != nil {
		t.Fatalf("fail refund: %v", err)
	}

	var rows []models.MoneyEventOutbox
	if err := db.WithContext(ctx).Where(eq("aggregate_id", refund.ID.String())).Order(asc("sequence")).Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	want := []string{
		constants.WebhookEventRefundRequestedV1,
		constants.WebhookEventRefundBroadcastV1,
		constants.WebhookEventRefundSucceededV1,
	}
	if len(rows) != len(want) {
		t.Fatalf("refund lifecycle rows = %d, want %d", len(rows), len(want))
	}
	for i := range want {
		if rows[i].EventType != want[i] || rows[i].Sequence != int64(i+1) || rows[i].IdempotencyKey != rows[i].EventID {
			t.Fatalf("refund lifecycle row %d = %#v", i, rows[i])
		}
	}
	var succeededPayload map[string]any
	if err := json.Unmarshal([]byte(rows[2].PayloadJSON), &succeededPayload); err != nil {
		t.Fatal(err)
	}
	if succeededPayload["status"] != models.RefundStatusSucceeded || succeededPayload["tx_hash"] != "0xrefund" {
		t.Fatalf("succeeded refund payload = %#v", succeededPayload)
	}
	requireRecordCount(t, db, &models.MoneyEventOutbox{}, eq("event_id", rejected.ID.String()+":"+constants.WebhookEventRefundRejectedV1), 1)
	requireRecordCount(t, db, &models.MoneyEventOutbox{}, eq("event_id", failed.ID.String()+":"+constants.WebhookEventRefundFailedV1), 1)
}

func TestRefundSuccessRollsBackWhenLifecycleOutboxInsertFails(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(&models.Refund{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	refund := models.Refund{
		ID: uuid.New(), MerchantID: uuid.New(), DomainID: uuid.New(), PaymentID: uuid.New(),
		AmountRaw: "10", Status: models.RefundStatusProcessing, TxHash: "0xrefund",
	}
	if err := db.WithContext(ctx).Create(&refund).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Migrator().CreateConstraint(&rejectRefundSuccess{}, "reject_event"); err != nil {
		t.Fatal(err)
	}

	err := NewRefundRepo(db).MarkSucceeded(ctx, refund.ID, "admin@example.com", "0xrefund")
	if err == nil {
		t.Fatal("refund success transition succeeded despite rejected lifecycle insert")
	}
	var after models.Refund
	if err := db.WithContext(ctx).First(&after, eq("id", refund.ID)).Error; err != nil {
		t.Fatal(err)
	}
	if after.Status != models.RefundStatusProcessing || after.FinalizedAt != nil || after.ReviewedAt != nil {
		t.Fatalf("refund transition did not roll back: %#v", after)
	}
	requireRecordCount(t, db, &models.MoneyEventOutbox{}, eq("aggregate_id", refund.ID.String()), 0)
}

// Inject a database rejection to verify that outbox and state updates roll back together.
type rejectRefundSuccess struct {
	EventType string `gorm:"check:reject_event,event_type <> 'refund.succeeded.v1'"`
}

func (rejectRefundSuccess) TableName() string { return "money_event_outboxes" }
