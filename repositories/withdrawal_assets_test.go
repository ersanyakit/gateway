package repositories

import (
	"errors"
	"testing"
	"time"

	configuration "core/application/configuration"
	"core/asset"
	"core/constants"
	"core/models"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Exercise the same chain and contract/mint identifiers that the merchant can
// select. Synthetic deposits and broadcasts keep the test independent of RPCs.
func TestWithdrawalLifecycleForRegisteredAssets(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(
		&models.Merchant{}, &models.Domain{}, &models.Wallet{}, &models.WithdrawalRequest{},
		&models.OutboundTransaction{}, &models.LedgerEntry{}, &models.LedgerBalanceProjection{},
	); err != nil {
		t.Fatal(err)
	}
	for _, item := range configuration.NewAssetRegistry().ListAll() {
		for _, outcome := range []string{models.WithdrawalStatusFinalized, models.WithdrawalStatusFailed, models.WithdrawalStatusRejected} {
			t.Run(constants.ChainName(item.GetChainID())+"/"+item.GetSymbol()+"/"+outcome, func(t *testing.T) {
				checkWithdrawalLifecycle(t, db, item, outcome)
			})
		}
	}
}

func checkWithdrawalLifecycle(t *testing.T, db *gorm.DB, item asset.Asset, outcome string) {
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	// Keep the worker queue isolated without recreating the schema per asset.
	tx := db.Begin()
	check(tx.Error)
	t.Cleanup(func() { check(tx.Rollback().Error) })
	merchant, domain, wallet := seedWithdrawalOwner(t, tx)
	ledger := NewLedgerRepo(tx)
	requests := NewWithdrawalRequestRepo(tx)
	queue := NewOutboundTransactionRepo(tx)
	deposit := ledgerTestTransaction(merchant, domain, wallet, uuid.NewString(), "100")
	deposit.ChainID, deposit.Symbol, deposit.Decimals = item.GetChainID(), item.GetSymbol(), item.GetDecimals()
	if !item.IsNative() {
		token := item.GetIdentifier()
		deposit.Token = &token
	}
	check(ledger.PostStandaloneDepositAvailable(ctx, deposit))

	request := models.WithdrawalRequest{
		ID: uuid.New(), MerchantID: merchant, DomainID: &domain, WalletID: wallet,
		Chain: constants.ChainName(deposit.ChainID), Symbol: deposit.Symbol, Decimals: deposit.Decimals,
		Token: deposit.Token, AmountRaw: "25", ToAddress: "test-destination",
	}
	assertBalance := func(available, transit string) {
		t.Helper()
		rows, err := ledger.DomainBalances(ctx, merchant, domain)
		check(err)
		expectedToken := NormalizeWalletLookupAddress(deposit.ChainID, stringPtrValue(deposit.Token))
		for _, row := range rows {
			if row.ChainID != int64(deposit.ChainID) || row.Symbol != deposit.Symbol || row.Decimals != deposit.Decimals ||
				NormalizeWalletLookupAddress(deposit.ChainID, stringPtrValue(row.Token)) != expectedToken {
				t.Fatalf("balance for unexpected asset: %+v", row)
			}
		}
		got := ledgerRowsByAccount(rows)
		if got[models.LedgerAccountMerchantAvailable] != available || got[models.LedgerAccountWithdrawalTransit] != transit {
			t.Fatalf("balances = %v, want available %s and in transit %s", got, available, transit)
		}
	}
	check(requests.CreateWithHold(ctx, &request, ledger))
	if err := requests.CreateWithHold(ctx, &request, ledger); err == nil {
		t.Fatal("duplicate withdrawal was accepted")
	}
	assertBalance("75", "25")

	const reviewer = "admin@example.test"
	const hash = "test-broadcast"
	assertOutbound := func(status string, final bool) {
		t.Helper()
		var out models.OutboundTransaction
		check(tx.First(&out, eq("resource_id", request.ID)).Error)
		if out.Status != status || out.TxHash != hash || out.Attempts != 1 || out.BroadcastedAt == nil ||
			(out.FinalizedAt != nil) != final || out.NextRunAt != nil || out.LockedUntil != nil {
			t.Fatalf("expected %s without a pending retry, got %+v", status, out)
		}
	}
	finish := func() error { return requests.MarkRejected(ctx, request.ID, reviewer, "rejected") }
	if outcome != models.WithdrawalStatusRejected {
		approved, outbound, err := requests.ApproveForOutbound(ctx, request.ID, reviewer, ledger, queue)
		check(err)
		if approved.Status != models.WithdrawalStatusProcessing || outbound.Status != models.OutboundStatusPrepared ||
			outbound.ChainID != deposit.ChainID || outbound.Symbol != deposit.Symbol || outbound.Decimals != deposit.Decimals ||
			stringPtrValue(outbound.Token) != stringPtrValue(deposit.Token) || outbound.AmountRaw != request.AmountRaw {
			t.Fatalf("incorrect outbound intent: %+v", outbound)
		}
		if _, _, err := requests.ApproveForOutbound(ctx, request.ID, reviewer, ledger, queue); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("duplicate approval error = %v", err)
		}
		requireRecordCount(t, tx, &models.OutboundTransaction{}, eq("resource_id", request.ID), 1)
		check(queue.MarkBroadcastAttempted(ctx, outbound.ID))
		check(queue.MarkBroadcasted(ctx, outbound.ID, hash))
		check(requests.RecordBroadcast(ctx, request.ID, reviewer, hash))
		check(requests.RecordBroadcast(ctx, request.ID, reviewer, hash))
		assertOutbound(models.OutboundStatusBroadcasted, false)
		processing, err := requests.Find(ctx, request.ID)
		check(err)
		if processing.Status != models.WithdrawalStatusProcessing || processing.TxHash != hash || processing.BroadcastedAt == nil || processing.FinalizedAt != nil {
			t.Fatalf("broadcast must await finality: %+v", processing)
		}
		requireRecordCount(t, tx, &models.MoneyEventOutbox{}, eq("event_id", request.ID.String()+":"+constants.WebhookEventPayoutBroadcastV1), 1)
		assertBalance("75", "25")
		if outcome == models.WithdrawalStatusFinalized {
			finish = func() error { return requests.FinalizeProcessingWithLedger(ctx, request.ID, ledger) }
		} else {
			finish = func() error {
				return requests.MarkFailedFinalWithLedgerRelease(ctx, request.ID, reviewer, "failed", ledger)
			}
		}
	}
	check(finish())
	if err := finish(); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("repeated %s transition error = %v", outcome, err)
	}
	after, err := requests.Find(ctx, request.ID)
	check(err)
	if after.Status != outcome {
		t.Fatalf("withdrawal status = %s, want %s", after.Status, outcome)
	}
	if outcome != models.WithdrawalStatusRejected && (after.TxHash != hash || after.FinalizedAt == nil) {
		t.Fatalf("terminal broadcast missing hash or finality: %+v", after)
	}
	entry := models.LedgerEntryTypeWithdrawalRelease
	if outcome == models.WithdrawalStatusFinalized {
		check(queue.MarkResourceFinalized(ctx, models.OutboundResourceWithdrawal, request.ID))
		assertOutbound(models.OutboundStatusFinalized, true)
		entry = models.LedgerEntryTypeWithdrawalDebit
		assertBalance("75", "0")
	} else {
		if outcome == models.WithdrawalStatusFailed {
			check(queue.MarkResourceTerminalFailed(ctx, models.OutboundResourceWithdrawal, request.ID, errors.New("failed")))
			assertOutbound(models.OutboundStatusFailed, true)
		} else {
			requireRecordCount(t, tx, &models.OutboundTransaction{}, eq("resource_id", request.ID), 0)
		}
		assertBalance("100", "0")
	}
	requireLedgerCount(t, tx, 2, clause.And(eq("withdrawal_id", request.ID), eq("entry_type", entry)))
	due, err := queue.ClaimDue(ctx, []string{models.OutboundResourceWithdrawal}, 1, time.Minute)
	check(err)
	if len(due) != 0 {
		t.Fatalf("worker reclaimed %s withdrawal", outcome)
	}
}
