package handlers

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"core/constants"
	"core/models"
	"core/repositories"
	"core/services/dbmigrations/testdb"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

type velocityFixture struct {
	db      *gorm.DB
	wallet  models.Wallet
	session models.PaymentSession
	payout  models.WithdrawalRequest
	refund  models.Refund
}

func newVelocityFixture(t *testing.T) velocityFixture {
	t.Helper()
	clearOutboundPolicyTestEnv(t)
	db := testdb.Open(t, os.Getenv("TEST_DATABASE_URL"))
	if err := db.AutoMigrate(
		&models.Merchant{}, &models.Domain{}, &models.Wallet{}, &models.PaymentSession{},
		&models.WithdrawalRequest{}, &models.Refund{}, &models.OutboundPolicySetting{},
		&models.LedgerEntry{}, &models.MoneyEventOutbox{}, &models.OutboundTransaction{},
	); err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(4)
	merchant := models.Merchant{ID: uuid.New(), Name: "Velocity", Email: "velocity@example.test", IsActive: true}
	domain := models.Domain{ID: uuid.New(), MerchantID: merchant.ID, DomainURL: "velocity.example.test", APIKey: "velocity", HDAccountID: 1}
	wallet := models.Wallet{ID: uuid.New(), DomainID: domain.ID, MerchantID: merchant.ID, HDAccountID: 1}
	chain := constants.Ethereum
	session := models.PaymentSession{
		ID: uuid.New(), MerchantID: merchant.ID, DomainID: domain.ID, WalletID: wallet.ID, SessionToken: "session",
		OrderID: "velocity", Status: models.PaymentStatusPaid, SelectedChainID: &chain, SelectedSymbol: "ETH", SelectedDecimals: 18,
		ExpectedAmountRaw: "300", MatchedAmountRaw: "300",
	}
	for _, model := range []any{&merchant, &domain, &wallet, &session} {
		if err := db.Create(model).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := repositories.NewLedgerRepo(db).PostStandaloneDepositAvailable(context.Background(), models.Transaction{
		MerchantID: &merchant.ID, DomainID: &domain.ID, WalletID: &wallet.ID, ChainID: chain, Symbol: "ETH", Decimals: 18,
		Amount: "300", UniqueHash: "deposit", Hash: "0xdeposit",
	}); err != nil {
		t.Fatal(err)
	}
	return velocityFixture{
		db: db, wallet: wallet, session: session,
		payout: models.WithdrawalRequest{
			ID: uuid.New(), MerchantID: merchant.ID, DomainID: &domain.ID, WalletID: wallet.ID, Chain: "Ethereum", Symbol: "ETH",
			Decimals: 18, AmountRaw: "60", ToAddress: "0xrecipient", Status: models.WithdrawalStatusPending,
		},
		refund: models.Refund{
			ID: uuid.New(), MerchantID: merchant.ID, DomainID: domain.ID, PaymentID: session.ID, WalletID: &wallet.ID,
			AmountRaw: "60", Chain: "ethereum", Symbol: "ETH", Decimals: 18, Status: models.RefundStatusPending,
		},
	}
}

func TestOutboundVelocitySerializesPayoutAndRefund(t *testing.T) {
	for _, stage := range []string{"create", "approve-aged"} {
		t.Run(stage, func(t *testing.T) {
			f := newVelocityFixture(t)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			withdrawals := repositories.NewWithdrawalRequestRepo(f.db)
			refunds := repositories.NewRefundRepo(f.db)
			ledger := repositories.NewLedgerRepo(f.db)
			outbound := repositories.NewOutboundTransactionRepo(f.db)
			approve := stage == "approve-aged"
			policy := repositories.NewOutboundPolicyRepo(f.db)
			if approve {
				// Two requests which both aged out of the creation window. The
				// first approval must re-enter the window, blocking its peer.
				f.payout.CreatedAt = time.Now().Add(-48 * time.Hour)
				f.refund.CreatedAt = f.payout.CreatedAt
				if err := withdrawals.CreateWithHold(ctx, &f.payout, ledger); err != nil {
					t.Fatal(err)
				}
				if err := refunds.CreateWithHold(ctx, &f.refund, f.session, ledger); err != nil {
					t.Fatal(err)
				}
				if _, err := policy.Upsert(ctx, repositories.OutboundPolicyUpdate{VelocityLimitRaw: "100", VelocityWindowSecs: 86400}); err != nil {
					t.Fatal(err)
				}
			} else {
				t.Setenv("OUTBOUND_VELOCITY_LIMIT_RAW", "100")
			}
			// Both preflight checks see the same available budget.
			repos := outboundPolicyRepos{PolicyRepo: policy, WithdrawalRepo: withdrawals, RefundRepo: refunds}
			for _, check := range []outboundPolicyCheck{
				outboundPolicyCheckFromWithdrawal("", &f.payout, approve),
				outboundPolicyCheckFromRefund("", &f.refund, "0xrecipient", approve),
			} {
				if err := enforceOutboundPolicy(ctx, repos, check); err != nil {
					t.Fatal(err)
				}
			}
			start := make(chan struct{})
			results := make(chan error, 2)
			go func() {
				<-start
				if approve {
					_, _, err := withdrawals.ApproveForOutbound(ctx, f.payout.ID, "admin", ledger, outbound, withdrawalVelocityGuard(true, true))
					results <- err
					return
				}
				results <- withdrawals.CreateWithHold(ctx, &f.payout, ledger, withdrawalVelocityGuard(true, false))
			}()
			go func() {
				<-start
				if approve {
					_, _, err := refunds.ClaimPendingWithHoldAndSourceForOutbound(ctx, f.refund.ID, "admin", f.session, f.wallet, "0xrecipient", ledger, outbound, refundVelocityGuard(true, true))
					results <- err
					return
				}
				results <- refunds.CreateWithHold(ctx, &f.refund, f.session, ledger, refundVelocityGuard(true, false))
			}()
			close(start)
			first, second := <-results, <-results
			if second == nil {
				first, second = second, first
			}
			if first != nil || !errors.Is(second, errOutboundPolicyRejected) || !strings.Contains(second.Error(), "velocity limit exceeded") {
				t.Fatalf("expected one success and one velocity rejection, got %v and %v", first, second)
			}
			var count int64
			var model any = &models.MoneyEventOutbox{}
			if approve {
				model = &models.OutboundTransaction{}
			}
			if err := f.db.Model(model).Count(&count).Error; err != nil || count != 1 {
				t.Fatalf("committed %T rows = %d, %v", model, count, err)
			}
		})
	}
}

func TestOutboundVelocityCountsApprovalExactlyOnce(t *testing.T) {
	f := newVelocityFixture(t)
	t.Setenv("OUTBOUND_DAILY_LIMIT_RAW", "60")
	ctx := context.Background()
	repo := repositories.NewWithdrawalRequestRepo(f.db)
	ledger := repositories.NewLedgerRepo(f.db)
	if err := repo.CreateWithHold(ctx, &f.payout, ledger, withdrawalVelocityGuard(false, false)); err != nil {
		t.Fatal(err)
	}
	_, queued, err := repo.ApproveForOutbound(ctx, f.payout.ID, "admin", ledger, repositories.NewOutboundTransactionRepo(f.db), withdrawalVelocityGuard(false, true))
	if err != nil || queued == nil || queued.AmountRaw != "60" {
		t.Fatalf("approval at the exact limit failed: %#v, %v", queued, err)
	}
}

func TestOutboundVelocityUnresolvedBroadcastConsumesBudgetUntilFinalFailure(t *testing.T) {
	f := newVelocityFixture(t)
	t.Setenv("OUTBOUND_VELOCITY_LIMIT_RAW", "100")
	ctx := context.Background()
	now := time.Now().UTC()
	f.refund.CreatedAt = now.Add(-48 * time.Hour)
	f.refund.Status = models.RefundStatusFailed
	f.refund.TxHash = "0xuncertain"
	f.refund.BroadcastedAt = &now
	if err := f.db.Create(&f.refund).Error; err != nil {
		t.Fatal(err)
	}
	repo := repositories.NewWithdrawalRequestRepo(f.db)
	ledger := repositories.NewLedgerRepo(f.db)
	err := repo.CreateRecoverWithHold(ctx, &f.payout, ledger, withdrawalVelocityGuard(false, false))
	if !errors.Is(err, errOutboundPolicyRejected) {
		t.Fatalf("expected unresolved broadcast to block recovery, got %v", err)
	}
	if err := f.db.Model(&f.refund).Update("finalized_at", now).Error; err != nil {
		t.Fatal(err)
	}
	if err := repo.CreateRecoverWithHold(ctx, &f.payout, ledger, withdrawalVelocityGuard(false, false)); err != nil {
		t.Fatalf("confirmed failure still consumed budget: %v", err)
	}
}

func TestOutboundVelocityRejectsOverflowingWindow(t *testing.T) {
	clearOutboundPolicyTestEnv(t)
	t.Setenv("OUTBOUND_VELOCITY_WINDOW", "9223372036854775807")
	if _, err := outboundVelocityWindow(outboundPolicyTestCheck()); !errors.Is(err, errOutboundPolicyRejected) {
		t.Fatalf("overflowing window was accepted: %v", err)
	}
}
