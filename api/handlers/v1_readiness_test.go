package handlers

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"core/blockchain"
	"core/constants"
	"core/models"
	"core/services/dbmigrations"
	"core/services/providerhealth"
	"core/services/signer"
	"core/types"
)

func TestV1ReadinessOK(t *testing.T) {
	if v1ReadinessOK(nil) {
		t.Fatal("empty checks should not be ready")
	}
	if !v1ReadinessOK([]types.V1ReadinessCheck{{Name: "database", OK: true}}) {
		t.Fatal("all passing checks should be ready")
	}
	if v1ReadinessOK([]types.V1ReadinessCheck{{Name: "database", OK: true}, {Name: "rpc", OK: false}}) {
		t.Fatal("failing check should not be ready")
	}
}

type fakeV1ProviderHealth []models.ProviderHealthSnapshot

func (f fakeV1ProviderHealth) ListByChain(ctx context.Context, chainID constants.ChainID) ([]models.ProviderHealthSnapshot, error) {
	out := make([]models.ProviderHealthSnapshot, 0, len(f))
	for _, snapshot := range f {
		if snapshot.ChainID == chainID {
			out = append(out, snapshot)
		}
	}
	return out, nil
}

type fakeReadinessChain struct {
	id     constants.ChainID
	name   string
	rpcs   []string
	wallet *blockchain.WalletDetails
}

func (f fakeReadinessChain) ChainID() constants.ChainID { return f.id }
func (f fakeReadinessChain) Name() string               { return f.name }
func (f fakeReadinessChain) WSS() []string              { return nil }
func (f fakeReadinessChain) RPCs() []string             { return f.rpcs }
func (f fakeReadinessChain) Create(context.Context) (*blockchain.WalletDetails, error) {
	return nil, nil
}
func (f fakeReadinessChain) CreateHDWallet(context.Context, int, int) (*blockchain.WalletDetails, error) {
	return f.wallet, nil
}
func (f fakeReadinessChain) Deposit(context.Context, blockchain.WalletDetails, string, string) (*blockchain.TransactionResult, error) {
	return nil, nil
}
func (f fakeReadinessChain) Withdraw(context.Context, blockchain.WalletDetails, string, string) (*blockchain.TransactionResult, error) {
	return nil, nil
}
func (f fakeReadinessChain) WithdrawToken(context.Context, blockchain.WalletDetails, string, string, string) (*blockchain.TransactionResult, error) {
	return nil, nil
}
func (f fakeReadinessChain) Sweep(context.Context, blockchain.WalletDetails) (*blockchain.TransactionResult, error) {
	return nil, nil
}
func (f fakeReadinessChain) SweepTo(context.Context, blockchain.WalletDetails, string) (*blockchain.TransactionResult, error) {
	return nil, nil
}
func (f fakeReadinessChain) SweepERC20To(context.Context, blockchain.WalletDetails, string, string) (*blockchain.TransactionResult, error) {
	return nil, nil
}
func (f fakeReadinessChain) PrefundGas(context.Context, blockchain.WalletDetails, string) (*blockchain.TransactionResult, error) {
	return nil, nil
}
func (f fakeReadinessChain) ValidateAddress(string) bool       { return true }
func (f fakeReadinessChain) AddWorker(blockchain.Worker) error { return nil }
func (f fakeReadinessChain) RemoveWorker(blockchain.Worker) error {
	return nil
}
func (f fakeReadinessChain) WorkerCount() int { return 1 }
func (f fakeReadinessChain) BatchBalances(context.Context, []string, int) []models.BalanceResult {
	return nil
}
func (f fakeReadinessChain) StartWorkers(context.Context) error { return nil }
func (f fakeReadinessChain) StopWorkers() error                 { return nil }

func TestV1ReadinessProductionWalletMustBeWatchOnly(t *testing.T) {
	for _, tc := range []struct {
		name, env string
		wallet    blockchain.WalletDetails
		ok        bool
	}{
		{"watch only", "production", blockchain.WalletDetails{WatchOnly: true}, true},
		{"regular wallet", "production", blockchain.WalletDetails{}, false},
		{"private material", "production", blockchain.WalletDetails{WatchOnly: true, PrivateKey: "private-marker"}, false},
		{"seed material", "production", blockchain.WalletDetails{WatchOnly: true, MnemonicPhrase: "private-marker"}, false},
		{"development", "development", blockchain.WalletDetails{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("APP_ENV", tc.env)
			tc.wallet.Address = "test-address"
			chain := fakeReadinessChain{id: constants.Ethereum, name: "ethereum", wallet: &tc.wallet}
			var checks []types.V1ReadinessCheck
			v1AppendChainReadinessChecks(t.Context(), &checks, chain, fakeV1ProviderHealth{})
			for _, check := range checks {
				if check.Name != "chain.ethereum.wallet_derivation" {
					continue
				}
				if check.OK != tc.ok || strings.Contains(check.Error+check.Details, "private-marker") {
					t.Fatal("unexpected wallet readiness or sensitive diagnostic")
				}
				if tc.ok && strings.Contains(check.Details, "external signer watch-only") != tc.wallet.WatchOnly {
					t.Fatalf("wrong derivation description: %s", check.Details)
				}
				return
			}
			t.Fatal("missing wallet readiness check")
		})
	}
}

