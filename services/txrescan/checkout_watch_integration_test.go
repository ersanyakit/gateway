package txrescan

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	configuration "core/application/configuration"
	"core/blockchain/chains"
	"core/constants"
	"core/models"
	"core/repositories"
	"core/services/dbmigrations/testdb"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Only the address index and its individual transaction proofs are simulated.
// Lookup, ownership, settlement and the merchant ledger use real repositories.
func TestCheckoutWatchSettlesVerifiedDepositExactlyOnce(t *testing.T) {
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
	wallet := models.Wallet{
		ID: uuid.New(), DomainID: domain.ID, MerchantID: merchant.ID, HDAccountID: 1, HDAddressId: 1,
		BitcoinAddress: "1BoatSLRHtKNngkdXEeobR76b53LETtpyT", ProductID: "checkout:watch",
	}
	check(db.Create(&merchant).Error)
	check(db.Create(&domain).Error)
	check(db.Create(&wallet).Error)
	check(repositories.NewWalletAddressLookupRepo(db).UpsertWallet(ctx, wallet))

	chain := chains.NewBitcoinChain()
	chain.RPCHttp = []string{"https://wallet-index.example.test"}
	id := chain.ChainID()
	hash, block := strings.Repeat("a", 64), strings.Repeat("b", 64)
	const otherAddress = "1BitcoinEaterAddressDontSendf59kuE"
	observedAt := time.Now().Unix()
	transaction := func(recipient string) string {
		return fmt.Sprintf(`{"txid":%q,"status":{"confirmed":true,"block_height":100,"block_hash":%q,"block_time":%d},
			"vin":[{"prevout":{"scriptpubkey_address":%q}}],"vout":[{"scriptpubkey_address":%q,"value":12500}]}`,
			hash, block, observedAt, otherAddress, recipient)
	}
	receiver := wallet.BitcoinAddress
	rpc := outboundResponses{
		"/address/" + receiver + "/txs": "[" + transaction(receiver) + "]",
		"/tx/" + hash:                   transaction(receiver),
		"/block-height/100":             block,
		"/blocks/tip/height":            "101",
	}
	var published, confirming []uuid.UUID
	var notified []uuid.UUID
	s := &Service{
		Registry: configuration.NewAssetRegistry(), client: &http.Client{Transport: rpc},
		Confirmations:   func(constants.ChainID) uint { return 3 },
		WalletRepo:      repositories.NewWalletRepo(repositories.NewDomainRepo(repositories.NewMerchantRepo(db, nil))),
		TransactionRepo: repositories.NewTransactionRepo(db), PaymentRepo: repositories.NewPaymentRepo(db),
		ChainFactRepo: repositories.NewChainFactRepo(db), ChainStateRepo: repositories.NewChainStateRepo(db),
		DepositRepo: repositories.NewDepositRepo(db), LedgerRepo: repositories.NewLedgerRepo(db),
		SweepJobRepo:        repositories.NewSweepJobRepo(db),
		MoneyEventInboxRepo: repositories.NewMoneyEventInboxRepo(db),
		OnPaymentChanged: func(p *models.PaymentSession) {
			if p.AwaitingCheckoutConfirmations(time.Now()) {
				confirming = append(confirming, p.ID)
				return
			}
			published = append(published, p.ID)
		},
		NotifyMerchant: func(id uuid.UUID) { notified = append(notified, id) },
	}
	create := func() models.PaymentSession {
		t.Helper()
		expires := time.Now().Add(time.Hour)
		p := models.PaymentSession{
			MerchantID: merchant.ID, DomainID: domain.ID, WalletID: wallet.ID, OrderID: uuid.NewString(),
			Amount: "10", Currency: "USD", Status: models.PaymentStatusAwaitingPayment,
			SelectedChainID: &id, SelectedSymbol: "BTC", SelectedDecimals: 8, DepositAddress: receiver,
			ExpectedAmountRaw: "12500", ConfirmationsRequired: 3, CreatedAt: time.Now().Add(-time.Minute), ExpiresAt: &expires,
		}
		check(s.PaymentRepo.Create(ctx, &p))
		return p
	}
	assertCount := func(model any, want int64) {
		t.Helper()
		var got int64
		check(db.Model(model).Count(&got).Error)
		if got != want {
			t.Fatalf("%T rows=%d want %d", model, got, want)
		}
	}
	assertNoCredit := func() {
		t.Helper()
		for _, row := range []any{&models.ChainFact{}, &models.Deposit{}, &models.Transaction{}, &models.PaymentDepositAllocation{}, &models.LedgerEntry{}, &models.SweepJob{}, &models.Block{}, &models.ChainState{}} {
			assertCount(row, 0)
		}
		if len(published) != 0 || len(notified) != 0 {
			t.Fatalf("premature notifications: %v %v", published, notified)
		}
	}

	p := create()
	rpc["/blocks/tip/height"] = "102"
	// The address index can suggest a stale or unrelated transaction.
	observedAt = p.CreatedAt.Unix() - 1
	rpc["/tx/"+hash] = transaction(receiver)
	check(s.checkCheckout(ctx, chain, p))
	assertNoCredit()
	observedAt = time.Now().Unix()
	rpc["/tx/"+hash] = transaction(otherAddress)
	check(s.checkCheckout(ctx, chain, p))
	assertNoCredit()
	rpc["/tx/"+hash] = transaction(receiver)
	mismatch := p
	mismatch.DomainID = uuid.New()
	check(s.checkCheckout(ctx, chain, mismatch))
	assertNoCredit()

	// A refreshed quote can reuse the address and the asset. An in-flight
	// lookup for the previous quote must neither reserve nor settle a receipt.
	staleQuote := p
	staleQuote.ExpectedAmountRaw = "12000"
	rpc["/blocks/tip/height"] = "101"
	check(s.checkCheckout(ctx, chain, staleQuote))
	assertNoCredit()
	rpc["/blocks/tip/height"] = "102"
	if err := s.checkCheckout(ctx, chain, staleQuote); !errors.Is(err, repositories.ErrChainFactInvalid) {
		t.Fatalf("expected stale quote rejection, got %v", err)
	}
	assertNoCredit()

	// A poll can still hold a pre-cancellation snapshot after the DB commit.
	canceled, changed, err := s.PaymentRepo.Cancel(ctx, p.SessionToken)
	check(err)
	if !changed || canceled.Status != models.PaymentStatusCanceled {
		t.Fatal("checkout was not canceled")
	}
	check(s.checkCheckout(ctx, chain, *canceled))
	if err := s.checkCheckout(ctx, chain, p); err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("unexpected stale cancellation error: %v", err)
	}
	assertNoCredit()
	for i, prefix := range []string{"c", "d"} {
		p = create()
		if i > 0 {
			// The address index may still list a previous checkout's receipt.
			check(s.checkCheckout(ctx, chain, p))
			assertCount(&models.Deposit{}, 1)
			if len(published) != 1 {
				t.Fatal("an already consumed receipt changed another checkout")
			}
		}
		hash = strings.Repeat(prefix, 64)
		rpc["/address/"+receiver+"/txs"] = "[" + transaction(receiver) + "]"
		rpc["/tx/"+hash] = transaction(receiver)
		required := uint(3 + i)
		if i > 0 {
			// A stricter checkout must wait even when the chain minimum is met.
			p.ConfirmationsRequired = required
			check(db.Model(&p).Update("confirmations_required", required).Error)
			check(s.checkCheckout(ctx, chain, p))
			assertCount(&models.Deposit{}, 1)
			assertCount(&models.SweepJob{}, 1)
			if len(confirming) != 1 || confirming[0] != p.ID || len(notified) != 2 {
				t.Fatal("stricter threshold should only signal confirmation in progress")
			}
			rpc["/blocks/tip/height"] = "103"
		}
		check(s.checkCheckout(ctx, chain, p))
		check(s.checkCheckout(ctx, chain, p)) // another tab still has the old snapshot
		got, err := s.PaymentRepo.FindByID(ctx, p.ID)
		check(err)
		if got.Status != models.PaymentStatusPaid || got.PaidAt == nil || got.PaymentOutcome != models.PaymentOutcomeExact ||
			got.MatchedAmountRaw != p.ExpectedAmountRaw || txRescanPtrString(got.TxHash) != hash {
			t.Fatalf("payment status=%s outcome=%s matched=%s hash=%v", got.Status, got.PaymentOutcome, got.MatchedAmountRaw, got.TxHash)
		}
		if len(published) != i+1 || published[i] != p.ID || len(notified) != i+1+len(confirming) || notified[len(notified)-1] != merchant.ID {
			t.Fatalf("unexpected checkout notifications: %v %v", published, notified)
		}
		assertCount(&models.Block{}, 0)
		assertCount(&models.ChainState{}, 0)
		for _, model := range []any{&models.ChainFact{}, &models.Deposit{}, &models.Transaction{}, &models.PaymentDepositAllocation{}, &models.SweepJob{}} {
			assertCount(model, int64(i+1))
		}
		var deposit models.Deposit
		check(db.First(&deposit, map[string]any{"tx_hash": hash}).Error)
		if deposit.Status != models.DepositStatusFinalized || deposit.Confirmations != required || deposit.ConfirmationsRequired != required || got.ConfirmationsRequired != required {
			t.Fatalf("unexpected deposit: %+v", deposit)
		}
	}
	// Simulate a receipt consumed by the old scanner while still confirming.
	// Its already completed observation inbox must not block proof of finality.
	p = create()
	hash = strings.Repeat("e", 64)
	rpc["/address/"+receiver+"/txs"] = "[" + transaction(receiver) + "]"
	rpc["/tx/"+hash] = transaction(receiver)
	rpc["/blocks/tip/height"] = "101"
	candidates, err := s.checkoutCandidates(ctx, chain, hash, p)
	check(err)
	if len(candidates) != 1 {
		t.Fatal("expected one transaction for legacy receipt")
	}
	legacy := candidates[0]
	fact, err := s.recordRescanFact(ctx, legacy)
	check(err)
	summary, err := s.depositProcessor().ProcessFactSafely(ctx, *fact)
	check(err)
	if summary.DepositsCreated != 1 || summary.Finalized != 0 {
		t.Fatal("expected one confirming receipt")
	}
	assertCount(&models.Block{}, 1)
	assertCount(&models.SweepJob{}, 2)
	rpc["/blocks/tip/height"] = "102"
	check(s.checkCheckout(ctx, chain, p))
	check(s.checkCheckout(ctx, chain, p))
	got, err := s.PaymentRepo.FindByID(ctx, p.ID)
	check(err)
	if got.Status != models.PaymentStatusPaid || len(published) != 3 || published[2] != p.ID {
		t.Fatalf("legacy receipt failed to settle exactly once: %s, %v", got.Status, published)
	}
	assertCount(&models.Block{}, 1)
	assertCount(&models.ChainState{}, 0)
	assertCount(&models.Deposit{}, 3)
	assertCount(&models.SweepJob{}, 3)
	assertAvailable := func(want string) {
		t.Helper()
		rows, err := s.LedgerRepo.DomainBalances(ctx, merchant.ID, domain.ID)
		check(err)
		for _, row := range rows {
			if row.Account == models.LedgerAccountMerchantAvailable && row.ChainID == int64(id) &&
				row.Symbol == "BTC" && row.Decimals == 8 && row.BalanceRaw == want {
				return
			}
		}
		t.Fatalf("expected %s available, got %+v", want, rows)
	}
	assertAvailable("37500")

	// A finalized installment must leave an aggregate checkout open. The
	// index keeps returning it when the second installment arrives.
	p = create()
	p.SettlementPolicy, p.ExpectedAmountRaw = models.PaymentSettlementPolicyAggregate, "25000"
	check(db.Model(&p).Select("settlement_policy", "expected_amount_raw").Updates(&p).Error)
	hash = strings.Repeat("f", 64)
	first := transaction(receiver)
	rpc["/address/"+receiver+"/txs"] = "[" + first + "]"
	rpc["/tx/"+hash] = first
	check(s.checkCheckout(ctx, chain, p))
	partial, err := s.PaymentRepo.FindByID(ctx, p.ID)
	check(err)
	if partial.Status != models.PaymentStatusPartialPaid || partial.PaymentOutcome != models.PaymentOutcomePartialAggregating ||
		partial.ConfirmedAt == nil || partial.MatchedAmountRaw != "12500" || !checkoutOpen(*partial, id) {
		t.Fatalf("first contribution did not leave checkout open: %s %s %s", partial.Status, partial.PaymentOutcome, partial.MatchedAmountRaw)
	}
	check(s.checkCheckout(ctx, chain, *partial))
	assertCount(&models.PaymentDepositAllocation{}, 4)
	assertAvailable("50000")
	hash = strings.Repeat("1", 64)
	rpc["/address/"+receiver+"/txs"] = "[" + first + "," + transaction(receiver) + "]"
	rpc["/tx/"+hash] = transaction(receiver)
	check(s.checkCheckout(ctx, chain, *partial))
	check(s.checkCheckout(ctx, chain, *partial)) // duplicate poll with stale state
	got, err = s.PaymentRepo.FindByID(ctx, p.ID)
	check(err)
	if got.Status != models.PaymentStatusPaid || got.PaymentOutcome != models.PaymentOutcomeAggregateComplete ||
		got.MatchedAmountRaw != "25000" || txRescanPtrString(got.TxHash) != hash || checkoutOpen(*got, id) {
		t.Fatalf("second contribution did not settle checkout: %s %s %s", got.Status, got.PaymentOutcome, got.MatchedAmountRaw)
	}
	if len(published) != 5 || published[3] != p.ID || published[4] != p.ID || len(notified) != 5+len(confirming) {
		t.Fatalf("unexpected aggregate notifications: %v %v", published, notified)
	}
	assertCount(&models.PaymentDepositAllocation{}, 5)
	assertCount(&models.Deposit{}, 5)
	assertAvailable("62500")

	// An on-time receipt survives a restart and the original deadline. Its
	// transaction hash is sufficient, even if the address index drops it.
	p = create()
	observedAt = time.Now().Add(-5 * time.Second).Unix()
	hash = strings.Repeat("2", 64)
	rpc["/address/"+receiver+"/txs"] = "[" + transaction(receiver) + "]"
	rpc["/tx/"+hash] = transaction(receiver)
	rpc["/blocks/tip/height"] = "101"
	check(s.checkCheckout(ctx, chain, p))
	check(s.checkCheckout(ctx, chain, p)) // stale poll must not extend or duplicate the hold
	held, err := s.PaymentRepo.FindByID(ctx, p.ID)
	check(err)
	if !held.AwaitingCheckoutConfirmations(time.Now()) || len(held.CheckoutPendingTransfers) != 1 ||
		held.CheckoutPendingTransfers[0].TxHash != hash || held.TxHash != nil || held.ConfirmedAt != nil ||
		len(confirming) != 2 || confirming[1] != p.ID || len(published) != 5 {
		t.Fatalf("missing or duplicated pending transfer: %+v", held.CheckoutPendingTransfers)
	}
	if _, canceled, err := s.PaymentRepo.Cancel(ctx, p.SessionToken); err != nil || canceled {
		t.Fatalf("canceling a transfer in flight: canceled=%v err=%v", canceled, err)
	}
	if _, err := s.PaymentRepo.ResetSelection(ctx, p.SessionToken); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("asset change while confirming: %v", err)
	}
	deadline := time.Now().Add(-time.Second)
	check(db.Model(&p).Update("expires_at", deadline).Error)
	if _, changed, err := s.PaymentRepo.Expire(ctx, p.SessionToken); err != nil || changed {
		t.Fatalf("single expiry ignored pending receipt: %t %v", changed, err)
	}
	expired, _, err := s.PaymentRepo.MarkExpiredSessionsWithMerchants(ctx)
	check(err)
	if expired != 0 {
		t.Fatal("expiry sweep released a pending checkout")
	}
	held, err = s.PaymentRepo.FindByID(ctx, p.ID)
	check(err)
	if !checkoutOpen(*held, id) {
		t.Fatal("on-time receipt could not be verified after expiry")
	}
	delete(rpc, "/address/"+receiver+"/txs")
	rpc["/blocks/tip/height"] = "102"
	rpc["/tx/"+hash] = strings.Replace(transaction(receiver), "12500", "12600", 1)
	check(s.checkCheckout(ctx, chain, *held))
	rpc["/tx/"+hash] = transaction(otherAddress)
	check(s.checkCheckout(ctx, chain, *held))
	observedAt = time.Now().Unix()
	rpc["/tx/"+hash] = transaction(receiver)
	check(s.checkCheckout(ctx, chain, *held))
	assertCount(&models.Deposit{}, 5)
	assertCount(&models.SweepJob{}, 5)
	assertAvailable("62500")
	observedAt = deadline.Add(-4 * time.Second).Unix()
	rpc["/tx/"+hash] = transaction(receiver)
	check(s.checkCheckout(ctx, chain, *held))
	check(s.checkCheckout(ctx, chain, *held))
	got, err = s.PaymentRepo.FindByID(ctx, p.ID)
	check(err)
	if got.Status != models.PaymentStatusPaid || got.CheckoutPendingUntil != nil || len(got.CheckoutPendingTransfers) != 0 ||
		txRescanPtrString(got.TxHash) != hash || len(published) != 6 || published[5] != p.ID {
		t.Fatalf("late confirmation failed to settle exactly once: status=%s published=%v", got.Status, published)
	}
	assertCount(&models.Block{}, 1) // only the legacy fixture
	assertCount(&models.ChainState{}, 0)
	assertCount(&models.Deposit{}, 6)
	assertCount(&models.SweepJob{}, 6)
	assertAvailable("75000")

	// An orphaned receipt cannot hold a checkout open indefinitely.
	p = create()
	hash = strings.Repeat("3", 64)
	rpc["/address/"+receiver+"/txs"] = "[" + transaction(receiver) + "]"
	rpc["/tx/"+hash] = transaction(receiver)
	rpc["/blocks/tip/height"] = "101"
	check(s.checkCheckout(ctx, chain, p))
	check(db.Model(&p).Updates(map[string]any{"expires_at": deadline, "checkout_pending_until": deadline}).Error)
	expired, _, err = s.PaymentRepo.MarkExpiredSessionsWithMerchants(ctx)
	check(err)
	got, err = s.PaymentRepo.FindByID(ctx, p.ID)
	check(err)
	if expired != 1 || got.Status != models.PaymentStatusExpired || got.CheckoutPendingUntil != nil || len(got.CheckoutPendingTransfers) != 0 || checkoutOpen(*got, id) {
		t.Fatal("abandoned confirmation was not released")
	}
	assertAvailable("75000")

	// Two on-time installments can finalize independently after expiry.
	// A temporary failure fetching the first must not hide the second.
	p = create()
	p.SettlementPolicy, p.ExpectedAmountRaw = models.PaymentSettlementPolicyAggregate, "25000"
	check(db.Model(&p).Select("settlement_policy", "expected_amount_raw").Updates(&p).Error)
	observedAt = time.Now().Add(-5 * time.Second).Unix()
	hash = strings.Repeat("4", 64)
	firstHash := hash
	first = transaction(receiver)
	rpc["/address/"+receiver+"/txs"] = "[" + first + "]"
	rpc["/tx/"+hash] = first
	check(s.checkCheckout(ctx, chain, p))
	held, err = s.PaymentRepo.FindByID(ctx, p.ID)
	check(err)
	delete(rpc, "/tx/"+firstHash)
	hash = strings.Repeat("5", 64)
	rpc["/address/"+receiver+"/txs"] = "[" + first + "," + transaction(receiver) + "]"
	rpc["/tx/"+hash] = transaction(receiver)
	if err := s.checkCheckout(ctx, chain, *held); err == nil {
		t.Fatal("expected first proof to be temporarily unavailable")
	}
	deadline = time.Now().Add(-time.Second)
	check(db.Model(&p).Update("expires_at", deadline).Error)
	held, err = s.PaymentRepo.FindByID(ctx, p.ID)
	check(err)
	if len(held.CheckoutPendingTransfers) != 2 || !checkoutOpen(*held, id) {
		t.Fatal("missing pending installment")
	}
	delete(rpc, "/address/"+receiver+"/txs")
	rpc["/blocks/tip/height"] = "102"
	if err := s.checkCheckout(ctx, chain, *held); err == nil {
		t.Fatal("expected first proof to remain unavailable")
	}
	partial, err = s.PaymentRepo.FindByID(ctx, p.ID)
	check(err)
	if partial.Status != models.PaymentStatusPartialPaid || partial.MatchedAmountRaw != "12500" ||
		len(partial.CheckoutPendingTransfers) != 1 || partial.CheckoutPendingTransfers[0].TxHash != firstHash || !checkoutOpen(*partial, id) {
		t.Fatal("finalizing one installment released the other")
	}
	assertAvailable("87500")
	rpc["/tx/"+firstHash] = first
	check(s.checkCheckout(ctx, chain, *partial))
	check(s.checkCheckout(ctx, chain, *held))
	got, err = s.PaymentRepo.FindByID(ctx, p.ID)
	check(err)
	if got.Status != models.PaymentStatusPaid || got.PaymentOutcome != models.PaymentOutcomeAggregateComplete ||
		got.CheckoutPendingUntil != nil || len(got.CheckoutPendingTransfers) != 0 || got.MatchedAmountRaw != "25000" {
		t.Fatal("two pending transfers did not settle exactly once after expiry")
	}
	assertCount(&models.PaymentDepositAllocation{}, 8)
	assertCount(&models.Deposit{}, 8)
	assertCount(&models.Block{}, 1) // only the legacy fixture
	assertCount(&models.ChainState{}, 0)
	assertAvailable("100000")

	// Legacy donation links remain payable even when an old expiry worker
	// marked them expired. Only a verified payment may change that status.
	p = create()
	deadline = time.Now().Add(-30 * time.Second)
	p.Status, p.ExpiresAt = models.PaymentStatusExpired, &deadline
	if checkoutOpen(p, id) {
		t.Fatal("expired fixed checkout is still open")
	}
	p.LinkType, p.ExpectedAmountRaw = models.PaymentLinkTypeDonation, ""
	check(db.Model(&p).Select("link_type", "status", "expires_at", "expected_amount_raw").Updates(&p).Error)
	hash, observedAt = strings.Repeat("6", 64), time.Now().Unix()
	rpc["/address/"+receiver+"/txs"] = "[" + transaction(receiver) + "]"
	rpc["/tx/"+hash] = transaction(receiver)
	rpc["/blocks/tip/height"] = "101"
	check(s.checkCheckout(ctx, chain, p))
	held, err = s.PaymentRepo.FindByID(ctx, p.ID)
	check(err)
	if held.Status != models.PaymentStatusExpired || !held.AwaitingCheckoutConfirmations(time.Now()) {
		t.Fatal("legacy donation did not retain the transfer for confirmation")
	}
	assertAvailable("100000")
	delete(rpc, "/address/"+receiver+"/txs")
	rpc["/blocks/tip/height"] = "102"
	check(s.checkCheckout(ctx, chain, *held))
	check(s.checkCheckout(ctx, chain, *held))
	got, err = s.PaymentRepo.FindByID(ctx, p.ID)
	check(err)
	if got.Status != models.PaymentStatusPaid || got.PaymentOutcome != models.PaymentOutcomeDonation ||
		got.CheckoutPendingUntil != nil || txRescanPtrString(got.TxHash) != hash || checkoutOpen(*got, id) {
		t.Fatal("confirmed legacy donation did not complete checkout")
	}
	assertCount(&models.Deposit{}, 9)
	assertCount(&models.Block{}, 1)
	assertAvailable("112500")
}

func TestCheckoutOpenConfirmedContribution(t *testing.T) {
	id, now := constants.Bitcoin, time.Now()
	for _, tc := range []struct {
		status, outcome, policy string
		open                    bool
	}{
		{models.PaymentStatusPartialPaid, models.PaymentOutcomePartialAggregating, models.PaymentSettlementPolicyAggregate, true},
		{models.PaymentStatusAwaitingPayment, models.PaymentOutcomePartialAggregating, models.PaymentSettlementPolicyAggregate, false},
		{models.PaymentStatusPartialPaid, models.PaymentOutcomePartialAggregating, models.PaymentSettlementPolicySingle, false},
		{models.PaymentStatusPartialPaid, "", models.PaymentSettlementPolicyAggregate, false},
	} {
		p := models.PaymentSession{
			ID: uuid.New(), SelectedChainID: &id, SelectedSymbol: "BTC", DepositAddress: "test", ConfirmedAt: &now,
			Status: tc.status, PaymentOutcome: tc.outcome, SettlementPolicy: tc.policy,
		}
		if checkoutOpen(p, id) != tc.open {
			t.Errorf("checkout eligibility with a confirmed contribution: %+v", tc)
		}
	}
}
