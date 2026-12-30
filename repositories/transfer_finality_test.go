package repositories

import (
	"context"
	"errors"
	"testing"
	"time"

	"core/models"

	"github.com/google/uuid"
)

func TestTransferFinalityPagesDoNotStarveLaterBroadcasts(t *testing.T) {
	ctx := t.Context()
	db := openRepositoryTestDB(t)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(db.AutoMigrate(&models.Merchant{}, &models.Domain{}, &models.Wallet{}, &models.WithdrawalRequest{}, &models.Refund{}, &models.SweepJob{}))
	merchant, domain, wallet := seedWithdrawalOwner(t, db)
	when := time.Now().UTC().Truncate(time.Second)
	var withdrawals []models.WithdrawalRequest
	var refunds []models.Refund
	var sweeps []models.SweepJob
	for i := byte(1); i <= 104; i++ {
		id := uuid.UUID{15: i}
		hash := id.String()
		ws, rs, ss := models.WithdrawalStatusProcessing, models.RefundStatusProcessing, models.SweepJobStatusProcessing
		if i == 1 {
			hash = "" // queued but not yet broadcast
		}
		if i == 2 {
			ws, rs, ss = models.WithdrawalStatusFinalized, models.RefundStatusSucceeded, models.SweepJobStatusSucceeded
		}
		if i == 104 {
			hash = "   "
		}
		withdrawals = append(withdrawals, models.WithdrawalRequest{
			ID: id, WalletID: wallet, MerchantID: merchant, DomainID: &domain, Status: ws, TxHash: hash, UpdatedAt: when,
		})
		refunds = append(refunds, models.Refund{
			ID: id, WalletID: &wallet, MerchantID: merchant, DomainID: domain, PaymentID: uuid.New(), Status: rs, TxHash: hash, UpdatedAt: when,
		})
		sweeps = append(sweeps, models.SweepJob{
			ID: id, WalletID: wallet, MerchantID: merchant, TransactionUniqueHash: id.String(), TransactionHash: "source",
			Status: ss, SweepTxHash: hash, UpdatedAt: when,
		})
	}
	check(db.CreateInBatches(withdrawals, 25).Error)
	check(db.CreateInBatches(refunds, 25).Error)
	check(db.CreateInBatches(sweeps, 25).Error)
	w, r, s := NewWithdrawalRequestRepo(db), NewRefundRepo(db), NewSweepJobRepo(db)
	checkBatch := func(first byte, count int) {
		t.Helper()
		ws, err := w.NextProcessingWithTxHash(ctx, 100)
		check(err)
		rs, err := r.NextProcessingWithTxHash(ctx, 100)
		check(err)
		ss, err := s.NextProcessingWithTxHash(ctx, 100)
		check(err)
		if len(ws) != count || len(rs) != count || len(ss) != count {
			t.Fatalf("got %d withdrawals, %d refunds and %d sweeps, want %d each", len(ws), len(rs), len(ss), count)
		}
		for i := range ws {
			want := uuid.UUID{15: first + byte(i)}
			if ws[i].ID != want || rs[i].ID != want || ss[i].ID != want {
				t.Fatalf("unexpected finality page at %d, want %s, got %s, %s and %s", i, want, ws[i].ID, rs[i].ID, ss[i].ID)
			}
			if !ws[i].UpdatedAt.Equal(when) || !rs[i].UpdatedAt.Equal(when) || !ss[i].UpdatedAt.Equal(when) {
				t.Fatalf("reading a page mutated transfer timestamps at %d", i)
			}
		}
	}
	checkBatch(3, 100)
	// A failed read cannot consume the next page. The first hundred can
	// remain unconfirmed without blocking the last transfer.
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := w.NextProcessingWithTxHash(canceled, 100); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled lookup: %v", err)
	}
	checkBatch(103, 1)
	checkBatch(3, 100)
	// If another instance finishes the last row, wrap in the same tick.
	last := uuid.UUID{15: 103}
	check(db.Model(&models.WithdrawalRequest{}).Where(eq("id", last)).Update("status", models.WithdrawalStatusFinalized).Error)
	check(db.Model(&models.Refund{}).Where(eq("id", last)).Update("status", models.RefundStatusSucceeded).Error)
	check(db.Model(&models.SweepJob{}).Where(eq("id", last)).Update("status", models.SweepJobStatusSucceeded).Error)
	checkBatch(3, 100)
	checkBatch(3, 100)
}
