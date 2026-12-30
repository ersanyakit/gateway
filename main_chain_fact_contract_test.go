package main

import (
	"core/constants"
	"core/models"
	"core/repositories"
	"core/services/dbmigrations/testdb"
	"core/services/txrescan"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestDepositFactWorkerOwnsDepositBoundary(t *testing.T) {
	sourceBytes, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	source := string(sourceBytes)
	for _, token := range []string{
		"func startDepositFactWorker(",
		"func processDepositFacts(",
		"depositsvc.New(",
		"service.ProcessBatch(ctx, 200)",
	} {
		if !strings.Contains(source, token) {
			t.Fatalf("deposit boundary worker missing %q", token)
		}
	}
	body := extractMainFunctionBody(t, source, "processDepositFacts")
	for _, forbidden := range []string{
		"PaymentRepo.MarkPaidByTransaction",
		"LedgerRepo.",
		"WebhookDeliveryRepo.",
		"handleDepositWebhook",
		"handlePaymentDeposit",
		"enqueueSweepJob",
	} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("deposit fact worker must not directly mutate settlement through %q", forbidden)
		}
	}
}

func TestLegacyPaymentDepositHandlerUsesExplicitMatchResult(t *testing.T) {
	sourceBytes, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	body := extractMainFunctionBody(t, string(sourceBytes), "handlePaymentDeposit")
	for _, token := range []string{
		"PaymentRepo.MatchFinalizedTransaction",
		"matchResult.LedgerEligible",
		"LedgerRepo.PostDepositAvailable",
		"createPaymentWebhookDelivery",
	} {
		if !strings.Contains(body, token) {
			t.Fatalf("handlePaymentDeposit missing explicit matching token %q", token)
		}
	}
	if strings.Contains(body, "PaymentRepo.MarkPaidByTransaction") {
		t.Fatal("handlePaymentDeposit must not use paid-only matching wrapper")
	}
}

func TestPaymentRealtimeBroadcastTreatsExplicitOutcomeStatusesAsTerminal(t *testing.T) {
	tests := []struct {
		status  string
		outcome string
	}{
		{status: models.PaymentStatusUnderpaid, outcome: models.PaymentOutcomeUnderpaid},
		{status: models.PaymentStatusOverpaid, outcome: models.PaymentOutcomeOverpaid},
		{status: models.PaymentStatusPartialPaid, outcome: models.PaymentOutcomePartialUnsupported},
	}
	for _, tt := range tests {
		t.Run(tt.status+"/"+tt.outcome, func(t *testing.T) {
			session := &models.PaymentSession{
				ID:             uuid.New(),
				SessionToken:   "token-" + tt.status,
				Status:         tt.status,
				PaymentOutcome: tt.outcome,
			}
			event := paymentRealtimeBroadcastEvent(session)
			if event.Status != tt.status || !event.Terminal || event.Payable || event.Paid {
				t.Fatalf("event for %s = %#v, want terminal non-payable non-paid", tt.status, event)
			}
			if event.ResultPath != "/checkout/"+session.SessionToken+"/pay" {
				t.Fatalf("event result path = %q", event.ResultPath)
			}
		})
	}
}

func TestPaymentRealtimeBroadcastKeepsAggregatePartialPayable(t *testing.T) {
	session := &models.PaymentSession{
		ID:             uuid.New(),
		SessionToken:   "token-partial-aggregate",
		Status:         models.PaymentStatusPartialPaid,
		PaymentOutcome: models.PaymentOutcomePartialAggregating,
	}
	event := paymentRealtimeBroadcastEvent(session)
	if event.Status != models.PaymentStatusPartialPaid || event.Terminal || !event.Payable || event.Paid {
		t.Fatalf("aggregate partial event = %#v, want payable nonterminal non-paid", event)
	}
	if event.ResultPath != "" {
		t.Fatalf("aggregate partial event result path = %q, want empty", event.ResultPath)
	}
}

