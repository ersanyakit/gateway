package repositories

import (
	"errors"
	"testing"
	"time"

	"core/constants"
	"core/models"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

type platformFeeFixture struct {
	*testing.T
	db                       *gorm.DB
	ledger                   *LedgerRepo
	merchant, domain, wallet uuid.UUID
}

func newPlatformFeeFixture(t *testing.T) platformFeeFixture {
	t.Helper()
	db := openRepositoryTestDB(t)
	f := platformFeeFixture{T: t, db: db, ledger: NewLedgerRepo(db)}
	f.check(db.AutoMigrate(&models.Merchant{}, &models.Domain{}, &models.Wallet{}, &models.PlatformFeeSetting{},
		&models.LedgerEntry{}, &models.LedgerBalanceProjection{}, &models.Transaction{}, &models.SweepJob{},
		&models.OutboundTransaction{}, &models.OutboundChainResourceReservation{}, &models.WithdrawalRequest{}))
	f.merchant, f.domain, f.wallet = seedWithdrawalOwner(t, db)
	return f
}

func (f platformFeeFixture) check(err error) {
	f.Helper()
	if err != nil {
		f.Fatal(err)
	}
}

func (f platformFeeFixture) deposit(amount string) models.Transaction {
	f.Helper()
	tx := ledgerTestTransaction(f.merchant, f.domain, f.wallet, uuid.NewString(), amount)
	f.check(f.ledger.CreateDepositPending(f.Context(), tx))
	f.check(f.ledger.PostStandaloneDepositAvailable(f.Context(), tx))
	return tx
}

func (f platformFeeFixture) want(available, fees string) {
	f.Helper()
	f.wantBalances(available, fees)
	issues, err := f.ledger.FindInvariantIssues(f.Context(), 10)
	f.check(err)
	if len(issues) != 0 {
		f.Fatalf("unbalanced ledger: %+v", issues)
	}
}

func (f platformFeeFixture) wantBalances(available, fees string) {
	f.Helper()
	rows, err := f.ledger.MerchantBalances(f.Context(), f.merchant)
	f.check(err)
	got := map[string]string{models.LedgerAccountMerchantAvailable: "0", models.LedgerAccountPlatformFees: "0"}
	for account, balance := range ledgerRowsByAccount(rows) {
		got[account] = balance
	}
	if got[models.LedgerAccountMerchantAvailable] != available || got[models.LedgerAccountPlatformFees] != fees {
		f.Fatalf("balances = %v, want available %s and fees %s", got, available, fees)
	}
}

func (f platformFeeFixture) request(amount string) models.WithdrawalRequest {
	return models.WithdrawalRequest{ID: uuid.New(), MerchantID: f.merchant, DomainID: &f.domain, WalletID: f.wallet,
		Chain: "ethereum", Symbol: "ETH", Decimals: 18, AmountRaw: amount, ToAddress: "recipient"}
}

func TestPlatformFeeRates(t *testing.T) {
	f := newPlatformFeeFixture(t)
	repo := NewPlatformFeeRepo(f.db)
	setting, err := repo.Get(t.Context())
	f.check(err)
	if setting.PaymentBps != 10 || setting.WithdrawalBps != 10 || setting.RefundBps != 10 {
		t.Fatalf("default rates = %+v", setting)
	}
	if _, err := repo.Update(t.Context(), 1001, 0, 0, "admin"); !errors.Is(err, models.ErrPlatformFeeRate) {
		t.Fatalf("excessive rate error = %v", err)
	}
	for _, rate := range []uint32{25, 0} {
		_, err = repo.Update(t.Context(), rate, rate, rate, "admin")
		f.check(err)
		setting, err = repo.Get(t.Context())
		f.check(err)
		if setting.PaymentBps != rate || setting.RefundBps != rate || setting.UpdatedBy != "admin" {
			t.Fatalf("saved rates = %+v", setting)
		}
	}
	f.deposit("100000")
	f.want("100000", "0")
	_, err = repo.Update(t.Context(), 25, 0, 0, "admin")
	f.check(err)
	f.deposit("100000")
	f.want("199750", "250")
	if fee := models.PlatformFeeRaw("999", 10); fee.Sign() != 0 {
		t.Fatalf("fee below one unit = %s", fee)
	}
}

func TestPlatformFeeOnWithdrawals(t *testing.T) {
	f := newPlatformFeeFixture(t)
	ctx := t.Context()
	f.deposit("100000")
	f.want("99900", "100")
	if err := f.ledger.CreateWithdrawalHold(ctx, f.request("99900")); !errors.Is(err, ErrInsufficientAvailableBalance) {
		t.Fatalf("withdrawal without room for its commission = %v", err)
	}
	failed := f.request("50000")
	f.check(f.ledger.CreateWithdrawalHold(ctx, failed))
	f.want("49850", "150")
	for range 2 {
		f.check(f.ledger.VoidWithdrawalHold(ctx, failed.ID))
		f.want("99900", "100")
	}
	paid := f.request("50000")
	f.check(f.ledger.CreateWithdrawalHold(ctx, paid))
	f.check(f.ledger.PostWithdrawalDebit(ctx, paid, "0xpaid"))
	f.check(f.ledger.VoidWithdrawalHold(ctx, paid.ID))
	f.want("49850", "150")

	recovery := f.request("49850")
	f.check(NewWithdrawalRequestRepo(f.db).CreateRecoverWithHold(ctx, &recovery, f.ledger))
	f.want("0", "150")
}

func TestPlatformFeeOnRefunds(t *testing.T) {
	f := newPlatformFeeFixture(t)
	ctx := t.Context()
	f.deposit("100000")
	chain := constants.Ethereum
	session := models.PaymentSession{ID: uuid.New(), MerchantID: f.merchant, DomainID: f.domain, WalletID: f.wallet,
		SelectedChainID: &chain, SelectedSymbol: "ETH", SelectedDecimals: 18}
	refund := models.Refund{ID: uuid.New(), PaymentID: session.ID, MerchantID: f.merchant, DomainID: f.domain, AmountRaw: "40000"}
	f.check(f.ledger.CreateRefundHold(ctx, refund, session))
	f.want("59860", "140")
	f.check(f.ledger.VoidRefundHold(ctx, refund.ID))
	f.want("99900", "100")
	refund.ID = uuid.New()
	f.check(f.ledger.CreateRefundHold(ctx, refund, session))
	f.check(f.ledger.PostRefundDebit(ctx, refund, session, "0xrefund"))
	f.want("59860", "140")
}

// Reversals carry one idempotency key per row, so only balances are compared.
func TestPlatformFeeFollowsReorg(t *testing.T) {
	f := newPlatformFeeFixture(t)
	tx := f.deposit("100000")
	for range 2 {
		f.check(f.ledger.PostTransactionReversal(t.Context(), tx))
		f.wantBalances("0", "0")
		_, err := f.ledger.PostTransactionRestorationWithDB(t.Context(), f.db, tx)
		f.check(err)
		f.wantBalances("99900", "100")
	}
}

func TestSweepReleasesOnlyMerchantShare(t *testing.T) {
	f := newPlatformFeeFixture(t)
	ctx := t.Context()
	source := f.deposit("100000")
	job := models.SweepJob{ID: uuid.New(), TransactionUniqueHash: source.UniqueHash, MerchantID: f.merchant, WalletID: f.wallet, ChainID: source.ChainID}
	f.check(f.ledger.CreateSweepHold(ctx, job, source))
	f.want("0", "100")
	f.check(f.ledger.CreateSweepHold(ctx, job, source)) // same hold, not a second one
	f.check(f.ledger.PostSweepRelease(ctx, job, source, "0xsweep"))
	f.want("99900", "100")
}

func TestNetworkFeeIsPlatformCostChargedOnce(t *testing.T) {
	f := newPlatformFeeFixture(t)
	f.deposit("100000")
	out := models.OutboundTransaction{ResourceType: models.OutboundResourceWithdrawal, ResourceID: uuid.New(),
		MerchantID: f.merchant, DomainID: &f.domain, WalletID: f.wallet, ChainID: constants.Ethereum, TxHash: "0xgas"}
	fee := models.NetworkFee{AmountRaw: "350", Symbol: "ETH", Decimals: 18}
	for range 2 {
		f.check(f.ledger.PostNetworkFee(t.Context(), out, fee))
		f.want("99900", "-250")
	}
	out.TxHash = "0xfree"
	fee.AmountRaw = "0"
	f.check(f.ledger.PostNetworkFee(t.Context(), out, fee))
	fee.AmountRaw = "-1"
	if err := f.ledger.PostNetworkFee(t.Context(), out, fee); err == nil {
		t.Fatal("negative network fee accepted")
	}
	f.want("99900", "-250")
}

func TestGasPrefundCost(t *testing.T) {
	for _, tc := range []struct{ status, cost, final string }{
		{models.TransactionStatusConfirmed, "-2021", models.OutboundStatusFinalized},
		{models.TransactionStatusFailed, "-21", models.OutboundStatusAbandoned},
	} {
		t.Run(tc.status, func(t *testing.T) {
			f := newPlatformFeeFixture(t)
			ctx, repo := t.Context(), NewOutboundTransactionRepo(f.db)
			job := models.SweepJob{ID: uuid.New(), MerchantID: f.merchant, ChainID: constants.Ethereum}
			reserve := models.Wallet{ID: f.wallet, MerchantID: f.merchant, DomainID: f.domain}
			sent := models.NetworkFee{AmountRaw: "2000", Symbol: "ETH", Decimals: 18}
			for range 2 {
				f.check(repo.RecordGasPrefund(ctx, job, reserve, sent, "0xdeposit", "0xprefund"))
			}
			rows, err := repo.PendingGasPrefunds(ctx, 10)
			f.check(err)
			if len(rows) != 1 {
				t.Fatalf("pending prefunds = %d", len(rows))
			}
			f.check(repo.DeferGasPrefund(ctx, rows[0]))
			due, err := repo.ClaimDue(ctx, nil, 10, time.Minute)
			f.check(err)
			if len(due) != 0 {
				t.Fatal("prefund entered the payout queue")
			}
			proof := models.Transaction{ChainID: constants.Ethereum, Hash: "0xprefund", Amount: "2000", Status: tc.status}
			if err := repo.FinalizeGasPrefund(ctx, rows[0].ID, proof); err == nil {
				t.Fatal("prefund finalized without a verified fee")
			}
			proof.NetworkFee = &models.NetworkFee{AmountRaw: "21", Symbol: "ETH", Decimals: 18}
			f.check(repo.FinalizeGasPrefund(ctx, rows[0].ID, proof))
			if err := repo.FinalizeGasPrefund(ctx, rows[0].ID, proof); !errors.Is(err, gorm.ErrRecordNotFound) {
				t.Fatalf("second finalization = %v", err)
			}
			f.want("0", tc.cost)
			var row models.OutboundTransaction
			f.check(f.db.First(&row, eq("id", rows[0].ID)).Error)
			if row.Status != tc.final || row.FinalizedAt == nil {
				t.Fatalf("prefund state = %+v", row)
			}
		})
	}
	f := newPlatformFeeFixture(t)
	repo, old := NewOutboundTransactionRepo(f.db), time.Now().Add(-25*time.Hour)
	job := models.SweepJob{ID: uuid.New(), MerchantID: f.merchant, ChainID: constants.Ethereum}
	f.check(repo.RecordGasPrefund(t.Context(), job, models.Wallet{ID: f.wallet, MerchantID: f.merchant, DomainID: f.domain}, models.NetworkFee{AmountRaw: "1", Symbol: "ETH"}, "0xd", "0xlost"))
	rows, err := repo.PendingGasPrefunds(t.Context(), 10)
	f.check(err)
	rows[0].BroadcastedAt = &old
	f.check(repo.DeferGasPrefund(t.Context(), rows[0]))
	rows, err = repo.PendingGasPrefunds(t.Context(), 10)
	f.check(err)
	if len(rows) != 0 {
		t.Fatal("dropped prefund is still pending")
	}
	f.want("0", "0")
}

func TestNativeSweepBooksFeeBudget(t *testing.T) {
	fees := func(f sweepFinalityFixture) string {
		rows, err := NewLedgerRepo(f.db).MerchantBalances(t.Context(), *f.source.MerchantID)
		checkSweepFinality(t, err)
		return ledgerRowsByAccount(rows)[models.LedgerAccountPlatformFees]
	}
	f := broadcastSweepFixture(t)
	for range 2 {
		_, err := NewSweepJobRepo(f.db).FinalizeSweep(t.Context(), *f.job, f.proof)
		checkSweepFinality(t, err)
		if got := fees(f); got != "-2" {
			t.Fatalf("sweep cost = %s, want the 2 units the reserve did not receive", got)
		}
	}
	f = broadcastSweepFixture(t)
	f.proof.Status = models.TransactionStatusFailed
	f.proof.NetworkFee = &models.NetworkFee{AmountRaw: "1", Symbol: f.source.Symbol, Decimals: f.source.Decimals}
	_, err := NewSweepJobRepo(f.db).FinalizeSweep(t.Context(), *f.job, f.proof)
	checkSweepFinality(t, err)
	if got := fees(f); got != "-1" {
		t.Fatalf("failed sweep cost = %s", got)
	}
}
