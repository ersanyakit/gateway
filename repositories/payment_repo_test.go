package repositories

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"strings"
	"testing"
	"time"

	"core/constants"
	"core/models"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func TestPaymentRepoRecordCheckoutOrigin(t *testing.T) {
	ctx := t.Context()
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(&models.Merchant{}, &models.Domain{}, &models.Wallet{}, &models.PaymentSession{}); err != nil {
		t.Fatal(err)
	}
	merchant, domain, wallet := seedPaymentMatchScope(t, ctx, db, "checkout-origin")
	repo := NewPaymentRepo(db)
	create := func(t *testing.T, session models.PaymentSession) models.PaymentSession {
		t.Helper()
		session.MerchantID, session.DomainID, session.WalletID = merchant, domain, wallet
		session.OrderID, session.Amount, session.Currency = uuid.NewString(), "10", "USD"
		if err := repo.Create(ctx, &session); err != nil {
			t.Fatal(err)
		}
		return session
	}
	read := func(t *testing.T, id uuid.UUID) models.PaymentSession {
		t.Helper()
		var session models.PaymentSession
		if err := db.First(&session, eq("id", id)).Error; err != nil {
			t.Fatal(err)
		}
		return session
	}

	t.Run("first_visit_survives_revisit_and_stale_save", func(t *testing.T) {
		session := create(t, models.PaymentSession{})
		stale := read(t, session.ID)
		if changed, err := repo.RecordCheckoutOrigin(ctx, session.ID, " 2001:0db8::1 ", " tr "); err != nil || !changed {
			t.Fatalf("first visit changed=%v err=%v", changed, err)
		}
		if changed, err := repo.RecordCheckoutOrigin(ctx, session.ID, "192.0.2.3", "DE"); err != nil || changed {
			t.Fatalf("repeat visit changed=%v err=%v", changed, err)
		}
		if !read(t, session.ID).UpdatedAt.Equal(stale.UpdatedAt) {
			t.Fatal("checkout visit changed the payment timestamp")
		}
		stale.Status = models.PaymentStatusCanceled
		if err := db.Save(&stale).Error; err != nil {
			t.Fatal(err)
		}
		got := read(t, session.ID)
		if got.CheckoutIP != "2001:db8::1" || got.CheckoutCountryCode != "TR" || got.Status != models.PaymentStatusCanceled {
			t.Fatalf("stale save left origin %q %q and status %q", got.CheckoutIP, got.CheckoutCountryCode, got.Status)
		}
		data, err := json.Marshal(got)
		if err != nil || strings.Contains(string(data), got.CheckoutIP) || strings.Contains(string(data), `"TR"`) {
			t.Fatalf("session JSON must omit checkout origin, err=%v", err)
		}
	})

	t.Run("existing_origin_at_creation", func(t *testing.T) {
		session := create(t, models.PaymentSession{CheckoutIP: "192.0.2.10"})
		if changed, err := repo.RecordCheckoutOrigin(ctx, session.ID, "192.0.2.11", "DE"); err != nil || changed {
			t.Fatalf("second visitor changed=%v err=%v", changed, err)
		}
		if got := read(t, session.ID); got.CheckoutIP != session.CheckoutIP || got.CheckoutCountryCode != "" {
			t.Fatal("second visitor filled an unknown country")
		}
	})

	t.Run("legacy_null_and_bad_input", func(t *testing.T) {
		session := create(t, models.PaymentSession{Status: models.PaymentStatusAwaitingPayment})
		if err := db.Table("payment_sessions").Where(eq("id", session.ID)).UpdateColumn("checkout_ip", nil).Error; err != nil {
			t.Fatal(err)
		}
		for _, input := range []struct{ ip, country string }{
			{"not-an-address", "DE"}, {"fe80::1%eth0", "DE"}, {"192.0.2.1", "DEU"}, {"192.0.2.1", "1!"},
		} {
			if changed, err := repo.RecordCheckoutOrigin(ctx, session.ID, input.ip, input.country); changed || err != gorm.ErrInvalidData {
				t.Fatalf("bad input %+v changed=%v err=%v", input, changed, err)
			}
		}
		if changed, err := repo.RecordCheckoutOrigin(ctx, session.ID, " ", "DE"); err != nil || changed {
			t.Fatalf("empty IP changed=%v err=%v", changed, err)
		}
		if changed, err := repo.RecordCheckoutOrigin(ctx, session.ID, "::ffff:192.0.2.1", ""); err != nil || !changed {
			t.Fatalf("unknown country changed=%v err=%v", changed, err)
		}
		if got := read(t, session.ID); got.CheckoutIP != "192.0.2.1" || got.CheckoutCountryCode != "" {
			t.Fatalf("unexpected origin %q %q", got.CheckoutIP, got.CheckoutCountryCode)
		}
	})

	past := time.Now().Add(-time.Hour)
	for _, tc := range []struct {
		name    string
		session models.PaymentSession
		open    bool
	}{
		{"paid", models.PaymentSession{Status: models.PaymentStatusPaid}, false},
		{"canceled", models.PaymentSession{Status: models.PaymentStatusCanceled}, false},
		{"expired", models.PaymentSession{Status: models.PaymentStatusExpired}, false},
		{"elapsed", models.PaymentSession{ExpiresAt: &past}, false},
		{"failed", models.PaymentSession{Status: models.PaymentStatusFailed}, false},
		{"underpaid", models.PaymentSession{Status: models.PaymentStatusUnderpaid}, false},
		{"overpaid", models.PaymentSession{Status: models.PaymentStatusOverpaid}, false},
		{"partial", models.PaymentSession{Status: models.PaymentStatusPartialPaid}, false},
		{"confirmed", models.PaymentSession{ConfirmedAt: &past}, false},
		{"matched", models.PaymentSession{MatchedAmountRaw: "10"}, false},
		{"donation", models.PaymentSession{LinkType: models.PaymentLinkTypeDonation, Status: models.PaymentStatusExpired, ExpiresAt: &past}, true},
		{"aggregating", models.PaymentSession{Status: models.PaymentStatusPartialPaid, PaymentOutcome: models.PaymentOutcomePartialAggregating, MatchedAmountRaw: "1"}, true},
		{"confirmed aggregate contribution", models.PaymentSession{Status: models.PaymentStatusPartialPaid, PaymentOutcome: models.PaymentOutcomePartialAggregating, SettlementPolicy: models.PaymentSettlementPolicyAggregate, ConfirmedAt: &past, MatchedAmountRaw: "1"}, true},
		{"confirmed single contribution", models.PaymentSession{Status: models.PaymentStatusPartialPaid, PaymentOutcome: models.PaymentOutcomePartialAggregating, SettlementPolicy: models.PaymentSettlementPolicySingle, ConfirmedAt: &past}, false},
		{"confirmed awaiting aggregate", models.PaymentSession{Status: models.PaymentStatusAwaitingPayment, PaymentOutcome: models.PaymentOutcomePartialAggregating, SettlementPolicy: models.PaymentSettlementPolicyAggregate, ConfirmedAt: &past}, false},
		{"confirmed terminal partial", models.PaymentSession{Status: models.PaymentStatusPartialPaid, SettlementPolicy: models.PaymentSettlementPolicyAggregate, ConfirmedAt: &past}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := create(t, tc.session)
			if changed, err := repo.RecordCheckoutOrigin(ctx, session.ID, "192.0.2.2", "DE"); err != nil || changed != tc.open {
				t.Fatalf("checkout origin changed=%v want=%v err=%v", changed, tc.open, err)
			}
			if tc.session.Status == models.PaymentStatusPartialPaid {
				if _, err := repo.ResetSelection(ctx, session.SessionToken); err != gorm.ErrRecordNotFound {
					t.Fatalf("partial payment allowed resetting selection: %v", err)
				}
			}
		})
	}
}

