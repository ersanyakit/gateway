package repositories

import (
	"errors"
	"strings"
	"testing"
	"time"

	"core/constants"
	"core/models"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

type sweepFinalityFixture struct {
	db            *gorm.DB
	source, proof models.Transaction
	job           *models.SweepJob
	outboundID    uuid.UUID
}

func checkSweepFinality(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (f sweepFinalityFixture) assertHeld(t *testing.T) {
	t.Helper()
	requireLedgerCount(t, f.db, 0, eq("idempotency_key", sweepReleaseKey(f.job.ID)))
	assertSweepLedgerAccounts(t, NewLedgerRepo(f.db), t.Context(), *f.source.MerchantID, *f.source.DomainID, "0", "100")
}

func broadcastSweepFixture(t *testing.T) sweepFinalityFixture {
	t.Helper()
	ctx := t.Context()
	db := openRepositoryTestDB(t)
	checkSweepFinality(t, db.AutoMigrate(&models.Transaction{}, &models.SweepJob{}, &models.OutboundTransaction{},
		&models.OutboundChainResourceReservation{}, &models.LedgerEntry{}, &models.LedgerBalanceProjection{}))
	ledger, sweeps, out := NewLedgerRepo(db), NewSweepJobRepo(db), NewOutboundTransactionRepo(db)
	merchant, domain, wallet := uuid.New(), uuid.New(), uuid.New()
	now := time.Now().UTC()
	source := ledgerTestTransaction(merchant, domain, wallet, uuid.NewString(), "100")
	source.ToAddress, source.FinalizedAt = "0x"+strings.Repeat("11", 20), &now
	checkSweepFinality(t, db.Create(&source).Error)
	checkSweepFinality(t, ledger.PostStandaloneDepositAvailable(ctx, source))
	job, _, err := sweeps.EnqueueForTransaction(ctx, source)
	checkSweepFinality(t, err)
	claimed, err := sweeps.ClaimDue(ctx, 1, time.Minute)
	checkSweepFinality(t, err)
	if len(claimed) != 1 || claimed[0].ID != job.ID {
		t.Fatal("sweep was not claimed")
	}
	checkSweepFinality(t, ledger.CreateSweepHold(ctx, *job, source))
	reserve := "0x" + strings.Repeat("22", 20)
	// The merchant's hold covers the gross receipt. Verify the exact
	// net transfer actually submitted after the native network fee.
	net := source
	net.Amount = "99"
	intent, _, err := out.CreateForSweepJob(ctx, *job, net, reserve)
	checkSweepFinality(t, err)
	// A fresh fee quote can change the planned amount before signing.
	net.Amount = "98"
	lease, _, err := out.ReserveSequence(ctx, *intent, source.ToAddress, time.Minute)
	checkSweepFinality(t, err)
	oversized := source
	oversized.Amount = "101"
	if err := out.MarkSweepAttempted(ctx, *intent, *job, oversized, reserve); !errors.Is(err, ErrSweepJobStateConflict) {
		t.Fatalf("sweep could spend a second deposit: %v", err)
	}
	checkSweepFinality(t, out.MarkSweepAttempted(ctx, *intent, *job, net, reserve))
	hash := "0x" + strings.Repeat("33", 32)
	if err := sweeps.RecordSweepBroadcast(ctx, *intent, uuid.New(), hash); err == nil {
		t.Fatal("missing reservation accepted")
	}
	var before models.OutboundTransaction
	checkSweepFinality(t, db.First(&before, eq("id", intent.ID)).Error)
	job, err = sweeps.Find(ctx, job.ID)
	checkSweepFinality(t, err)
	if job.SweepTxHash != "" || before.TxHash != "" || before.Status != models.OutboundStatusBroadcastAttempted {
		t.Fatal("failed reservation update did not roll back the job and outbound hash")
	}
	checkSweepFinality(t, sweeps.RecordSweepBroadcast(ctx, *intent, lease.ID, hash))
	if err := out.MarkSweepAttempted(ctx, *intent, *job, net, reserve); err == nil {
		t.Fatal("stale signing attempt accepted after broadcast")
	}
	pending, err := sweeps.NextProcessingWithTxHash(ctx, 100)
	checkSweepFinality(t, err)
	if len(pending) != 1 || pending[0].ID != job.ID || pending[0].SweepTxHash != hash || pending[0].LockedUntil != nil {
		t.Fatal("broadcast did not enter finality queue")
	}
	job = &pending[0]
	var storedLease models.OutboundChainResourceReservation
	checkSweepFinality(t, db.First(&storedLease, eq("id", lease.ID)).Error)
	if storedLease.Status != models.OutboundResourceReservationConsumed || storedLease.ConsumedAt == nil || storedLease.TxHash != hash {
		t.Fatal("broadcast did not consume reservation")
	}
	outbound, err := sweeps.SweepOutbound(ctx, *job)
	checkSweepFinality(t, err)
	if outbound.ID != intent.ID || outbound.Status != models.OutboundStatusBroadcasted || outbound.TxHash != hash || outbound.AmountRaw != net.Amount {
		t.Fatal("broadcast mapped to wrong intent")
	}
	proof := models.Transaction{
		Hash: hash, ChainID: source.ChainID, FromAddress: source.ToAddress, ToAddress: reserve,
		Amount: net.Amount, Decimals: source.Decimals, Symbol: source.Symbol, BlockHash: "block", BlockNumber: "10",
		Confirmations: 3, ConfirmationsRequired: 3, Status: models.TransactionStatusConfirmed, FinalizedAt: &now,
	}

	f := sweepFinalityFixture{db: db, source: source, proof: proof, job: job, outboundID: intent.ID}
	f.assertHeld(t)
	assertSweepLifecycleEvents(t, db, job.ID, constants.WebhookEventSweepRequestedV1)
	return f
}

func TestSweepFinalityRequiresIndependentProof(t *testing.T) {
	for _, scenario := range []string{"confirmed", "failed", "outbox unavailable", "source reorged"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			f := broadcastSweepFixture(t)
			db, job, source, proof := f.db, f.job, f.source, f.proof
			sweeps := NewSweepJobRepo(db)
			now := time.Now().UTC()
			switch scenario {
			case "confirmed":
				checkPendingSweep(t, f)
			case "source reorged":
				checkSweepFinality(t, db.Model(&source).Update("reorged_at", now).Error)
			case "failed":
				proof.Status = models.TransactionStatusFailed
			case "outbox unavailable":
				checkSweepFinality(t, db.Migrator().DropTable(&models.MoneyEventOutbox{}))
			}
			changed, err := sweeps.FinalizeSweep(ctx, *job, proof)
			stored, readErr := sweeps.Find(ctx, job.ID)
			checkSweepFinality(t, readErr)
			var final models.OutboundTransaction
			checkSweepFinality(t, db.First(&final, eq("id", f.outboundID)).Error)
			if scenario == "outbox unavailable" || scenario == "source reorged" {
				if err == nil || changed || stored.Status != models.SweepJobStatusProcessing ||
					final.Status != models.OutboundStatusBroadcasted || final.FinalizedAt != nil {
					t.Fatalf("rollback failed: changed=%v err=%v job=%s outbound=%s", changed, err, stored.Status, final.Status)
				}
				f.assertHeld(t)
				return
			}
			checkSweepFinality(t, err)
			if !changed {
				t.Fatal("terminal update had no effect")
			}
			if scenario == "failed" {
				if stored.Status != models.SweepJobStatusDeadLetter || stored.OperatorAction != models.SweepOperatorActionReconcileBroadcast ||
					final.Status != models.OutboundStatusNeedsOperatorAction {
					t.Fatalf("failed sweep did not require review: job=%s outbound=%s", stored.Status, final.Status)
				}
				f.assertHeld(t)
				assertSweepLifecycleEvents(t, db, job.ID, constants.WebhookEventSweepRequestedV1, constants.WebhookEventSweepDeadLetteredV1)
				return
			}
			if stored.Status != models.SweepJobStatusSucceeded || final.Status != models.OutboundStatusFinalized || final.FinalizedAt == nil {
				t.Fatalf("missing finality: job=%s outbound=%s", stored.Status, final.Status)
			}
			if changed, err := sweeps.FinalizeSweep(ctx, *job, proof); changed || err != nil {
				t.Fatalf("replayed finality: changed=%v err=%v", changed, err)
			}
			assertSweepLedgerAccounts(t, NewLedgerRepo(db), ctx, *source.MerchantID, *source.DomainID, "100", "0")
			requireLedgerCount(t, db, 2, eq("idempotency_key", sweepReleaseKey(job.ID)))
			assertSweepLifecycleEvents(t, db, job.ID, constants.WebhookEventSweepRequestedV1, constants.WebhookEventSweepSucceededV1)
			assertSweepLifecyclePayload(t, db, job.ID, constants.WebhookEventSweepSucceededV1, models.SweepJobStatusSucceeded, proof.Hash)
			if rows, err := sweeps.ClaimDue(ctx, 10, time.Minute); err != nil || len(rows) != 1 || rows[0].ID == job.ID {
				t.Fatalf("expected only the next installment after finality: rows=%d err=%v", len(rows), err)
			}
		})
	}
}