func TestV1ProviderHealthReadinessUsesSnapshots(t *testing.T) {
	t.Setenv("APP_ENV", "production")
	t.Setenv("PROVIDER_HEALTH_REQUIRE_HASH", "false")
	added := make([]types.V1ReadinessCheck, 0)
	add := func(name string, ok bool, details string, err error) {
		check := types.V1ReadinessCheck{Name: name, OK: ok, Details: details}
		if err != nil {
			check.Error = err.Error()
		}
		added = append(added, check)
	}
	chain := fakeReadinessChain{id: constants.Ethereum, name: "ethereum", rpcs: []string{"https://rpc.example.com"}}
	v1AppendProviderHealthReadiness(context.Background(), add, "chain.ethereum", chain, fakeV1ProviderHealth{{
		ChainID:         constants.Ethereum,
		ChainName:       "ethereum",
		ProviderLabel:   "rpc.example.com",
		ProviderURLHash: providerhealth.URLHash(chain.rpcs[0]),
		Reachable:       true,
		LatestHeight:    10,
		CheckedAt:       time.Now(),
		Status:          models.ProviderHealthStatusHealthy,
		Selected:        true,
	}})
	if len(added) != 1 || !added[0].OK || !strings.Contains(added[0].Details, "healthy=1") {
		t.Fatalf("readiness checks = %#v, want healthy provider ok", added)
	}
}

func TestV1ProviderHealthReadinessProductionFailover(t *testing.T) {
	t.Setenv("APP_ENV", "production")
	t.Setenv("PROVIDER_HEALTH_INTERVAL", "30s")
	t.Setenv("PROVIDER_HEALTH_TIMEOUT", "5s")
	t.Setenv("PROVIDER_HEALTH_REQUIRE_HASH", "false")
	t.Setenv("PROVIDER_HEALTH_STALE_LAG_BLOCKS", "3")
	const first = "https://rpc.example.com/path?key=private-marker"
	const second = "https://other.example.com"
	chain := fakeReadinessChain{id: constants.Ethereum, name: "ethereum", rpcs: []string{first, second}}
	newSnapshot := func(url string, selected bool) models.ProviderHealthSnapshot {
		return models.ProviderHealthSnapshot{
			ChainID: chain.id, ChainName: chain.name, ProviderLabel: first, ProviderURLHash: providerhealth.URLHash(url),
			Status: models.ProviderHealthStatusHealthy, Reachable: true, LatestHeight: 100,
			CheckedAt: time.Now().Add(-time.Second), Selected: selected,
		}
	}
	check := func(t *testing.T, want bool, rows ...models.ProviderHealthSnapshot) {
		t.Helper()
		calls := 0
		v1AppendProviderHealthReadiness(t.Context(), func(name string, ok bool, details string, err error) {
			calls++
			if strings.Contains(details, "private-marker") || err != nil && strings.Contains(err.Error(), "private-marker") {
				t.Fatal("endpoint metadata leaked into readiness diagnostics")
			}
			if name != "chain."+chain.name+".provider_health" || ok != want || (err == nil) != want {
				t.Errorf("got ok=%v details=%q err=%v, want ok=%v", ok, details, err, want)
			}
		}, "chain."+chain.name, chain, fakeV1ProviderHealth(rows))
		if calls != 1 {
			t.Fatalf("provider checks = %d", calls)
		}
	}
	primary, standby := newSnapshot(first, true), newSnapshot(second, false)
	check(t, true, standby)
	check(t, true, primary, standby)
	check(t, false, primary, newSnapshot(second, true))
	check(t, false, newSnapshot("https://rpc.example.com/path?key=old", true))
	check(t, true, primary, newSnapshot("https://retired.example.com", true))
	for _, tc := range []struct {
		name   string
		change func(*models.ProviderHealthSnapshot)
	}{
		{"missing hash", func(s *models.ProviderHealthSnapshot) { s.ProviderURLHash = "" }},
		{"missing timestamp", func(s *models.ProviderHealthSnapshot) { s.CheckedAt = time.Time{} }},
		{"stale", func(s *models.ProviderHealthSnapshot) { s.CheckedAt = time.Now().Add(-66 * time.Second) }},
		{"future", func(s *models.ProviderHealthSnapshot) { s.CheckedAt = time.Now().Add(time.Minute) }},
		{"unreachable", func(s *models.ProviderHealthSnapshot) { s.Reachable = false }},
		{"missing height", func(s *models.ProviderHealthSnapshot) { s.LatestHeight = 0 }},
		{"lagging", func(s *models.ProviderHealthSnapshot) { s.LagFromReference = 4 }},
		{"degraded", func(s *models.ProviderHealthSnapshot) { s.Status = models.ProviderHealthStatusDegraded }},
		{"failed", func(s *models.ProviderHealthSnapshot) { s.Status = models.ProviderHealthStatusUnhealthy }},
		{"unknown", func(s *models.ProviderHealthSnapshot) { s.Status = models.ProviderHealthStatusUnknown }},
		{"error", func(s *models.ProviderHealthSnapshot) { s.ErrorCategory = "private-marker" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := primary
			tc.change(&bad)
			check(t, false, bad)
			// A selected provider must be usable. Unmatched historical
			// rows are ignored even when marked selected.
			check(t, bad.ProviderURLHash == "", bad, standby)
			bad.Selected = false
			check(t, true, bad, newSnapshot(second, true))
		})
	}
	t.Run("head hash policy changed", func(t *testing.T) {
		t.Setenv("PROVIDER_HEALTH_REQUIRE_HASH", "true")
		check(t, false, primary)
		withHash := primary
		withHash.HeadHash = "0x123"
		check(t, true, withHash)
	})
	t.Run("TRON uses configured gRPC probes", func(t *testing.T) {
		t.Setenv("TRON_GRPC_ENDPOINTS", "grpc://tron.example:50051,tron.example:50051")
		chain.id, chain.name = constants.TRON, "tron"
		if len(v1ProviderEndpoints(chain)) != 1 {
			t.Fatal("duplicate TRON probes would conflict in a single batch")
		}
		check(t, false, newSnapshot(first, true))
		check(t, true, newSnapshot("tron.example:50051", true))
	})
}