func TestLedgerInvariantReconciliationLogsScopedContext(t *testing.T) {
	sourceBytes, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	source := string(sourceBytes)
	body := extractMainFunctionBody(t, source, "runLedgerInvariantReconciliation")
	for _, token := range []string{
		"ledgerInvariantReason(issue)",
		"ledgerInvariantCorrelationID(issue)",
		"correlation_id=%s",
		"merchant=%s",
		"domain=%s",
		"chain=%d",
		"token=%s",
		"symbol=%s",
		"net=%s",
	} {
		if !strings.Contains(body, token) {
			t.Fatalf("ledger invariant reconciliation missing scoped token %q", token)
		}
	}
	for _, forbidden := range []string{"api_secret", "webhook_secret", "private_key", "mnemonic", "raw_signature"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("ledger invariant reconciliation must not log secret marker %q", forbidden)
		}
	}
	if !strings.Contains(source, "func ledgerInvariantReason(") || !strings.Contains(source, "func ledgerInvariantDomainID(") {
		t.Fatal("ledger invariant reconciliation helper functions are missing")
	}
}

func TestChainConfirmationRequirementDefaults(t *testing.T) {
	t.Setenv("FINALITY_CONFIRMATIONS_DEFAULT", "")
	t.Setenv("CHAIN_0_CONFIRMATIONS", "")
	t.Setenv("BITCOIN_CONFIRMATIONS", "")
	t.Setenv("CHAIN_99999999_CONFIRMATIONS", "")
	t.Setenv("SOLANA_CONFIRMATIONS", "")
	t.Setenv("CHAIN_99999998_CONFIRMATIONS", "")
	t.Setenv("TRON_CONFIRMATIONS", "")
	t.Setenv("CHAIN_1_CONFIRMATIONS", "")
	t.Setenv("ETHEREUM_CONFIRMATIONS", "")

	cases := []struct {
		name    string
		chainID constants.ChainID
		want    uint
	}{
		{name: "bitcoin", chainID: constants.Bitcoin, want: 3},
		{name: "solana", chainID: constants.Solana, want: 1},
		{name: "tron", chainID: constants.TRON, want: 20},
		{name: "evm-default", chainID: constants.Ethereum, want: 12},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := chainConfirmationRequirement(tc.chainID); got != tc.want {
				t.Fatalf("chainConfirmationRequirement(%d) = %d, want %d", tc.chainID, got, tc.want)
			}
		})
	}
}

func TestLedgerInvariantReconciliationUsesScopedContext(t *testing.T) {
	sourceBytes, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	source := string(sourceBytes)
	body := extractMainFunctionBody(t, source, "runLedgerInvariantReconciliation")
	for _, token := range []string{
		"correlationID",
		"issue.MerchantID",
		"domainID",
		"ledgerInvariantReason(issue)",
		"ledgerInvariantCorrelationID(issue)",
		"CreateScopedOpenIfMissing",
		"ReconciliationScope",
		"AffectedResourceIDs",
		"Evidence",
		"Reconciliation job opened correlation_id=%s merchant=%s domain=%s",
	} {
		if !strings.Contains(body, token) {
			t.Fatalf("ledger invariant reconciliation missing scoped context token %q", token)
		}
	}
	for _, token := range []string{
		`"ledger_invariant:" + issue.IdempotencyKey`,
		`fmt.Sprintf("ledger_invariant:%s:%s:%d:%s"`,
	} {
		if !strings.Contains(source, token) {
			t.Fatalf("ledger invariant helper missing token %q", token)
		}
	}
	for _, forbidden := range []string{"api_secret", "webhook_secret", "private_key", "mnemonic", "raw_signature"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("ledger invariant reconciliation must not log sensitive token %q", forbidden)
		}
	}
}

