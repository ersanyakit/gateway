package deposits_test

import (
	"context"
	"fmt"
	"math/big"
	"strings"
	"testing"
	"time"

	config "core/application/configuration"
	"core/asset"
	"core/constants"
	"core/models"
	"core/repositories"
	"core/services/database"
	"core/services/dbmigrations/testdb"
	"core/services/deposits"
	"core/types"

	"github.com/google/uuid"
)

func settlementFixture(t *testing.T) (deposits.Dependencies, models.Wallet) {
	t.Helper()
	ctx := t.Context()
	db := testdb.Open(t)
	if err := database.ApplyGORMMigrations(ctx, db); err != nil {
		t.Fatal(err)
	}
	merchant := models.Merchant{ID: uuid.New(), Name: "Shop", Email: "shop@example.test"}
	domain := models.Domain{ID: uuid.New(), MerchantID: merchant.ID, HDAccountID: 1, DomainURL: "shop.example.test"}
	const evm = "0xaBcDef1234567890123456789012345678901234"
	wallet := models.Wallet{
		ID: uuid.New(), DomainID: domain.ID, MerchantID: merchant.ID, ProductID: "checkout:shop",
		HDAccountID: 1, HDAddressId: 1, BitcoinAddress: "bc1test", SolanaAddress: "SoLaNaTest", TronAddress: "TRonTest",
		EthereumAddress: evm, AvalancheAddress: evm, BinanceAddress: evm, BaseAddress: evm,
		ArbitrumAddress: evm, UnichainAddress: evm, ChilizAddress: evm, ChilizSpicyAddress: evm,
	}
	for _, row := range []any{&merchant, &domain, &wallet} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := repositories.NewWalletAddressLookupRepo(db).UpsertWallet(ctx, wallet); err != nil {
		t.Fatal(err)
	}
	return deposits.Dependencies{
		AssetRegistry: config.NewAssetRegistry(), ChainFactRepo: repositories.NewChainFactRepo(db),
		ChainStateRepo: repositories.NewChainStateRepo(db), DepositRepo: repositories.NewDepositRepo(db),
		WalletRepo:      repositories.NewWalletRepo(repositories.NewDomainRepo(repositories.NewMerchantRepo(db, nil))),
		TransactionRepo: repositories.NewTransactionRepo(db), PaymentRepo: repositories.NewPaymentRepo(db),
		LedgerRepo: repositories.NewLedgerRepo(db), MoneyEventInboxRepo: repositories.NewMoneyEventInboxRepo(db),
	}, wallet
}

// Exercise the real observation, finality, matching and ledger path with the
// event shapes emitted by each listener. No RPC access or signing is needed.
func TestDepositSettlementForRegisteredAssets(t *testing.T) {
	testRegisteredAssetSettlement(t, false)
}

// The open checkout path must give the same credit and notification without
// a scanner, persisted block or checkpoint, including repeated delivery.
func TestCheckoutSettlementForRegisteredAssets(t *testing.T) {
	testRegisteredAssetSettlement(t, true)
}