func TestV1ProviderHealthReadinessDevelopmentWithoutSnapshot(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	chain := fakeReadinessChain{id: constants.Bitcoin, name: "bitcoin"}
	var ready bool
	v1AppendProviderHealthReadiness(t.Context(), func(_ string, ok bool, _ string, err error) {
		ready = ok && err == nil
	}, "chain.bitcoin", chain, fakeV1ProviderHealth{})
	if !ready {
		t.Fatal("development observe mode should not require a periodic probe")
	}
}

func TestV1ProviderHealthReadinessRequiresSnapshotsInProduction(t *testing.T) {
	t.Setenv("APP_ENV", "production")
	var check types.V1ReadinessCheck
	add := func(name string, ok bool, details string, err error) {
		check = types.V1ReadinessCheck{Name: name, OK: ok, Details: details}
		if err != nil {
			check.Error = err.Error()
		}
	}
	v1AppendProviderHealthReadiness(context.Background(), add, "chain.ethereum", fakeReadinessChain{id: constants.Ethereum, name: "ethereum"}, fakeV1ProviderHealth{})
	if check.OK || !strings.Contains(check.Error, "provider health snapshot is required") {
		t.Fatalf("check = %#v, want missing snapshot failure", check)
	}
}

func TestV1ReadinessCountDetails(t *testing.T) {
	counts := map[string]int64{
		"pending":     2,
		"failed":      1,
		"dead_letter": 0,
	}
	got := v1ReadinessCountDetails(counts, "pending", "processing", "failed", "dead_letter")
	want := "pending=2, processing=0, failed=1, dead_letter=0"
	if got != want {
		t.Fatalf("details = %q, want %q", got, want)
	}
}

func TestV1ReadinessCountTotal(t *testing.T) {
	counts := map[string]int64{
		"open":                  2,
		"processing":            3,
		"needs_operator_action": 4,
		"retry_scheduled":       1,
		"failed":                5,
	}
	if got := v1ReadinessCountTotal(counts, "open", "processing", "needs_operator_action", "retry_scheduled", "failed"); got != 15 {
		t.Fatalf("total = %d, want 15", got)
	}
}

type fakeV1ReadinessStatusCounter struct {
	counts   map[string]int64
	statuses []string
	err      error
}