func checkPendingSweep(t *testing.T, f sweepFinalityFixture) {
	t.Helper()
	ctx := t.Context()
	db, job, source, proof := f.db, f.job, f.source, f.proof
	sweeps := NewSweepJobRepo(db)
	now := time.Now().UTC()
	reserve := proof.ToAddress
	recoveryErr := db.Transaction(func(tx *gorm.DB) error {
		return NewLedgerRepo(tx).ReleaseSweepHoldsForWithdrawalWithDB(ctx, tx, models.WithdrawalRequest{
			ID: uuid.New(), MerchantID: job.MerchantID, WalletID: job.WalletID, DomainID: source.DomainID,
			Chain: constants.ChainName(job.ChainID), Symbol: source.Symbol, AmountRaw: "1",
		})
	})
	if !errors.Is(recoveryErr, ErrInsufficientAvailableBalance) {
		t.Fatalf("recovery attempted to consume a broadcast sweep hold: %v", recoveryErr)
	}
	f.assertHeld(t)
	if rows, err := sweeps.ClaimDue(ctx, 10, time.Minute); err != nil || len(rows) != 0 {
		t.Fatalf("broadcast became eligible for retransmission: rows=%d err=%v", len(rows), err)
	}
	if err := sweeps.MarkSucceeded(ctx, job.ID, proof.Hash); !errors.Is(err, ErrSweepJobStateConflict) {
		t.Fatalf("accepted early success for a broadcast: %v", err)
	}
	if err := sweeps.MarkFailed(ctx, job.ID, errors.New("retry")); !errors.Is(err, ErrSweepJobStateConflict) {
		t.Fatalf("accepted retry for a broadcast: %v", err)
	}
	if err := sweeps.DeferForNetworkState(ctx, job.ID, "paused", time.Minute); !errors.Is(err, ErrSweepJobStateConflict) {
		t.Fatalf("network pause removed a broadcast from finality: %v", err)
	}
	if err := sweeps.MarkBroadcastUncertain(ctx, job.ID, errors.New("late timeout")); !errors.Is(err, ErrSweepJobStateConflict) {
		t.Fatalf("late timeout superseded a recorded broadcast: %v", err)
	}
	// A second installment at this address may not spend the
	// same resources until the first transfer is terminal.
	sibling := ledgerTestTransaction(*source.MerchantID, *source.DomainID, *source.WalletID, uuid.NewString(), "70")
	sibling.ToAddress, sibling.FinalizedAt = source.ToAddress, &now
	checkSweepFinality(t, db.Create(&sibling).Error)
	_, _, err := sweeps.EnqueueForTransaction(ctx, sibling)
	checkSweepFinality(t, err)
	if rows, err := sweeps.ClaimDue(ctx, 10, time.Minute); err != nil || len(rows) != 0 {
		t.Fatalf("same-wallet sweep ran before finality: rows=%d err=%v", len(rows), err)
	}
	for name, mutate := range map[string]func(*models.Transaction){
		"early":        func(p *models.Transaction) { p.Confirmations-- },
		"unfinalized":  func(p *models.Transaction) { p.FinalizedAt = nil },
		"reorganized":  func(p *models.Transaction) { p.ReorgedAt = &now },
		"wrong hash":   func(p *models.Transaction) { p.Hash = source.Hash },
		"wrong sender": func(p *models.Transaction) { p.FromAddress = reserve },
		"wrong target": func(p *models.Transaction) { p.ToAddress = source.ToAddress },
		"wrong chain":  func(p *models.Transaction) { p.ChainID = constants.Base },
		"wrong amount": func(p *models.Transaction) { p.Amount = source.Amount },
		"wrong token":  func(p *models.Transaction) { p.Token = &reserve },
	} {
		bad := proof
		mutate(&bad)
		if changed, err := sweeps.FinalizeSweep(ctx, *job, bad); changed || !errors.Is(err, ErrSweepJobStateConflict) {
			t.Fatalf("%s: changed=%v err=%v", name, changed, err)
		}
		f.assertHeld(t)
	}
	stale, wrongChain := *job, proof
	stale.ChainID, wrongChain.ChainID = constants.Base, constants.Base
	if changed, err := sweeps.FinalizeSweep(ctx, stale, wrongChain); changed || !errors.Is(err, ErrSweepJobStateConflict) {
		t.Fatalf("proof must match the stored chain: changed=%v err=%v", changed, err)
	}
}