func testRegisteredAssetSettlement(t *testing.T, checkout bool) {
	t.Helper()
	ctx := t.Context()
	deps, wallet := settlementFixture(t)
	delivered := make(map[uuid.UUID]int)
	deps.OnPaymentChanged = func(session *models.PaymentSession) {
		// The callback must run after the commit, when a new reader can see
		// the payment even on SQLite's single connection.
		readCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		stored, err := deps.PaymentRepo.FindByID(readCtx, session.ID)
		if err != nil || stored.Status != models.PaymentStatusPaid || session.Status != stored.Status || session.SessionToken != stored.SessionToken {
			t.Fatalf("uncommitted or incorrect checkout event for %s: %v", session.ID, err)
		}
		delivered[session.ID]++
	}
	// Use the same two-block threshold on all networks to exercise both
	// phases without coupling this test to a deployment's confirmation policy.
	service := deposits.New(deps, func(constants.ChainID) uint { return 2 })
	var payments []models.PaymentSession
	ready := 0
	for _, chain := range constants.AllChainIDs() {
		if _, ok := deps.AssetRegistry.GetNative(chain); !ok {
			t.Fatalf("missing native asset for %s", constants.ChainName(chain))
		}
		blockHash := fmt.Sprintf("block-%d", chain)
		if !checkout {
			if err := deps.TransactionRepo.ObserveCanonicalBlock(ctx, chain, 100, blockHash, ""); err != nil {
				t.Fatal(err)
			}
		}
		for _, a := range deps.AssetRegistry.ListByChain(chain) {
			name := constants.ChainName(chain) + "/" + a.GetSymbol()
			address := repositories.WalletAddressForChainID(wallet, chain)
			amount := "123456"
			block, from, status, symbol := "100", "sender", models.TransactionStatusConfirmed, a.GetSymbol()
			hash := fmt.Sprintf("0x%064x", len(payments)+1)
			event, index := "native_transfer", "tx:0"
			var token *string
			if !a.IsNative() {
				identifier := a.GetIdentifier()
				token = &identifier
				event, index = "token_transfer", "log:0"
			}
			switch chain {
			case constants.Bitcoin:
				event, index = "utxo_transfer", "vout:0"
			case constants.Solana:
				hash = "Signature" + hash
				if a.IsNative() {
					event, index = "sol_transfer", "balance:1"
				} else {
					event, index = "spl_transfer", "ix:0"
				}
			}
			payment := models.PaymentSession{
				MerchantID: wallet.MerchantID, DomainID: wallet.DomainID, WalletID: wallet.ID, OrderID: name,
				Amount: "10", Currency: "USD", Status: models.PaymentStatusAwaitingPayment,
				SelectedChainID: &chain, SelectedToken: token, SelectedSymbol: symbol,
				SelectedDecimals: a.GetDecimals(), DepositAddress: address, ExpectedAmountRaw: amount,
			}
			if err := deps.PaymentRepo.Create(ctx, &payment); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			payments = append(payments, payment)
			confirmations := uint(1)
			if checkout || !a.IsNative() {
				// Already confirmed at observation, bypassing the pending sweep.
				confirmations = 2
				ready++
			}
			fact, err := repositories.BuildChainFact(repositories.ChainFactBuildParams{
				EventType: event, Confirmations: confirmations, ConfirmationsRequired: 2,
				Transaction: types.TransactionParam{
					ChainID: chain, Token: token, Symbol: &symbol, Decimals: a.GetDecimals(),
					Block: &block, BlockHash: &blockHash, Hash: &hash, LogIndex: &index,
					From: &from, To: &address, Amount: &amount, Status: &status,
				},
			})
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			fact.Finalized = confirmations >= fact.ConfirmationsRequired
			if checkout {
				for attempt := range 2 {
					result, err := service.ProcessCheckoutDeposit(ctx, payment, fact)
					if err != nil || result.PaymentsSettled != 1-attempt {
						t.Fatalf("%s attempt %d: settled %d payments, %v", name, attempt, result.PaymentsSettled, err)
					}
				}
				continue
			}
			if _, _, err := deps.ChainFactRepo.Record(ctx, &fact); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
	}

	if checkout {
		for _, model := range []any{&models.Block{}, &models.ChainState{}} {
			var count int64
			if err := deps.ChainFactRepo.DB().Model(model).Count(&count).Error; err != nil || count != 0 {
				t.Fatalf("unexpected checkout %T records: %d, %v", model, count, err)
			}
		}
	} else {
		run := func(wantChanged bool, wantPaid int) {
			t.Helper()
			before := len(delivered)
			result, err := service.ProcessBatch(ctx, 200)
			if err != nil {
				t.Fatal(err)
			}
			for _, id := range constants.AllChainIDs() {
				next := result.NextFinality[id]
				if (len(delivered) == len(payments) && next != 0) || (len(delivered) < len(payments) && next != 101) {
					t.Fatalf("next finality height for %s = %d after %d payments", constants.ChainName(id), next, len(delivered))
				}
			}
			_, changed := result.ChangedMerchants[wallet.MerchantID]
			if changed != wantChanged || len(result.ChangedMerchants) > 1 || result.PaymentsSettled != wantPaid || len(delivered)-before != wantPaid {
				t.Fatalf("unexpected batch result: %+v", result)
			}
		}
		run(true, ready)
		run(false, 0)
		if rows, err := deps.TransactionRepo.ListPendingFinality(ctx, 200); err != nil || len(rows) != 0 {
			t.Fatalf("legacy worker picked up %d deposit transactions: %v", len(rows), err)
		}
		// With more pending deposits than fit into a batch, the scanner must
		// rotate even if none of the confirmations advanced on the first network.
		seen := make(map[uuid.UUID]bool)
		for range len(payments) - ready {
			rows, err := deps.DepositRepo.ListPendingFinality(ctx, 1)
			if err != nil || len(rows) != 1 || seen[rows[0].ID] {
				t.Fatalf("pending deposits starved after %d checks: %v", len(seen), err)
			}
			seen[rows[0].ID] = true
			if _, err := service.ProcessPendingDepositSafely(ctx, rows[0]); err != nil {
				t.Fatal(err)
			}
		}
		for _, chain := range constants.AllChainIDs() {
			if err := deps.ChainStateRepo.Update(ctx, &models.ChainState{ChainID: chain, LastProcessedBlock: 101}); err != nil {
				t.Fatal(err)
			}
		}
		run(true, len(payments)-ready)
		run(false, 0)
	}
	balances, err := deps.LedgerRepo.MerchantBalances(ctx, wallet.MerchantID)
	if err != nil {
		t.Fatal(err)
	}
	for _, payment := range payments {
		t.Run(payment.OrderID, func(t *testing.T) {
			if delivered[payment.ID] != 1 {
				t.Fatalf("checkout notifications = %d, want one", delivered[payment.ID])
			}
			stored, err := deps.PaymentRepo.FindByID(ctx, payment.ID)
			if err != nil {
				t.Fatal(err)
			}
			if stored.Status != models.PaymentStatusPaid || stored.PaidAt == nil || stored.MatchedAmountRaw != payment.ExpectedAmountRaw {
				t.Fatalf("payment status=%s amount=%s", stored.Status, stored.MatchedAmountRaw)
			}
			chain := *payment.SelectedChainID
			// The customer pays the full price. The merchant receives it less commission.
			net, _ := new(big.Int).SetString(payment.ExpectedAmountRaw, 10)
			net.Sub(net, models.PlatformFeeRaw(payment.ExpectedAmountRaw, models.DefaultPlatformFeeBps))
			for _, row := range balances {
				if row.Account == models.LedgerAccountMerchantAvailable && row.ChainID == int64(chain) &&
					row.Symbol == payment.SelectedSymbol && row.Decimals == payment.SelectedDecimals &&
					tokenKey(chain, row.Token) == tokenKey(chain, payment.SelectedToken) && row.BalanceRaw == net.String() {
					return
				}
			}
			t.Fatal("missing or duplicate available credit")
		})
	}
}

func TestDepositSettlementRejectsPreviouslyFailedTransaction(t *testing.T) {
	ctx := t.Context()
	deps, wallet := settlementFixture(t)
	deps.OnPaymentChanged = func(*models.PaymentSession) { t.Fatal("published a failed transfer") }
	hash, index, block, blockHash := "0xfail", "tx:0", "100", "0xblock"
	from, amount, symbol, status := "sender", "123456", "ETH", models.TransactionStatusFailed
	tx := types.TransactionParam{
		Context: ctx, ChainID: constants.Ethereum, Hash: &hash, LogIndex: &index, Block: &block, BlockHash: &blockHash,
		From: &from, To: &wallet.EthereumAddress, Amount: &amount, Symbol: &symbol, Decimals: 18, Status: &status,
	}
	if err := deps.TransactionRepo.Create(tx); err != nil {
		t.Fatal(err)
	}
	status = models.TransactionStatusConfirmed
	fact, err := repositories.BuildChainFact(repositories.ChainFactBuildParams{
		EventType: "native_transfer", Transaction: tx, Confirmations: 2, ConfirmationsRequired: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := deps.ChainFactRepo.Record(ctx, &fact); err != nil {
		t.Fatal(err)
	}
	summary, err := deposits.New(deps, nil).ProcessFactSafely(ctx, fact)
	if err == nil || !strings.Contains(err.Error(), "conflicts with failed transaction") || len(summary.ChangedMerchants) != 0 {
		t.Fatalf("failed transaction accepted: %+v, %v", summary, err)
	}
	for _, model := range []any{&models.Deposit{}, &models.LedgerEntry{}} {
		var count int64
		if err := deps.ChainFactRepo.DB().Model(model).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("unexpected %T rows for failed transfer: %d, %v", model, count, err)
		}
	}
}

func tokenKey(chain constants.ChainID, token *string) string {
	if token == nil {
		return ""
	}
	return asset.NormalizeIdentifier(chain, *token)
}