func TestPaymentRepoMerchantProductHistory(t *testing.T) {
	ctx := t.Context()
	db := openRepositoryTestDB(t)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(db.AutoMigrate(&models.Merchant{}, &models.Domain{}, &models.Wallet{}, &models.Product{}, &models.PaymentSession{}))
	merchant, domain, wallet := seedWithdrawalOwner(t, db)
	otherMerchant, otherDomain, otherWallet := seedWithdrawalOwner(t, db)
	products, payments := NewProductRepo(db), NewPaymentRepo(db)
	fixed := models.Product{MerchantID: merchant, DomainID: domain, Name: "Book", Amount: "10", Currency: "USD"}
	donation := models.Product{MerchantID: merchant, DomainID: domain, Name: "Tip", LinkType: models.PaymentLinkTypeDonation, Amount: "0"}
	other := models.Product{MerchantID: otherMerchant, DomainID: otherDomain, Name: "Other", Amount: "12", Currency: "USD"}
	for _, product := range []*models.Product{&fixed, &donation, &other} {
		check(products.Create(ctx, product))
	}
	now := time.Now().UTC().Truncate(time.Second)
	create := func(product models.Product, walletID uuid.UUID, order string, linked, cancel bool) {
		t.Helper()
		now = now.Add(time.Second)
		session := models.PaymentSession{
			MerchantID: product.MerchantID, DomainID: product.DomainID, WalletID: walletID,
			OrderID: order, ProductID: product.ID.String(), LinkType: product.LinkType,
			Amount: product.Amount, Currency: product.Currency, CreatedAt: now,
		}
		if linked {
			snapshot, err := models.MarshalPaymentProductSnapshot(product)
			check(err)
			session.ProductSnapshot = snapshot
		}
		if cancel {
			chain := constants.Ethereum
			session.Status = models.PaymentStatusAwaitingPayment
			session.SelectedChainID, session.SelectedSymbol, session.DepositAddress = &chain, "ETH", "deposit"
		}
		check(payments.Create(ctx, &session))
		if cancel {
			canceled, changed, err := payments.Cancel(ctx, session.SessionToken)
			check(err)
			if !changed || canceled.Status != models.PaymentStatusCanceled {
				t.Fatalf("could not cancel %s", order)
			}
		}
	}
	create(fixed, wallet, "first", true, true)
	create(fixed, wallet, "second", true, true)
	create(fixed, wallet, "pending", true, false)
	create(donation, wallet, "donation", true, true)
	create(fixed, wallet, "direct-invoice", false, true)
	create(other, otherWallet, "other-merchant", true, true)
	_, _, err := products.DeactivateForDomain(ctx, merchant, domain, fixed.ID)
	check(err)

	assertPage := func(rows []models.PaymentSession, total int64, err error, wantTotal int64, orders ...string) {
		t.Helper()
		check(err)
		if total != wantTotal || len(rows) != len(orders) {
			t.Fatalf("page %v: got %d of %d, want %d of %d", orders, len(rows), total, len(orders), wantTotal)
		}
		for i, row := range rows {
			if row.OrderID != orders[i] || row.Merchant.ID != row.MerchantID || row.Domain.ID != row.DomainID {
				t.Fatalf("row %d: got %s, want %s with merchant and domain", i, row.OrderID, orders[i])
			}
			if row.Status == models.PaymentStatusCanceled && (row.DepositAddress != "deposit" || row.SelectedSymbol != "ETH") {
				t.Fatalf("canceled session %s lost its deposit details", row.OrderID)
			}
		}
	}
	const canceled = models.PaymentStatusCanceled
	rows, total, err := payments.ListByMerchantProductPage(ctx, merchant, fixed.ID, "", 1, 20)
	assertPage(rows, total, err, 3, "pending", "second", "first")
	for i, order := range []string{"second", "first"} {
		rows, total, err = payments.ListByMerchantProductPage(ctx, merchant, fixed.ID, canceled, i+1, 1)
		assertPage(rows, total, err, 2, order)
	}
	rows, total, err = payments.ListByMerchantProductPage(ctx, merchant, donation.ID, canceled, 1, 20)
	assertPage(rows, total, err, 1, "donation")
	rows, total, err = payments.ListByMerchantProductPage(ctx, otherMerchant, fixed.ID, "", 1, 20)
	assertPage(rows, total, err, 0)
	rows, total, err = payments.ListByMerchantPage(ctx, merchant, canceled, 1, 20)
	assertPage(rows, total, err, 4, "direct-invoice", "donation", "second", "first")
	rows, total, err = payments.ListPageByStatus(ctx, canceled, 1, 2)
	assertPage(rows, total, err, 5, "other-merchant", "direct-invoice")
	rows, total, err = payments.ListPageByStatus(ctx, canceled, 2, 2)
	assertPage(rows, total, err, 5, "donation", "second")
	rows, total, err = payments.ListPage(ctx, 0, 0)
	assertPage(rows, total, err, 6, "other-merchant", "direct-invoice", "donation", "pending", "second", "first")

	stats, err := payments.StatsByMerchantProduct(ctx, merchant, fixed.ID)
	check(err)
	if !maps.Equal(stats, map[string]int64{canceled: 2, models.PaymentStatusPending: 1}) {
		t.Fatalf("fixed link counts = %v", stats)
	}
	stats, err = payments.StatsByMerchantProduct(ctx, otherMerchant, fixed.ID)
	check(err)
	if len(stats) != 0 {
		t.Fatalf("other merchant saw counts = %v", stats)
	}
	stats, err = payments.StatsByMerchant(ctx, merchant)
	check(err)
	if !maps.Equal(stats, map[string]int64{canceled: 4, models.PaymentStatusPending: 1}) {
		t.Fatalf("merchant counts = %v", stats)
	}
	if _, _, err = payments.ListByMerchantProductPage(ctx, merchant, uuid.Nil, "", 1, 20); err != gorm.ErrInvalidData {
		t.Fatalf("empty product filter error = %v", err)
	}
	if _, err = payments.StatsByMerchantProduct(ctx, merchant, uuid.Nil); err != gorm.ErrInvalidData {
		t.Fatalf("empty product stats error = %v", err)
	}
}

func TestPaymentStatusBlocksCancelIncludesExplicitOutcomeStatuses(t *testing.T) {
	terminalStatuses := []string{
		models.PaymentStatusPaid,
		models.PaymentStatusCanceled,
		models.PaymentStatusExpired,
		models.PaymentStatusFailed,
		models.PaymentStatusUnderpaid,
		models.PaymentStatusOverpaid,
		models.PaymentStatusPartialPaid,
	}
	for _, status := range terminalStatuses {
		if !paymentStatusBlocksCancel(status) {
			t.Fatalf("status %q should block cancel mutation", status)
		}
	}
	if paymentStatusBlocksCancel(models.PaymentStatusAwaitingPayment) {
		t.Fatal("awaiting_payment should remain cancelable")
	}
	if paymentSessionBlocksCancel(models.PaymentSession{Status: models.PaymentStatusExpired, LinkType: models.PaymentLinkTypeDonation}) {
		t.Fatal("expired donation should remain cancelable because donation links do not expire")
	}
}

func TestResetPaymentWebhookDeliveryStateOnlyWhenEventChanges(t *testing.T) {
	sentAt := time.Now().Add(-time.Minute)
	lockedUntil := time.Now().Add(time.Minute)
	session := models.PaymentSession{
		WebhookEvent:       constants.WebhookEventPaymentSucceeded,
		WebhookSentAt:      &sentAt,
		WebhookAttempts:    3,
		WebhookLastError:   "previous failure",
		WebhookLockedUntil: &lockedUntil,
	}
	if resetPaymentWebhookDeliveryStateOnEventChange(&session, constants.WebhookEventPaymentSucceeded) {
		t.Fatal("same event must preserve its delivery state")
	}
	if session.WebhookSentAt == nil || session.WebhookAttempts != 3 || session.WebhookLastError == "" || session.WebhookLockedUntil == nil {
		t.Fatalf("same-event state was reset: %#v", session)
	}
	if !resetPaymentWebhookDeliveryStateOnEventChange(&session, constants.WebhookEventPaymentFailed) {
		t.Fatal("new event must reset prior delivery state")
	}
	if session.WebhookSentAt != nil || session.WebhookAttempts != 0 || session.WebhookLastError != "" || session.WebhookLockedUntil != nil {
		t.Fatalf("new-event state was not reset: %#v", session)
	}
}