func (f *fakeV1ReadinessStatusCounter) CountByStatus(_ context.Context, statuses ...string) (map[string]int64, error) {
	f.statuses = append([]string(nil), statuses...)
	return f.counts, f.err
}

func TestV1MoneyEventOutboxReadinessCountsRetryStatusesAndBlocksDeadLetters(t *testing.T) {
	for _, tc := range []struct {
		name       string
		deadLetter int64
		wantOK     bool
	}{
		{name: "no dead letters", deadLetter: 0, wantOK: true},
		{name: "dead letter blocks readiness", deadLetter: 2, wantOK: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			counter := &fakeV1ReadinessStatusCounter{counts: map[string]int64{
				models.MoneyEventOutboxStatusPending:    3,
				models.MoneyEventOutboxStatusProcessing: 1,
				models.MoneyEventOutboxStatusFailed:     4,
				models.MoneyEventOutboxStatusDeadLetter: tc.deadLetter,
			}}
			checks := make([]types.V1ReadinessCheck, 0, 1)
			v1AppendMoneyEventOutboxReadiness(context.Background(), &checks, counter)

			wantStatuses := []string{"pending", "processing", "failed", "dead_letter"}
			if strings.Join(counter.statuses, ",") != strings.Join(wantStatuses, ",") {
				t.Fatalf("queried statuses = %v, want %v", counter.statuses, wantStatuses)
			}
			if len(checks) != 1 || checks[0].Name != "money_event.outbox_backlog" || checks[0].OK != tc.wantOK {
				t.Fatalf("readiness checks = %#v, want ok=%v", checks, tc.wantOK)
			}
			wantDetails := "pending=3, processing=1, failed=4, dead_letter=" + strconv.FormatInt(tc.deadLetter, 10)
			if checks[0].Details != wantDetails {
				t.Fatalf("details = %q, want %q", checks[0].Details, wantDetails)
			}
		})
	}
}

func TestV1AppendReadinessCheckRedactsSecrets(t *testing.T) {
	checks := make([]types.V1ReadinessCheck, 0, 1)
	v1AppendReadinessCheck(&checks, "probe", false, "rpc api_secret=plain", errors.New("webhook_secret=plain raw_signature=abc"))

	if len(checks) != 1 {
		t.Fatalf("checks = %d, want one", len(checks))
	}
	serialized := checks[0].Details + " " + checks[0].Error
	for _, forbidden := range []string{"api_secret=plain", "webhook_secret=plain", "raw_signature=abc"} {
		if strings.Contains(serialized, forbidden) {
			t.Fatalf("readiness check leaked %q: %#v", forbidden, checks[0])
		}
	}
	if !strings.Contains(serialized, "[redacted]") {
		t.Fatalf("readiness check should include redaction marker: %#v", checks[0])
	}
}

func TestV1MigrationStrategyReadiness(t *testing.T) {
	latestMigrationID, err := dbmigrations.LatestID()
	if err != nil {
		t.Fatalf("latest migration id: %v", err)
	}

	t.Setenv("APP_ENV", "development")
	t.Setenv("ALLOW_AUTOMIGRATE_IN_PRODUCTION", "")
	t.Setenv("GATEWAY_DB_MIGRATION_VERSION", "")
	ok, _, err := v1MigrationStrategyReadiness()
	if !ok || err != nil {
		t.Fatalf("development migration readiness ok=%v err=%v, want ok", ok, err)
	}

	t.Setenv("APP_ENV", "production")
	ok, _, err = v1MigrationStrategyReadiness()
	if ok || err == nil {
		t.Fatalf("production without migration evidence ok=%v err=%v, want failure", ok, err)
	}

	t.Setenv("GATEWAY_DB_MIGRATION_VERSION", latestMigrationID)
	ok, _, err = v1MigrationStrategyReadiness()
	if !ok || err != nil {
		t.Fatalf("production with migration evidence ok=%v err=%v, want ok", ok, err)
	}

	t.Setenv("ALLOW_AUTOMIGRATE_IN_PRODUCTION", "true")
	ok, _, err = v1MigrationStrategyReadiness()
	if ok || err == nil {
		t.Fatalf("production AutoMigrate override ok=%v err=%v, want failure", ok, err)
	}
}