func TestLedgerInvariantReasonIsBoundedAndDistinctForLongKeys(t *testing.T) {
	merchantID := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	base := repositories.LedgerInvariantIssue{
		MerchantID: merchantID,
		ChainID:    int64(constants.Ethereum),
	}
	first := base
	first.IdempotencyKey = strings.Repeat("same-prefix-", 20) + "first"
	second := base
	second.IdempotencyKey = strings.Repeat("same-prefix-", 20) + "second"

	firstReason := ledgerInvariantReason(first)
	secondReason := ledgerInvariantReason(second)
	if len(firstReason) > 120 || len(secondReason) > 120 {
		t.Fatalf("ledger invariant reasons must fit DB size: %q %q", firstReason, secondReason)
	}
	if firstReason == secondReason {
		t.Fatalf("long invariant reasons collided: %q", firstReason)
	}
	if !strings.Contains(firstReason, ":h=") || !strings.Contains(secondReason, ":h=") {
		t.Fatalf("truncated invariant reasons must include hash suffix: %q %q", firstReason, secondReason)
	}
}

func extractMainFunctionBody(t *testing.T, source, functionName string) string {
	t.Helper()
	start := strings.Index(source, "func "+functionName+"(")
	if start == -1 {
		t.Fatalf("function %s not found", functionName)
	}
	open := strings.Index(source[start:], "{")
	if open == -1 {
		t.Fatalf("function %s has no opening brace", functionName)
	}
	index := start + open
	depth := 0
	for i := index; i < len(source); i++ {
		switch source[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return source[index : i+1]
			}
		}
	}
	t.Fatalf("function %s has no closing brace", functionName)
	return ""
}

func TestGatewayStartsIdleCheckoutWatchersOnly(t *testing.T) {
	source, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	body := extractMainFunctionBody(t, string(source), "startChainInfrastructure")
	if !strings.Contains(body, "txrescan.NewCheckoutWatcher(") || !strings.Contains(body, "router.CheckoutWatchers[chain.ChainID()] = worker") {
		t.Fatal("each registered chain needs an idle watcher reachable from checkout")
	}
	for _, forbidden := range []string{"workers/listeners/", "workers/dispatcher", "workers/indexer", "AddressIndexLoad", "NewRpcListener(", "ObserveScannedBlock", "ChainStateRepo.Update(", "ReplayHistoricalRange("} {
		if strings.Contains(string(source), forbidden) {
			t.Fatalf("gateway must not start block scans or write checkpoints through %q", forbidden)
		}
	}
	if strings.Contains(body, "ChainStateRepo") {
		t.Fatal("starting the gateway must not load, create or delete chain checkpoints")
	}
}

func TestOutboundFinalityRequiresMerchantOwnedSource(t *testing.T) {
	db := testdb.Open(t)
	if err := db.AutoMigrate(&models.Merchant{}, &models.Domain{}, &models.Wallet{}); err != nil {
		t.Fatal(err)
	}
	merchant := models.Merchant{ID: uuid.New(), Name: "Shop", Email: "shop@example.test"}
	domain := models.Domain{ID: uuid.New(), MerchantID: merchant.ID, DomainURL: "shop.example.test"}
	wallet := models.Wallet{ID: uuid.New(), MerchantID: merchant.ID, DomainID: domain.ID, EthereumAddress: "0x1234567890123456789012345678901234567890"}
	for _, row := range []any{&merchant, &domain, &wallet} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	verifier := &txrescan.Service{WalletRepo: repositories.NewWalletRepo(repositories.NewDomainRepo(repositories.NewMerchantRepo(db, nil)))}
	expected := models.OutboundTransaction{MerchantID: uuid.New(), WalletID: wallet.ID, ChainName: "ethereum", TxHash: "0x123"}
	if tx, err := outboundTerminalTransaction(t.Context(), verifier, expected); tx != nil || err == nil || !strings.Contains(err.Error(), "different merchant") {
		t.Fatalf("foreign wallet was not rejected before RPC: %v, %v", tx, err)
	}
	expected.MerchantID = merchant.ID
	expected.WalletID = uuid.Nil
	if tx, err := outboundTerminalTransaction(t.Context(), verifier, expected); tx != nil || err == nil {
		t.Fatal("missing wallet must never settle")
	}
}
