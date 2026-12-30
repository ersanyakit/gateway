package txrescan

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	configuration "core/application/configuration"
	"core/blockchain"
	"core/blockchain/chains"
	"core/constants"
	"core/models"
	"core/repositories"
	"core/services/dbmigrations/testdb"

	"github.com/google/uuid"
)

func TestBackgroundSweepSchedule(t *testing.T) {
	now := time.Now()
	var mu sync.Mutex // checks run in parallel
	calls := map[string]int{}
	watched := watchKey{id: uuid.New()}
	target := func(id string, age time.Duration, key *watchKey) backgroundTarget {
		return backgroundTarget{id: id, since: now.Add(-age), watched: key, check: func(context.Context) error {
			if id == "broken" {
				return errors.New("provider down")
			}
			mu.Lock()
			defer mu.Unlock()
			calls[id]++
			return nil
		}}
	}
	list := []backgroundTarget{target("new", time.Minute, nil), target("old", 48*time.Hour, nil), target("page", time.Minute, &watched)}
	w := &CheckoutWatcher{active: map[watchKey]*addressWatch{watched: {}}, targets: func(context.Context, time.Time) ([]backgroundTarget, error) { return list, nil }}
	next := map[string]time.Time{"gone": now}
	sweep := func(after time.Duration) error { return w.sweepBackground(t.Context(), next, now.Add(after)) }
	for _, after := range []time.Duration{0, 10 * time.Second, 31 * time.Second} {
		if err := sweep(after); err != nil {
			t.Fatal(err)
		}
	}
	if calls["new"] != 2 || calls["old"] != 1 || calls["page"] != 0 {
		t.Fatalf("checks = %v", calls)
	}
	if _, ok := next["gone"]; ok {
		t.Fatal("finished target kept its schedule")
	}
	// The page closed: the background takes over without waiting for a browser.
	if last := w.LastBackgroundCheck(); !last.Equal(now.Add(31 * time.Second)) {
		t.Fatalf("last successful check = %v", last)
	}
	delete(w.active, watched)
	list = append(list, target("broken", time.Minute, nil))
	if err := sweep(32 * time.Second); err == nil {
		t.Fatal("provider failure was not reported")
	}
	if last := w.LastBackgroundCheck(); !last.Equal(now.Add(32 * time.Second)) {
		t.Fatal("one failing address hid the working ones")
	}
	list = list[len(list)-1:]
	if err := sweep(time.Hour); err == nil || !w.LastBackgroundCheck().Equal(now.Add(32*time.Second)) {
		t.Fatal("a sweep with only failures counted as a check")
	}
	if calls["page"] != 1 {
		t.Fatal("closed page is not checked")
	}
	for age := time.Duration(0); age < 30*24*time.Hour; age += time.Hour {
		if backgroundInterval(age) > 20*time.Minute {
			t.Fatal("interval exceeds the shortest provider window")
		}
	}
}