func TestV1ProductionSignerReadiness(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("SIGNER_MODE", "")
	t.Setenv("ALLOW_SOFTWARE_SIGNER_IN_PRODUCTION", "")
	ok, _, err := v1ProductionSignerReadiness()
	if !ok || err != nil {
		t.Fatalf("development signer readiness ok=%v err=%v, want ok", ok, err)
	}

	t.Setenv("APP_ENV", "production")
	ok, _, err = v1ProductionSignerReadiness()
	if ok || !errors.Is(err, signer.ErrProductionSoftwareSignerDisabled) {
		t.Fatalf("production default software signer ok=%v err=%v, want software signer failure", ok, err)
	}

	t.Setenv("ALLOW_SOFTWARE_SIGNER_IN_PRODUCTION", "true")
	ok, _, err = v1ProductionSignerReadiness()
	if ok || !errors.Is(err, signer.ErrProductionSoftwareSignerDisabled) {
		t.Fatalf("production software signer override ok=%v err=%v, want software signer failure", ok, err)
	}

	t.Setenv("ALLOW_SOFTWARE_SIGNER_IN_PRODUCTION", "")
	t.Setenv("SIGNER_MODE", "kms")
	ok, _, err = v1ProductionSignerReadiness()
	if ok || !errors.Is(err, signer.ErrExternalSignerIntegrationRequired) {
		t.Fatalf("unimplemented external signer ok=%v err=%v, want external integration failure", ok, err)
	}

	t.Setenv("SIGNER_MODE", "vault")
	ok, details, err := v1ProductionSignerReadiness()
	if ok || !errors.Is(err, signer.ErrExternalSignerIntegrationRequired) || !strings.Contains(details, "vault") {
		t.Fatalf("vault signer readiness ok=%v details=%q err=%v, want external integration failure", ok, details, err)
	}

	restore := signer.RegisterCustodyAdapter(fakeV1SignerAdapter{health: signer.AdapterHealth{
		Ready:    true,
		Mode:     "vault",
		Provider: "vault-primary",
	}})
	defer restore()
	ok, details, err = v1ProductionSignerReadiness()
	if !ok || err != nil || !strings.Contains(details, "vault-primary") {
		t.Fatalf("vault signer readiness with adapter ok=%v details=%q err=%v, want ready", ok, details, err)
	}
}

func TestV1MetricsAccessReadiness(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("METRICS_BEARER_TOKEN", "")
	ok, _, err := v1MetricsAccessReadiness()
	if !ok || err != nil {
		t.Fatalf("development metrics readiness ok=%v err=%v, want ok", ok, err)
	}

	t.Setenv("APP_ENV", "production")
	ok, _, err = v1MetricsAccessReadiness()
	if ok || err == nil {
		t.Fatalf("production missing metrics token ok=%v err=%v, want failure", ok, err)
	}

	t.Setenv("METRICS_BEARER_TOKEN", "metrics-token")
	ok, _, err = v1MetricsAccessReadiness()
	if !ok || err != nil {
		t.Fatalf("production metrics token ok=%v err=%v, want ok", ok, err)
	}
}

func TestV1PortalJWTReadiness(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("PORTAL_JWT_SECRET", "")
	t.Setenv("DEALER_SESSION_SECRET", "")
	t.Setenv("SESSION_SECRET", "")
	t.Setenv("MASTER_KEY", "")
	ok, _, err := v1PortalJWTReadiness()
	if !ok || err != nil {
		t.Fatalf("development portal jwt readiness ok=%v err=%v, want ok", ok, err)
	}

	t.Setenv("APP_ENV", "production")
	ok, _, err = v1PortalJWTReadiness()
	if ok || err == nil {
		t.Fatalf("production missing portal jwt secret ok=%v err=%v, want failure", ok, err)
	}

	t.Setenv("MASTER_KEY", "stable-production-master-key")
	ok, _, err = v1PortalJWTReadiness()
	if !ok || err != nil {
		t.Fatalf("production portal jwt secret ok=%v err=%v, want ok", ok, err)
	}
}

type fakeV1SignerAdapter struct {
	health signer.AdapterHealth
}

func (f fakeV1SignerAdapter) DeriveAddress(context.Context, signer.DeriveAddressRequest) (signer.DeriveAddressResponse, error) {
	return signer.DeriveAddressResponse{}, nil
}

func (f fakeV1SignerAdapter) SignTransaction(context.Context, signer.SignTransactionRequest) (signer.SignTransactionResponse, error) {
	return signer.SignTransactionResponse{}, nil
}

func (f fakeV1SignerAdapter) SignMessage(context.Context, signer.SignMessageRequest) (signer.SignMessageResponse, error) {
	return signer.SignMessageResponse{}, nil
}

func (f fakeV1SignerAdapter) KeyReference(context.Context, signer.DeriveAddressRequest) (string, error) {
	return "vault:key:ref", nil
}

func (f fakeV1SignerAdapter) Health(context.Context) signer.AdapterHealth {
	return f.health
}