func TestPaymentRepoMarkFailedForTestMarksAwaitingSession(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(&models.Merchant{}, &models.Domain{}, &models.Wallet{}, &models.PaymentSession{}); err != nil {
		t.Fatalf("automigrate payment fail test models: %v", err)
	}
	ctx := context.Background()
	repo := NewPaymentRepo(db)
	merchantID, domainID, walletID := seedPaymentMatchScope(t, ctx, db, "admin-test-fail")
	chainID := constants.Ethereum
	token := "0xToken"
	now := time.Now()
	sentAt := now.Add(-time.Minute)
	lockedUntil := now.Add(time.Minute)
	session := models.PaymentSession{
		ID:                 uuid.New(),
		SessionToken:       "admin-test-fail-" + uuid.NewString(),
		MerchantID:         merchantID,
		DomainID:           domainID,
		WalletID:           walletID,
		OrderID:            "order-" + uuid.NewString(),
		LinkType:           models.PaymentLinkTypeFixed,
		Amount:             "10.00",
		Currency:           "USD",
		SelectedChainID:    &chainID,
		SelectedToken:      &token,
		SelectedSymbol:     "USDC",
		SelectedDecimals:   6,
		ExpectedAmountRaw:  "10000000",
		DepositAddress:     "0xdeposit",
		Status:             models.PaymentStatusAwaitingPayment,
		WebhookEvent:       constants.WebhookEventPaymentExpired,
		WebhookSentAt:      &sentAt,
		WebhookAttempts:    4,
		WebhookLastError:   "previous event failure",
		WebhookLockedUntil: &lockedUntil,
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	if err := db.WithContext(ctx).Create(&session).Error; err != nil {
		t.Fatalf("seed payment session: %v", err)
	}

	marked, enqueue, err := repo.MarkFailedForTest(ctx, session.ID, "admin panel test fail")
	if err != nil {
		t.Fatal(err)
	}
	if marked == nil || marked.Status != models.PaymentStatusFailed || marked.PaymentOutcome != models.PaymentOutcomeAdminTestFailed {
		t.Fatalf("marked session = %#v", marked)
	}
	if !enqueue {
		t.Fatal("first admin test fail should enqueue payment_failed webhook")
	}
	if marked.PaymentOutcomeReason != "admin panel test fail" || marked.WebhookEvent != constants.WebhookEventPaymentFailed {
		t.Fatalf("marked outcome fields = %#v", marked)
	}
	if marked.WebhookSentAt != nil || marked.WebhookAttempts != 0 || marked.WebhookLastError != "" || marked.WebhookLockedUntil != nil {
		t.Fatalf("new payment_failed event retained previous delivery state: %#v", marked)
	}
	if marked.Domain.ID != domainID {
		t.Fatalf("marked domain not preloaded: %#v", marked.Domain)
	}

	var persisted models.PaymentSession
	if err := db.WithContext(ctx).First(&persisted, eq("id", session.ID)).Error; err != nil {
		t.Fatal(err)
	}
	if persisted.Status != models.PaymentStatusFailed || persisted.PaymentOutcome != models.PaymentOutcomeAdminTestFailed || persisted.WebhookEvent != constants.WebhookEventPaymentFailed {
		t.Fatalf("persisted session = %#v", persisted)
	}

	repeated, enqueue, err := repo.MarkFailedForTest(ctx, session.ID, "admin panel test fail")
	if err != nil {
		t.Fatal(err)
	}
	if repeated == nil || repeated.Status != models.PaymentStatusFailed || enqueue {
		t.Fatalf("repeated fail result = session:%#v enqueue:%v", repeated, enqueue)
	}
}

func TestExpiredSessionsReportOnlyCommittedMerchantChanges(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(&models.Merchant{}, &models.Domain{}, &models.Wallet{}, &models.PaymentSession{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	repo := NewPaymentRepo(db)
	merchant, domain, wallet := seedPaymentMatchScope(t, ctx, db, "expiry")
	past := time.Now().Add(-time.Hour)
	for _, kind := range []string{models.PaymentLinkTypeFixed, models.PaymentLinkTypeFixed, models.PaymentLinkTypeDonation} {
		if err := repo.Create(ctx, &models.PaymentSession{
			MerchantID: merchant, DomainID: domain, WalletID: wallet, OrderID: uuid.NewString(),
			LinkType: kind, Amount: "1", Currency: "USD", ExpiresAt: &past,
		}); err != nil {
			t.Fatal(err)
		}
	}

	rollback := true
	if err := db.Callback().Update().After("gorm:update").Register("test:rollback_expiry", func(tx *gorm.DB) {
		if rollback {
			tx.AddError(gorm.ErrInvalidData)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if n, changed, err := repo.MarkExpiredSessionsWithMerchants(ctx); err == nil || n != 0 || len(changed) != 0 {
		t.Fatalf("rolled back expiry reported %d, %v, %v", n, changed, err)
	}
	rollback = false
	n, changed, err := repo.MarkExpiredSessionsWithMerchants(ctx)
	if _, ok := changed[merchant]; err != nil || n != 2 || len(changed) != 1 || !ok {
		t.Fatalf("expected one merchant for two expirations, got %d, %v, %v", n, changed, err)
	}
	if n, changed, err := repo.MarkExpiredSessionsWithMerchants(ctx); err != nil || n != 0 || len(changed) != 0 {
		t.Fatalf("repeated expiry reported %d, %v, %v", n, changed, err)
	}
}

func TestMarkPaidByTransactionRequiresConfirmedFinalizedTransaction(t *testing.T) {
	walletID := uuid.New()
	finalizedAt := time.Now()
	repo := &PaymentRepo{}

	cases := []models.Transaction{
		{
			WalletID: &walletID,
			Amount:   "100",
			Status:   models.TransactionStatusPendingConfirmation,
		},
		{
			WalletID: &walletID,
			Amount:   "100",
			Status:   models.TransactionStatusConfirmed,
		},
		{
			WalletID:              &walletID,
			Amount:                "100",
			Status:                models.TransactionStatusPendingConfirmation,
			FinalizedAt:           &finalizedAt,
			UniqueHash:            "pending-finality",
			Hash:                  "0xhash",
			ConfirmationsRequired: 12,
		},
	}

	for _, txModel := range cases {
		result, err := repo.MatchFinalizedTransaction(context.Background(), txModel)
		if err != nil {
			t.Fatalf("pre-finality match returned error: %v", err)
		}
		if result != nil {
			t.Fatalf("pre-finality match changed state: result=%#v", result)
		}
	}
}

func TestPaymentMatchDecisionClassifiesExplicitOutcomes(t *testing.T) {
	now := time.Date(2026, 6, 27, 12, 0, 0, 0, time.UTC)
	future := now.Add(10 * time.Minute)
	past := now.Add(-time.Minute)
	token := "0xToken"
	session := models.PaymentSession{
		Status:            models.PaymentStatusAwaitingPayment,
		SelectedChainID:   ptr(constants.Ethereum),
		SelectedSymbol:    "USDC",
		SelectedToken:     &token,
		ExpectedAmountRaw: "1000",
		ExpiresAt:         &future,
	}

	tests := []struct {
		name       string
		session    models.PaymentSession
		tx         models.Transaction
		status     string
		outcome    string
		event      string
		shortfall  string
		excess     string
		ledger     bool
		shouldFind bool
	}{
		{
			name:       "exact match succeeds",
			tx:         paymentMatchTestTx(constants.Ethereum, "USDC", &token, "1000"),
			status:     models.PaymentStatusPaid,
			outcome:    models.PaymentOutcomeExact,
			event:      constants.WebhookEventPaymentSucceeded,
			ledger:     true,
			shouldFind: true,
		},
		{
			name: "donation accepts any positive amount",
			session: func() models.PaymentSession {
				s := session
				s.LinkType = models.PaymentLinkTypeDonation
				s.ExpectedAmountRaw = ""
				return s
			}(),
			tx:         paymentMatchTestTx(constants.Ethereum, "USDC", &token, "42"),
			status:     models.PaymentStatusPaid,
			outcome:    models.PaymentOutcomeDonation,
			event:      constants.WebhookEventPaymentSucceeded,
			ledger:     true,
			shouldFind: true,
		},
		{
			name: "donation ignores checkout expiry",
			session: func() models.PaymentSession {
				s := session
				s.LinkType = models.PaymentLinkTypeDonation
				s.ExpectedAmountRaw = ""
				s.ExpiresAt = &past
				return s
			}(),
			tx:         paymentMatchTestTx(constants.Ethereum, "USDC", &token, "42"),
			status:     models.PaymentStatusPaid,
			outcome:    models.PaymentOutcomeDonation,
			event:      constants.WebhookEventPaymentSucceeded,
			ledger:     true,
			shouldFind: true,
		},
		{
			name: "expired donation status still accepts payment",
			session: func() models.PaymentSession {
				s := session
				s.Status = models.PaymentStatusExpired
				s.LinkType = models.PaymentLinkTypeDonation
				s.ExpectedAmountRaw = ""
				s.ExpiresAt = &past
				return s
			}(),
			tx:         paymentMatchTestTx(constants.Ethereum, "USDC", &token, "42"),
			status:     models.PaymentStatusPaid,
			outcome:    models.PaymentOutcomeDonation,
			event:      constants.WebhookEventPaymentSucceeded,
			ledger:     true,
			shouldFind: true,
		},
		{
			name:       "minor underpayment is explicit underpaid",
			tx:         paymentMatchTestTx(constants.Ethereum, "USDC", &token, "997"),
			status:     models.PaymentStatusUnderpaid,
			outcome:    models.PaymentOutcomeUnderpaid,
			event:      constants.WebhookEventPaymentUnderpaid,
			shortfall:  "3",
			ledger:     true,
			shouldFind: true,
		},
		{
			name:       "large underpayment is unsupported partial paid",
			tx:         paymentMatchTestTx(constants.Ethereum, "USDC", &token, "500"),
			status:     models.PaymentStatusPartialPaid,
			outcome:    models.PaymentOutcomePartialUnsupported,
			event:      constants.WebhookEventPaymentPartialPaid,
			shortfall:  "500",
			ledger:     true,
			shouldFind: true,
		},
		{
			name:       "overpayment is explicit overpaid",
			tx:         paymentMatchTestTx(constants.Ethereum, "USDC", &token, "1201"),
			status:     models.PaymentStatusOverpaid,
			outcome:    models.PaymentOutcomeOverpaid,
			event:      constants.WebhookEventPaymentOverpaid,
			excess:     "201",
			ledger:     true,
			shouldFind: true,
		},
		{
			name: "expired session cannot become paid",
			session: func() models.PaymentSession {
				s := session
				s.ExpiresAt = &past
				return s
			}(),
			tx:         paymentMatchTestTx(constants.Ethereum, "USDC", &token, "1000"),
			status:     models.PaymentStatusExpired,
			outcome:    models.PaymentOutcomeExpiredAfterDeposit,
			event:      constants.WebhookEventPaymentExpired,
			ledger:     true,
			shouldFind: true,
		},
		{
			name:       "wrong chain is explicit failure",
			tx:         paymentMatchTestTx(constants.Base, "USDC", &token, "1000"),
			status:     models.PaymentStatusFailed,
			outcome:    models.PaymentOutcomeWrongChain,
			event:      constants.WebhookEventPaymentFailed,
			ledger:     true,
			shouldFind: true,
		},
		{
			name:       "wrong asset is explicit failure",
			tx:         paymentMatchTestTx(constants.Ethereum, "ETH", nil, "1000"),
			status:     models.PaymentStatusFailed,
			outcome:    models.PaymentOutcomeWrongAsset,
			event:      constants.WebhookEventPaymentFailed,
			ledger:     true,
			shouldFind: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testSession := tt.session
			if testSession.Status == "" {
				testSession = session
			}
			decision, ok := paymentMatchDecisionForSession(testSession, tt.tx, now)
			if ok != tt.shouldFind {
				t.Fatalf("matched = %v, want %v", ok, tt.shouldFind)
			}
			if !ok {
				return
			}
			if decision.Status != tt.status || decision.Outcome != tt.outcome || decision.WebhookEvent != tt.event {
				t.Fatalf("decision = %#v, want status=%q outcome=%q event=%q", decision, tt.status, tt.outcome, tt.event)
			}
			if decision.ShortfallAmountRaw != tt.shortfall || decision.ExcessAmountRaw != tt.excess || decision.LedgerEligible != tt.ledger {
				t.Fatalf("amount/ledger decision = %#v", decision)
			}
		})
	}
}

func TestPaymentMatchSelectionPrefersExactCandidateBeforeFailure(t *testing.T) {
	now := time.Date(2026, 6, 27, 12, 0, 0, 0, time.UTC)
	future := now.Add(10 * time.Minute)
	token := "0xToken"
	wrongChain := models.PaymentSession{
		ID:                uuid.New(),
		Status:            models.PaymentStatusAwaitingPayment,
		SelectedChainID:   ptr(constants.Ethereum),
		SelectedSymbol:    "USDC",
		SelectedToken:     &token,
		ExpectedAmountRaw: "1000",
		ExpiresAt:         &future,
	}
	exact := wrongChain
	exact.ID = uuid.New()
	exact.SelectedChainID = ptr(constants.Base)
	txModel := paymentMatchTestTx(constants.Base, "USDC", &token, "1000")

	sessionID, decision, ok := selectPaymentMatchCandidate([]models.PaymentSession{wrongChain, exact}, txModel, now)
	if !ok {
		t.Fatal("expected exact candidate to be selected")
	}
	if sessionID != exact.ID || decision.Status != models.PaymentStatusPaid || decision.Outcome != models.PaymentOutcomeExact {
		t.Fatalf("selected session=%s decision=%#v, want exact paid session %s", sessionID, decision, exact.ID)
	}
}

func TestPaymentMatchSelectionPrefersExactCandidateBeforeSameAssetMismatch(t *testing.T) {
	now := time.Date(2026, 6, 27, 12, 0, 0, 0, time.UTC)
	future := now.Add(10 * time.Minute)
	token := "0xToken"
	olderPartial := models.PaymentSession{
		ID:                uuid.New(),
		Status:            models.PaymentStatusAwaitingPayment,
		SelectedChainID:   ptr(constants.Ethereum),
		SelectedSymbol:    "USDC",
		SelectedToken:     &token,
		ExpectedAmountRaw: "1000",
		ExpiresAt:         &future,
	}
	exact := olderPartial
	exact.ID = uuid.New()
	exact.ExpectedAmountRaw = "500"
	txModel := paymentMatchTestTx(constants.Ethereum, "USDC", &token, "500")

	sessionID, decision, ok := selectPaymentMatchCandidate([]models.PaymentSession{olderPartial, exact}, txModel, now)
	if !ok {
		t.Fatal("expected exact candidate to be selected")
	}
	if sessionID != exact.ID || decision.Status != models.PaymentStatusPaid || decision.Outcome != models.PaymentOutcomeExact {
		t.Fatalf("selected session=%s decision=%#v, want exact paid session %s", sessionID, decision, exact.ID)
	}
}

func TestPaymentMatchSelectionRecordsFailureWhenNoExactCandidateExists(t *testing.T) {
	now := time.Date(2026, 6, 27, 12, 0, 0, 0, time.UTC)
	future := now.Add(10 * time.Minute)
	token := "0xToken"
	wrongChain := models.PaymentSession{
		ID:                uuid.New(),
		Status:            models.PaymentStatusAwaitingPayment,
		SelectedChainID:   ptr(constants.Ethereum),
		SelectedSymbol:    "USDC",
		SelectedToken:     &token,
		ExpectedAmountRaw: "1000",
		ExpiresAt:         &future,
	}
	txModel := paymentMatchTestTx(constants.Base, "USDC", &token, "1000")

	sessionID, decision, ok := selectPaymentMatchCandidate([]models.PaymentSession{wrongChain}, txModel, now)
	if !ok {
		t.Fatal("expected wrong-chain candidate to be selected when no exact candidate exists")
	}
	if sessionID != wrongChain.ID || decision.Status != models.PaymentStatusFailed || decision.Outcome != models.PaymentOutcomeWrongChain {
		t.Fatalf("selected session=%s decision=%#v, want wrong-chain failed session %s", sessionID, decision, wrongChain.ID)
	}
}

func TestPaymentAssetIdentityRequiresDecimals(t *testing.T) {
	token := "0xToken"
	session := models.PaymentSession{
		SelectedSymbol:   "USDC",
		SelectedToken:    &token,
		SelectedDecimals: 6,
	}
	txModel := paymentMatchTestTx(constants.Ethereum, "USDC", &token, "1000")
	txModel.Decimals = 18
	if paymentSessionAssetMatchesTransaction(session, txModel) {
		t.Fatal("asset match must reject mismatched decimals")
	}
	txModel.Decimals = 6
	if !paymentSessionAssetMatchesTransaction(session, txModel) {
		t.Fatal("asset match should accept matching symbol/token/decimals")
	}
}

func TestPaymentAggregateAddressIdentityRequiresDepositAddress(t *testing.T) {
	session := models.PaymentSession{
		DepositAddress: "0xABCDEF",
	}
	txModel := paymentMatchTestTx(constants.Ethereum, "ETH", nil, "1000")
	txModel.ToAddress = "0xabcdef"
	if !paymentSessionDepositAddressMatchesTransaction(session, txModel, nil) {
		t.Fatal("address match should normalize EVM destination")
	}
	deposit := &models.Deposit{
		ChainID:         constants.Ethereum,
		ObservedAddress: "0x123456",
	}
	if paymentSessionDepositAddressMatchesTransaction(session, txModel, deposit) {
		t.Fatal("address match must reject a different observed deposit address")
	}
}

func TestPaymentMatchDecisionPriorityOrdersExactBeforeMismatchAndFailures(t *testing.T) {
	priorities := []paymentMatchDecision{
		{Status: models.PaymentStatusPaid, Outcome: models.PaymentOutcomeExact},
		{Status: models.PaymentStatusPaid, Outcome: models.PaymentOutcomeDonation},
		{Status: models.PaymentStatusUnderpaid, Outcome: models.PaymentOutcomeUnderpaid},
		{Status: models.PaymentStatusPartialPaid, Outcome: models.PaymentOutcomePartialUnsupported},
		{Status: models.PaymentStatusOverpaid, Outcome: models.PaymentOutcomeOverpaid},
		{Status: models.PaymentStatusExpired, Outcome: models.PaymentOutcomeExpiredAfterDeposit},
		{Status: models.PaymentStatusFailed, Outcome: models.PaymentOutcomeWrongChain},
	}
	for i := 1; i < len(priorities); i++ {
		if paymentMatchDecisionPriority(priorities[i-1]) > paymentMatchDecisionPriority(priorities[i]) {
			t.Fatalf("priority[%d]=%d should be <= priority[%d]=%d", i-1, paymentMatchDecisionPriority(priorities[i-1]), i, paymentMatchDecisionPriority(priorities[i]))
		}
	}
}

func TestPaymentMatchSourceKeepsIdempotencyGuardrails(t *testing.T) {
	source := readPaymentRepoSource(t)
	for _, token := range []string{
		"func (r *PaymentRepo) MatchFinalizedTransaction",
		`lockTransactionKey(ctx, tx,`,
		`"payment-tx:"+txModel.UniqueHash`,
		`Where(eq("tx_unique_hash", txModel.UniqueHash))`,
		"if used > 0",
		"if matchedSession.TxUniqueHash != nil",
		"LedgerEligible",
	} {
		if !contains(source, token) {
			t.Fatalf("payment matching source missing %q", token)
		}
	}
}

func TestPaymentRepoMarkReorgedUpdatesAllMatchedOutcomeStatuses(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(&models.Merchant{}, &models.Domain{}, &models.Wallet{}, &models.PaymentSession{}, &models.PaymentDepositAllocation{}, &models.MoneyEventOutbox{}, &models.ReconciliationJob{}); err != nil {
		t.Fatalf("automigrate payment reorg models: %v", err)
	}
	ctx := context.Background()
	merchantID := uuid.New()
	domainID := uuid.New()
	walletID := uuid.New()
	now := time.Now()
	merchant := models.Merchant{
		ID:        merchantID,
		Name:      "Payment Reorg Test",
		Email:     "payment-reorg-" + uuid.NewString() + "@example.test",
		CreatedAt: now,
		UpdatedAt: now,
	}
	domain := models.Domain{
		ID:          domainID,
		MerchantID:  merchantID,
		DomainURL:   "payment-reorg.example.test",
		APIKey:      "pk_" + uuid.NewString(),
		APISecret:   "secret",
		HDAccountID: 7002,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	wallet := models.Wallet{
		ID:              walletID,
		HDAccountID:     7002,
		HDAddressId:     1,
		MerchantID:      merchantID,
		DomainID:        domainID,
		ProductID:       "checkout:test",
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

	statuses := []string{
		models.PaymentStatusPaid,
		models.PaymentStatusUnderpaid,
		models.PaymentStatusOverpaid,
		models.PaymentStatusPartialPaid,
		models.PaymentStatusExpired,
		models.PaymentStatusFailed,
	}
	for _, status := range statuses {
		t.Run(status, func(t *testing.T) {
			txUniqueHash := "reorg-payment-" + status + "-" + uuid.NewString()
			txHash := "0x" + strings.ReplaceAll(uuid.NewString(), "-", "")
			webhookSentAt := now.Add(-time.Minute)
			paidAt := now.Add(-2 * time.Minute)
			session := models.PaymentSession{
				ID:                 uuid.New(),
				SessionToken:       "reorg-" + uuid.NewString(),
				MerchantID:         merchantID,
				DomainID:           domainID,
				WalletID:           walletID,
				OrderID:            "order-" + uuid.NewString(),
				Amount:             "10.00",
				Currency:           "USD",
				Status:             status,
				TxUniqueHash:       &txUniqueHash,
				TxHash:             &txHash,
				PaidAt:             &paidAt,
				ConfirmedAt:        &paidAt,
				WebhookEvent:       constants.WebhookEventPaymentUnderpaid,
				WebhookSentAt:      &webhookSentAt,
				WebhookAttempts:    3,
				WebhookLastError:   "previous failure",
				PaymentOutcome:     models.PaymentOutcomeUnderpaid,
				MatchedAmountRaw:   "997",
				ShortfallAmountRaw: "3",
				CreatedAt:          now,
				UpdatedAt:          now,
			}
			if err := db.WithContext(ctx).Create(&session).Error; err != nil {
				t.Fatalf("seed session: %v", err)
			}
			if err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
				return NewPaymentRepo(tx).MarkReorgedByTransactionWithDB(ctx, tx, txUniqueHash)
			}); err != nil {
				t.Fatalf("mark reorged: %v", err)
			}
			var updated models.PaymentSession
			if err := db.WithContext(ctx).First(&updated, eq("id", session.ID)).Error; err != nil {
				t.Fatalf("load updated session: %v", err)
			}
			if updated.Status != models.PaymentStatusFailed || updated.WebhookEvent != constants.WebhookEventPaymentFailed {
				t.Fatalf("reorged session status/event = %q/%q", updated.Status, updated.WebhookEvent)
			}
			if updated.WebhookSentAt != nil || updated.WebhookAttempts != 0 || updated.WebhookLastError != "" {
				t.Fatalf("reorged session webhook retry fields not reset: %#v", updated)
			}
			if updated.PaidAt != nil {
				t.Fatalf("reorged session paid_at = %#v, want nil", updated.PaidAt)
			}
			if updated.ConfirmedAt != nil {
				t.Fatalf("reorged session confirmed_at = %#v, want nil", updated.ConfirmedAt)
			}
			if updated.PaymentOutcomeReason != "matched transaction was reorged" {
				t.Fatalf("reorg reason = %q", updated.PaymentOutcomeReason)
			}
			if updated.PaymentOutcome != models.PaymentOutcomeUnderpaid {
				t.Fatalf("explicit payment outcome changed to %q", updated.PaymentOutcome)
			}
		})
	}
}

func TestPaymentRepoMarkReorgedBackfillsLegacyPaidOutcome(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(&models.Merchant{}, &models.Domain{}, &models.Wallet{}, &models.PaymentSession{}, &models.PaymentDepositAllocation{}, &models.ReconciliationJob{}); err != nil {
		t.Fatalf("automigrate payment reorg models: %v", err)
	}
	ctx := context.Background()
	merchantID := uuid.New()
	domainID := uuid.New()
	walletID := uuid.New()
	txUniqueHash := "legacy-paid-reorg-" + uuid.NewString()
	txHash := "0x" + strings.ReplaceAll(uuid.NewString(), "-", "")
	now := time.Now()

	if err := db.WithContext(ctx).Create(&models.Merchant{
		ID:        merchantID,
		Name:      "Legacy Paid Reorg",
		Email:     "legacy-paid-reorg-" + uuid.NewString() + "@example.test",
		CreatedAt: now,
		UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("seed merchant: %v", err)
	}
	if err := db.WithContext(ctx).Create(&models.Domain{
		ID:          domainID,
		MerchantID:  merchantID,
		DomainURL:   "legacy-paid-reorg.example.test",
		APIKey:      "pk_" + uuid.NewString(),
		APISecret:   "secret",
		HDAccountID: 7004,
		CreatedAt:   now,
		UpdatedAt:   now,
	}).Error; err != nil {
		t.Fatalf("seed domain: %v", err)
	}
	if err := db.WithContext(ctx).Create(&models.Wallet{
		ID:              walletID,
		HDAccountID:     7004,
		HDAddressId:     1,
		MerchantID:      merchantID,
		DomainID:        domainID,
		ProductID:       "checkout:legacy-paid",
		UserID:          "user-" + uuid.NewString(),
		EthereumAddress: "0x" + strings.ReplaceAll(uuid.NewString(), "-", ""),
		CreatedAt:       now,
		UpdatedAt:       now,
	}).Error; err != nil {
		t.Fatalf("seed wallet: %v", err)
	}

	session := models.PaymentSession{
		ID:           uuid.New(),
		SessionToken: "legacy-paid-reorg-" + uuid.NewString(),
		MerchantID:   merchantID,
		DomainID:     domainID,
		WalletID:     walletID,
		OrderID:      "order-" + uuid.NewString(),
		Amount:       "10.00",
		Currency:     "USD",
		Status:       models.PaymentStatusPaid,
		TxUniqueHash: &txUniqueHash,
		TxHash:       &txHash,
		WebhookEvent: constants.WebhookEventPaymentSucceeded,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := db.WithContext(ctx).Create(&session).Error; err != nil {
		t.Fatalf("seed legacy paid session: %v", err)
	}
	if err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return NewPaymentRepo(tx).MarkReorgedByTransactionWithDB(ctx, tx, txUniqueHash)
	}); err != nil {
		t.Fatalf("mark reorged: %v", err)
	}

	var updated models.PaymentSession
	if err := db.WithContext(ctx).First(&updated, eq("id", session.ID)).Error; err != nil {
		t.Fatalf("load updated session: %v", err)
	}
	if updated.PaymentOutcome != models.PaymentOutcomeExact || updated.PaymentOutcomeReason != models.PaymentOutcomeReasonReorged {
		t.Fatalf("legacy paid correction outcome = %q/%q", updated.PaymentOutcome, updated.PaymentOutcomeReason)
	}
}

func TestPaymentRepoMarkReorgedCorrectsAggregateAllocationWithoutSessionTxHash(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(&models.Merchant{}, &models.Domain{}, &models.Wallet{}, &models.PaymentSession{}, &models.PaymentDepositAllocation{}, &models.ReconciliationJob{}); err != nil {
		t.Fatalf("automigrate aggregate reorg models: %v", err)
	}
	ctx := context.Background()
	merchantID, domainID, walletID := seedPaymentMatchScope(t, ctx, db, "aggregate-reorg")
	now := time.Now()
	session := models.PaymentSession{
		ID:                 uuid.New(),
		SessionToken:       "aggregate-reorg-" + uuid.NewString(),
		MerchantID:         merchantID,
		DomainID:           domainID,
		WalletID:           walletID,
		OrderID:            "order-" + uuid.NewString(),
		Amount:             "10.00",
		Currency:           "USD",
		Status:             models.PaymentStatusPartialPaid,
		PaymentOutcome:     models.PaymentOutcomePartialAggregating,
		MatchedAmountRaw:   "400",
		ShortfallAmountRaw: "600",
		ExpectedAmountRaw:  "1000",
		SettlementPolicy:   models.PaymentSettlementPolicyAggregate,
		WebhookEvent:       constants.WebhookEventPaymentPartialPaid,
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	txUniqueHash := "aggregate-reorg-tx-" + uuid.NewString()
	allocation := models.PaymentDepositAllocation{
		ID:                    uuid.New(),
		PaymentSessionID:      session.ID,
		TransactionUniqueHash: txUniqueHash,
		TxHash:                "0xaggregatereorg",
		ChainID:               constants.Ethereum,
		Symbol:                "ETH",
		Decimals:              18,
		AmountRaw:             "400",
		Status:                models.PaymentDepositAllocationStatusApplied,
		Outcome:               models.PaymentOutcomePartialAggregating,
		CreatedAt:             now,
		UpdatedAt:             now,
	}
	if err := db.WithContext(ctx).Create(&session).Error; err != nil {
		t.Fatalf("seed aggregate session: %v", err)
	}
	if err := db.WithContext(ctx).Create(&allocation).Error; err != nil {
		t.Fatalf("seed allocation: %v", err)
	}

	if err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return NewPaymentRepo(tx).MarkReorgedByTransactionWithDB(ctx, tx, txUniqueHash)
	}); err != nil {
		t.Fatalf("mark aggregate reorged: %v", err)
	}
	var updated models.PaymentSession
	if err := db.WithContext(ctx).First(&updated, eq("id", session.ID)).Error; err != nil {
		t.Fatalf("load updated session: %v", err)
	}
	if updated.Status != models.PaymentStatusAwaitingPayment || updated.PaymentOutcome != "" || updated.PaymentOutcomeReason != models.PaymentOutcomeReasonReorged || updated.MatchedAmountRaw != "0" || updated.ShortfallAmountRaw != "1000" || updated.WebhookEvent != constants.WebhookEventPaymentFailed {
		t.Fatalf("aggregate reorg session = %#v", updated)
	}
	var updatedAllocation models.PaymentDepositAllocation
	if err := db.WithContext(ctx).First(&updatedAllocation, eq("id", allocation.ID)).Error; err != nil {
		t.Fatalf("load updated allocation: %v", err)
	}
	if updatedAllocation.Status != models.PaymentDepositAllocationStatusReorged || updatedAllocation.ReorgedAt == nil {
		t.Fatalf("aggregate reorg allocation = %#v", updatedAllocation)
	}
	requireRecordCount(t, db, &models.ReconciliationJob{}, eq("resource_id", txUniqueHash), 1)
}

func TestPaymentRepoMarkReorgedDoesNotReopenAlreadyCorrectedWebhook(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(&models.Merchant{}, &models.Domain{}, &models.Wallet{}, &models.PaymentSession{}, &models.PaymentDepositAllocation{}, &models.ReconciliationJob{}); err != nil {
		t.Fatalf("automigrate payment reorg models: %v", err)
	}
	ctx := context.Background()
	merchantID := uuid.New()
	domainID := uuid.New()
	walletID := uuid.New()
	now := time.Now()
	txUniqueHash := "already-corrected-" + uuid.NewString()
	txHash := "0x" + strings.ReplaceAll(uuid.NewString(), "-", "")
	sentAt := now.Add(-time.Minute)
	session := models.PaymentSession{
		ID:                   uuid.New(),
		SessionToken:         "reorg-idempotent-" + uuid.NewString(),
		MerchantID:           merchantID,
		DomainID:             domainID,
		WalletID:             walletID,
		OrderID:              "order-" + uuid.NewString(),
		Amount:               "10.00",
		Currency:             "USD",
		Status:               models.PaymentStatusFailed,
		PaymentOutcomeReason: paymentReorgOutcomeReason,
		TxUniqueHash:         &txUniqueHash,
		TxHash:               &txHash,
		WebhookEvent:         constants.WebhookEventPaymentFailed,
		WebhookSentAt:        &sentAt,
		WebhookAttempts:      1,
		CreatedAt:            now,
		UpdatedAt:            now,
	}
	if err := db.WithContext(ctx).Create(&models.Merchant{
		ID:        merchantID,
		Name:      "Payment Reorg Idempotency",
		Email:     "payment-reorg-idempotent-" + uuid.NewString() + "@example.test",
		CreatedAt: now,
		UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("seed merchant: %v", err)
	}
	if err := db.WithContext(ctx).Create(&models.Domain{
		ID:          domainID,
		MerchantID:  merchantID,
		DomainURL:   "payment-reorg-idempotent.example.test",
		APIKey:      "pk_" + uuid.NewString(),
		APISecret:   "secret",
		HDAccountID: 7003,
		CreatedAt:   now,
		UpdatedAt:   now,
	}).Error; err != nil {
		t.Fatalf("seed domain: %v", err)
	}
	if err := db.WithContext(ctx).Create(&models.Wallet{
		ID:              walletID,
		HDAccountID:     7003,
		HDAddressId:     1,
		MerchantID:      merchantID,
		DomainID:        domainID,
		ProductID:       "checkout:test",
		UserID:          "user-" + uuid.NewString(),
		EthereumAddress: "0x" + strings.ReplaceAll(uuid.NewString(), "-", ""),
		CreatedAt:       now,
		UpdatedAt:       now,
	}).Error; err != nil {
		t.Fatalf("seed wallet: %v", err)
	}
	if err := db.WithContext(ctx).Create(&session).Error; err != nil {
		t.Fatalf("seed session: %v", err)
	}
	if err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return NewPaymentRepo(tx).MarkReorgedByTransactionWithDB(ctx, tx, txUniqueHash)
	}); err != nil {
		t.Fatalf("mark reorged again: %v", err)
	}
	var updated models.PaymentSession
	if err := db.WithContext(ctx).First(&updated, eq("id", session.ID)).Error; err != nil {
		t.Fatalf("load updated session: %v", err)
	}
	if updated.WebhookSentAt == nil || !updated.WebhookSentAt.Equal(sentAt) || updated.WebhookAttempts != 1 {
		t.Fatalf("already corrected webhook state changed: %#v", updated)
	}
}

func TestPaymentRepoMatchFinalizedTransactionPersistsOutcomeAndIsIdempotent(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(&models.Merchant{}, &models.Domain{}, &models.Wallet{}, &models.PaymentSession{}, &models.PaymentDepositAllocation{}, &models.MoneyEventOutbox{}, &models.ReconciliationJob{}); err != nil {
		t.Fatalf("automigrate payment match models: %v", err)
	}
	ctx := context.Background()
	repo := NewPaymentRepo(db)
	merchantID := uuid.New()
	domainID := uuid.New()
	walletID := uuid.New()
	token := "0xToken"
	chainID := constants.Ethereum
	future := time.Now().Add(10 * time.Minute)
	now := time.Now()
	merchant := models.Merchant{
		ID:        merchantID,
		Name:      "Payment Match Test",
		Email:     "payment-match-" + uuid.NewString() + "@example.test",
		CreatedAt: now,
		UpdatedAt: now,
	}
	domain := models.Domain{
		ID:          domainID,
		MerchantID:  merchantID,
		DomainURL:   "payment-match.example.test",
		APIKey:      "pk_" + uuid.NewString(),
		APISecret:   "secret",
		HDAccountID: 7001,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	wallet := models.Wallet{
		ID:              walletID,
		HDAccountID:     7001,
		HDAddressId:     1,
		MerchantID:      merchantID,
		DomainID:        domainID,
		ProductID:       "checkout:test",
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
	session := models.PaymentSession{
		ID:                uuid.New(),
		SessionToken:      "match-" + uuid.NewString(),
		MerchantID:        merchantID,
		DomainID:          domainID,
		WalletID:          walletID,
		OrderID:           "order-" + uuid.NewString(),
		Amount:            "10.00",
		Currency:          "USD",
		SelectedChainID:   &chainID,
		SelectedToken:     &token,
		SelectedSymbol:    "USDC",
		SelectedDecimals:  6,
		ExpectedAmountRaw: "1000",
		DepositAddress:    "0xdeposit",
		Status:            models.PaymentStatusAwaitingPayment,
		ExpiresAt:         &future,
		CreatedAt:         time.Now(),
		UpdatedAt:         time.Now(),
	}
	if err := db.WithContext(ctx).Create(&session).Error; err != nil {
		t.Fatalf("seed payment session: %v", err)
	}
	walletIDCopy := walletID
	merchantIDCopy := merchantID
	domainIDCopy := domainID
	txModel := paymentMatchTestTx(constants.Ethereum, "USDC", &token, "997")
	txModel.WalletID = &walletIDCopy
	txModel.MerchantID = &merchantIDCopy
	txModel.DomainID = &domainIDCopy
	txModel.UniqueHash = "match-tx-" + uuid.NewString()
	txModel.Hash = "0xmatch"
	txModel.ToAddress = session.DepositAddress
	txModel.Decimals = session.SelectedDecimals

	result, err := repo.MatchFinalizedTransaction(ctx, txModel)
	if err != nil {
		t.Fatal(err)
	}
	if result == nil || !result.Changed || result.Session == nil {
		t.Fatalf("match result = %#v, want changed session", result)
	}
	if result.Status != models.PaymentStatusUnderpaid || result.Outcome != models.PaymentOutcomeUnderpaid || result.WebhookEvent != constants.WebhookEventPaymentUnderpaid {
		t.Fatalf("result outcome = %#v", result)
	}
	if result.Session.MatchedAmountRaw != "997" || result.Session.ShortfallAmountRaw != "3" || result.Session.ExcessAmountRaw != "" {
		t.Fatalf("persisted outcome amounts = %#v", result.Session)
	}

	repeated, err := repo.MatchFinalizedTransaction(ctx, txModel)
	if err != nil {
		t.Fatal(err)
	}
	if repeated == nil || repeated.Changed || repeated.Session == nil {
		t.Fatalf("repeated match = %#v, want existing no-op result", repeated)
	}
	if repeated.Session.ID != session.ID || !repeated.LedgerEligible || repeated.Outcome != models.PaymentOutcomeUnderpaid {
		t.Fatalf("repeated match result = %#v", repeated)
	}
}

func TestPaymentRepoAggregatesFinalizedDepositsByPolicy(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(&models.Merchant{}, &models.Domain{}, &models.Wallet{}, &models.PaymentSession{}, &models.PaymentDepositAllocation{}, &models.Deposit{}, &models.MoneyEventOutbox{}, &models.ReconciliationJob{}); err != nil {
		t.Fatalf("automigrate aggregate payment models: %v", err)
	}
	ctx := context.Background()
	repo := NewPaymentRepo(db)
	merchantID, domainID, walletID := seedPaymentMatchScope(t, ctx, db, "aggregate")
	token := "0xToken"
	chainID := constants.Ethereum
	future := time.Now().Add(10 * time.Minute)
	session := models.PaymentSession{
		ID:                uuid.New(),
		SessionToken:      "aggregate-" + uuid.NewString(),
		MerchantID:        merchantID,
		DomainID:          domainID,
		WalletID:          walletID,
		OrderID:           "order-" + uuid.NewString(),
		Amount:            "10.00",
		Currency:          "USD",
		SelectedChainID:   &chainID,
		SelectedToken:     &token,
		SelectedSymbol:    "USDC",
		SelectedDecimals:  6,
		ExpectedAmountRaw: "1000",
		DepositAddress:    "0xdeposit",
		Status:            models.PaymentStatusAwaitingPayment,
		SettlementPolicy:  models.PaymentSettlementPolicyAggregate,
		ExpiresAt:         &future,
		CreatedAt:         time.Now(),
		UpdatedAt:         time.Now(),
	}
	if err := db.WithContext(ctx).Create(&session).Error; err != nil {
		t.Fatalf("seed aggregate session: %v", err)
	}

	tx1 := paymentMatchTestTx(constants.Ethereum, "USDC", &token, "400")
	tx1.WalletID = &walletID
	tx1.MerchantID = &merchantID
	tx1.DomainID = &domainID
	tx1.UniqueHash = "aggregate-tx-1-" + uuid.NewString()
	tx1.Hash = "0xaggregate1"
	tx1.ToAddress = session.DepositAddress
	tx1.Decimals = 6

	first, err := repo.MatchFinalizedDeposit(ctx, tx1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if first == nil || !first.Changed || first.Status != models.PaymentStatusPartialPaid || first.Outcome != models.PaymentOutcomePartialAggregating {
		t.Fatalf("first aggregate result = %#v", first)
	}
	if first.Session.TxUniqueHash != nil || first.Session.MatchedAmountRaw != "400" || first.Session.ShortfallAmountRaw != "600" {
		t.Fatalf("first aggregate session = %#v", first.Session)
	}
	partialSentAt := time.Now().Add(-time.Minute)
	partialLockedUntil := time.Now().Add(time.Minute)
	if err := db.Model(&models.PaymentSession{}).Where(eq("id", session.ID)).Updates(map[string]any{
		"webhook_sent_at":      &partialSentAt,
		"webhook_attempts":     2,
		"webhook_last_error":   "partial delivery retry",
		"webhook_locked_until": &partialLockedUntil,
	}).Error; err != nil {
		t.Fatalf("seed partial webhook state: %v", err)
	}

	tx2 := paymentMatchTestTx(constants.Ethereum, "USDC", &token, "600")
	tx2.WalletID = &walletID
	tx2.MerchantID = &merchantID
	tx2.DomainID = &domainID
	tx2.UniqueHash = "aggregate-tx-2-" + uuid.NewString()
	tx2.Hash = "0xaggregate2"
	tx2.ToAddress = session.DepositAddress
	tx2.Decimals = 6

	second, err := repo.MatchFinalizedDeposit(ctx, tx2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if second == nil || !second.Changed || second.Status != models.PaymentStatusPaid || second.Outcome != models.PaymentOutcomeAggregateComplete {
		t.Fatalf("second aggregate result = %#v", second)
	}
	if second.Session.MatchedAmountRaw != "1000" || second.Session.ShortfallAmountRaw != "" || second.Session.TxUniqueHash == nil || *second.Session.TxUniqueHash != tx2.UniqueHash {
		t.Fatalf("second aggregate session = %#v", second.Session)
	}
	if second.Session.WebhookEvent != constants.WebhookEventPaymentSucceeded || second.Session.WebhookSentAt != nil || second.Session.WebhookAttempts != 0 || second.Session.WebhookLastError != "" || second.Session.WebhookLockedUntil != nil {
		t.Fatalf("succeeded event retained partial-event delivery state: %#v", second.Session)
	}
	requireRecordCount(t, db, &models.PaymentDepositAllocation{}, eq("payment_session_id", session.ID), 2)
}

func TestPaymentRepoQuarantinesWrongMemoWithoutPaymentSuccess(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(&models.Merchant{}, &models.Domain{}, &models.Wallet{}, &models.PaymentSession{}, &models.PaymentDepositAllocation{}, &models.Deposit{}, &models.MoneyEventOutbox{}, &models.ReconciliationJob{}); err != nil {
		t.Fatalf("automigrate memo payment models: %v", err)
	}
	ctx := context.Background()
	repo := NewPaymentRepo(db)
	merchantID, domainID, walletID := seedPaymentMatchScope(t, ctx, db, "memo")
	chainID := constants.Ethereum
	future := time.Now().Add(10 * time.Minute)
	session := models.PaymentSession{
		ID:                     uuid.New(),
		SessionToken:           "memo-" + uuid.NewString(),
		MerchantID:             merchantID,
		DomainID:               domainID,
		WalletID:               walletID,
		OrderID:                "order-" + uuid.NewString(),
		Amount:                 "10.00",
		Currency:               "USD",
		SelectedChainID:        &chainID,
		SelectedSymbol:         "ETH",
		SelectedDecimals:       18,
		ExpectedAmountRaw:      "1000",
		DepositAddress:         "0xdeposit",
		Status:                 models.PaymentStatusAwaitingPayment,
		RequiredMemo:           "ORDER-42",
		RequiredMemoNormalized: "order-42",
		ExpiresAt:              &future,
		CreatedAt:              time.Now(),
		UpdatedAt:              time.Now(),
	}
	if err := db.WithContext(ctx).Create(&session).Error; err != nil {
		t.Fatalf("seed memo session: %v", err)
	}
	txModel := paymentMatchTestTx(constants.Ethereum, "ETH", nil, "1000")
	txModel.WalletID = &walletID
	txModel.MerchantID = &merchantID
	txModel.DomainID = &domainID
	txModel.UniqueHash = "memo-tx-" + uuid.NewString()
	txModel.Hash = "0xmemo"
	txModel.Decimals = session.SelectedDecimals
	deposit := &models.Deposit{
		ID:                    uuid.New(),
		ChainFactEventID:      "1:0xmemo:log:0",
		TransactionUniqueHash: txModel.UniqueHash,
		ObservedAddress:       session.DepositAddress,
		Memo:                  "wrong",
		MemoNormalized:        "wrong",
		MemoStatus:            models.DepositMemoStatusPresent,
	}

	result, err := repo.MatchFinalizedDeposit(ctx, txModel, deposit)
	if err != nil {
		t.Fatal(err)
	}
	if result == nil || !result.Changed || result.Status != models.PaymentStatusFailed || result.Outcome != models.PaymentOutcomeWrongMemo {
		t.Fatalf("wrong memo result = %#v", result)
	}
	if result.Session.PaidAt != nil || result.Session.WebhookEvent != constants.WebhookEventPaymentFailed {
		t.Fatalf("wrong memo session = %#v", result.Session)
	}
	var allocations int64
	if err := db.WithContext(ctx).
		Model(&models.PaymentDepositAllocation{}).
		Where(clause.And(eq("payment_session_id", session.ID), eq("memo_status", models.DepositMemoStatusWrong))).
		Count(&allocations).Error; err != nil {
		t.Fatalf("count wrong memo allocations: %v", err)
	}
	if allocations != 1 {
		t.Fatalf("wrong memo allocations = %d, want 1", allocations)
	}
	requireRecordCount(t, db, &models.MoneyEventOutbox{}, eq("aggregate_id", session.ID.String()), 1)
	requireRecordCount(t, db, &models.ReconciliationJob{}, eq("resource_id", session.ID.String()), 1)
}

func paymentMatchTestTx(chainID constants.ChainID, symbol string, token *string, amount string) models.Transaction {
	finalizedAt := time.Date(2026, 6, 27, 12, 0, 0, 0, time.UTC)
	return models.Transaction{
		ChainID:               chainID,
		Token:                 token,
		Symbol:                symbol,
		Amount:                amount,
		Status:                models.TransactionStatusConfirmed,
		FinalizedAt:           &finalizedAt,
		UniqueHash:            "tx-" + amount + "-" + symbol,
		Hash:                  "0xhash",
		ConfirmationsRequired: 12,
	}
}

func seedPaymentMatchScope(t *testing.T, ctx context.Context, db *gorm.DB, label string) (uuid.UUID, uuid.UUID, uuid.UUID) {
	t.Helper()
	merchantID := uuid.New()
	domainID := uuid.New()
	walletID := uuid.New()
	now := time.Now()
	if err := db.WithContext(ctx).Create(&models.Merchant{
		ID:        merchantID,
		Name:      "Payment Match " + label,
		Email:     "payment-match-" + label + "-" + uuid.NewString() + "@example.test",
		CreatedAt: now,
		UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("seed merchant: %v", err)
	}
	if err := db.WithContext(ctx).Create(&models.Domain{
		ID:          domainID,
		MerchantID:  merchantID,
		DomainURL:   "payment-match-" + label + ".example.test",
		APIKey:      "pk_" + uuid.NewString(),
		APISecret:   "secret",
		HDAccountID: 7100,
		CreatedAt:   now,
		UpdatedAt:   now,
	}).Error; err != nil {
		t.Fatalf("seed domain: %v", err)
	}
	if err := db.WithContext(ctx).Create(&models.Wallet{
		ID:              walletID,
		HDAccountID:     7100,
		HDAddressId:     1,
		MerchantID:      merchantID,
		DomainID:        domainID,
		ProductID:       "checkout:" + label,
		UserID:          "user-" + uuid.NewString(),
		EthereumAddress: "0x" + strings.ReplaceAll(uuid.NewString(), "-", ""),
		CreatedAt:       now,
		UpdatedAt:       now,
	}).Error; err != nil {
		t.Fatalf("seed wallet: %v", err)
	}
	return merchantID, domainID, walletID
}

func ptr[T any](value T) *T {
	return &value
}

func readPaymentRepoSource(t *testing.T) string {
	t.Helper()
	sourceBytes, err := os.ReadFile("payment_repo.go")
	if err != nil {
		t.Fatalf("read payment_repo.go: %v", err)
	}
	return string(sourceBytes)
}

func contains(source, token string) bool {
	return strings.Contains(source, token)
}