// Real repositories and settlement, simulated address index and transactions.
func TestBackgroundWatchWithoutBrowser(t *testing.T) {
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db := testdb.Open(t)
	check(db.AutoMigrate(
		&models.Merchant{}, &models.Domain{}, &models.Wallet{}, &models.WalletAddressLookup{}, &models.WalletAddress{},
		&models.PaymentSession{}, &models.PaymentDepositAllocation{}, &models.Transaction{}, &models.Deposit{},
		&models.ChainFact{}, &models.ChainState{}, &models.Block{}, &models.MoneyEventInbox{}, &models.MoneyEventOutbox{},
		&models.LedgerEntry{}, &models.LedgerBalanceProjection{}, &models.ReconciliationJob{}, &models.SweepJob{},
	))
	merchant := models.Merchant{ID: uuid.New(), Name: "Store", Email: "shop@example.test", IsActive: true}
	domain := models.Domain{ID: uuid.New(), MerchantID: merchant.ID, DomainURL: "shop.example.test", HDAccountID: 1}
	check(db.Create(&merchant).Error)
	check(db.Create(&domain).Error)
	const sender = "1BitcoinEaterAddressDontSendf59kuE"
	addresses := []string{"1BoatSLRHtKNngkdXEeobR76b53LETtpyT", "1A1zP1eP5QGefi2DMPTfTL5SLmv7DivfNa", "12c6DSiU4Rq3P4ZxziKxzrL5LmMBrzjrJX"}
	products := []string{"checkout:open", "checkout:closed", "static:0:BTC:product:vip"}
	rpc := outboundResponses{"/blocks/tip/height": "110", "/block-height/100": strings.Repeat("b", 64)}
	var wallets []models.Wallet
	for i, address := range addresses {
		wallet := models.Wallet{ID: uuid.New(), DomainID: domain.ID, MerchantID: merchant.ID, HDAccountID: 1, HDAddressId: uint32(i + 1), BitcoinAddress: address, ProductID: products[i], UserID: fmt.Sprint(i), CreatedAt: time.Now().Add(-time.Hour)}
		// Other chains' columns are unique, so give them distinct placeholders.
		for j, column := range []*string{&wallet.EthereumAddress, &wallet.AvalancheAddress, &wallet.BinanceAddress, &wallet.BaseAddress, &wallet.ArbitrumAddress, &wallet.UnichainAddress, &wallet.TronAddress, &wallet.SolanaAddress, &wallet.ChilizAddress} {
			*column = fmt.Sprintf("placeholder-%d-%d", i, j)
		}
		check(db.Create(&wallet).Error)
		check(repositories.NewWalletAddressLookupRepo(db).UpsertWallet(ctx, wallet))
		wallets = append(wallets, wallet)
		hash := strings.Repeat(string(rune('c'+i)), 64)
		tx := fmt.Sprintf(`{"txid":%q,"status":{"confirmed":true,"block_height":100,"block_hash":%q,"block_time":%d},"vin":[{"prevout":{"scriptpubkey_address":%q}}],"vout":[{"scriptpubkey_address":%q,"value":12500}]}`,
			hash, strings.Repeat("b", 64), time.Now().Add(-10*time.Second).Unix(), sender, address)
		rpc["/address/"+address+"/txs"], rpc["/tx/"+hash] = "["+tx+"]", tx
	}
	chain := chains.NewBitcoinChain()
	chain.RPCHttp = []string{"https://wallet-index.example.test"}
	factory := blockchain.NewChainFactory()
	factory.RegisterChain(chain.Name(), chain)
	s := &Service{
		Chains: factory, Registry: configuration.NewAssetRegistry(), client: &http.Client{Transport: rpc},
		Confirmations:   func(constants.ChainID) uint { return 3 },
		WalletRepo:      repositories.NewWalletRepo(repositories.NewDomainRepo(repositories.NewMerchantRepo(db, nil))),
		TransactionRepo: repositories.NewTransactionRepo(db), PaymentRepo: repositories.NewPaymentRepo(db),
		ChainFactRepo: repositories.NewChainFactRepo(db), ChainStateRepo: repositories.NewChainStateRepo(db),
		DepositRepo: repositories.NewDepositRepo(db), LedgerRepo: repositories.NewLedgerRepo(db),
		SweepJobRepo: repositories.NewSweepJobRepo(db), MoneyEventInboxRepo: repositories.NewMoneyEventInboxRepo(db),
	}
	id := chain.ChainID()
	expires := time.Now().Add(time.Hour)
	session := func(i int, status string) models.PaymentSession {
		p := models.PaymentSession{
			MerchantID: merchant.ID, DomainID: domain.ID, WalletID: wallets[i].ID, OrderID: uuid.NewString(), Amount: "10", Currency: "USD", Status: status,
			SelectedChainID: &id, SelectedSymbol: "BTC", SelectedDecimals: 8, DepositAddress: addresses[i], ExpectedAmountRaw: "12500",
			ConfirmationsRequired: 3, CreatedAt: time.Now().Add(-time.Minute), ExpiresAt: &expires,
		}
		check(s.PaymentRepo.Create(ctx, &p))
		return p
	}
	open, closed := session(0, models.PaymentStatusAwaitingPayment), session(1, models.PaymentStatusExpired)

	w := NewCheckoutWatcher(ctx, chain, s)
	next := map[string]time.Time{}
	for i := range 3 {
		check(w.sweepBackground(ctx, next, time.Now().Add(time.Duration(i)*time.Hour)))
	}
	if len(next) != 2 { // the settled checkout is no longer scheduled
		t.Fatalf("scheduled targets = %v", next)
	}
	got, err := s.PaymentRepo.FindByID(ctx, open.ID)
	check(err)
	if got.Status != models.PaymentStatusPaid {
		t.Fatalf("payment sent after the page closed is %s", got.Status)
	}
	got, err = s.PaymentRepo.FindByID(ctx, closed.ID)
	check(err)
	t.Logf("late transfer left the closed checkout %s/%s", got.Status, got.PaymentOutcome)
	for i, address := range addresses {
		var deposits []models.Deposit
		check(db.Find(&deposits, map[string]any{"wallet_id": wallets[i].ID}).Error)
		if len(deposits) != 1 || deposits[0].Status != models.DepositStatusFinalized || deposits[0].AmountRaw != "12500" {
			t.Fatalf("deposits at %s = %+v", address, deposits)
		}
	}
	rows, err := s.LedgerRepo.DomainBalances(ctx, merchant.ID, domain.ID)
	check(err)
	for _, row := range rows {
		if row.Account == models.LedgerAccountMerchantAvailable && row.BalanceRaw != "37500" {
			t.Fatalf("available balance = %s", row.BalanceRaw)
		}
	}
}
