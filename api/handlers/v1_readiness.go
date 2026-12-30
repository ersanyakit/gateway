package handlers

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"core/blockchain"
	"core/constants"
	"core/models"
	"core/services/dbmigrations"
	"core/services/providerhealth"
	"core/services/signer"
	"core/types"

	"github.com/gofiber/fiber/v3"
)

const v1ReadinessTimeout = 20 * time.Second

// HandleV1CommonReadiness godoc
// @Summary Production readiness
// @Description Validates database access, chain registration, listener registration, live RPC access, and Trust Wallet Core HD wallet derivation.
// @Tags Common
// @Produce json
// @Security ApiKeyAuth
// @Success 200 {object} types.V1ReadinessResponse
// @Failure 401 {object} types.V1ErrorResponse
// @Failure 503 {object} types.V1ReadinessResponse
// @Router /api/v1/common/readiness [get]
func HandleV1CommonReadiness(deps V1APIDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		if deps.DomainRepo == nil {
			return v1Err(c, fiber.StatusServiceUnavailable, "readiness check unavailable")
		}
		if _, err := v1ResolveDomain(c, deps.DomainRepo); err != nil {
			return v1Err(c, fiber.StatusUnauthorized, err.Error())
		}

		ctx, cancel := context.WithTimeout(c.Context(), v1ReadinessTimeout)
		defer cancel()

		checks := v1RunReadinessChecks(ctx, deps)
		ready := v1ReadinessOK(checks)
		status := fiber.StatusOK
		if !ready {
			status = fiber.StatusServiceUnavailable
		}

		return c.Status(status).JSON(fiber.Map{
			"result": "ok",
			"data": types.V1ReadinessData{
				Ready:     ready,
				Timestamp: time.Now().UTC().Format(time.RFC3339),
				Checks:    v1PublicReadinessChecks(checks),
			},
		})
	}
}

// The operator dashboard also consumes these checks. Keep its diagnostics
// separate from merchant responses, including on successful checks where
// details may contain selected provider names and configuration values.
func v1PublicReadinessChecks(checks []types.V1ReadinessCheck) []types.V1ReadinessCheck {
	public := make([]types.V1ReadinessCheck, len(checks))
	for i, check := range checks {
		public[i] = types.V1ReadinessCheck{Name: check.Name, OK: check.OK, Details: "ready"}
		if !check.OK {
			public[i].Details = "not ready"
			public[i].Error = "readiness check failed"
		}
	}
	return public
}

func v1RunReadinessChecks(ctx context.Context, deps V1APIDeps) []types.V1ReadinessCheck {
	checks := make([]types.V1ReadinessCheck, 0, 64)
	add := func(name string, ok bool, details string, err error) {
		v1AppendReadinessCheck(&checks, name, ok, details, err)
	}

	if deps.DomainRepo == nil || deps.DomainRepo.DB() == nil {
		add("database", false, "", errors.New("database is not configured"))
	} else if pool, err := deps.DomainRepo.DB().DB(); err != nil {
		add("database", false, "", err)
	} else if err := pool.PingContext(ctx); err != nil {
		add("database", false, "", err)
	} else {
		add("database", true, "database ping succeeded", nil)
	}

	migrationOK, migrationDetails, migrationErr := v1MigrationStrategyReadiness()
	add("migration.strategy", migrationOK, migrationDetails, migrationErr)

	signerOK, signerDetails, signerErr := signer.ProductionReadinessContext(ctx)
	add("signer.production", signerOK, signerDetails, signerErr)

	metricsOK, metricsDetails, metricsErr := v1MetricsAccessReadiness()
	add("metrics.access", metricsOK, metricsDetails, metricsErr)

	portalJWTOK, portalJWTDetails, portalJWTErr := v1PortalJWTReadiness()
	add("portal.jwt_secret", portalJWTOK, portalJWTDetails, portalJWTErr)

	v1AppendOperationalReadinessChecks(ctx, &checks, deps)

	if deps.Blockchains == nil {
		add("chain.registry", false, "", errors.New("blockchain factory is not configured"))
		return checks
	}

	chainNames := deps.Blockchains.ListChains()
	if len(chainNames) == 0 {
		add("chain.registry", false, "", errors.New("no chains are registered"))
		return checks
	}

	missing := make([]string, 0)
	for _, chainID := range constants.AllChainIDs() {
		if _, err := deps.Blockchains.GetChainByID(chainID); err != nil {
			missing = append(missing, fmt.Sprintf("%s(%d)", constants.ChainName(chainID), chainID))
		}
	}
	if len(missing) > 0 {
		add("chain.registry", false, "registered chains: "+strings.Join(chainNames, ", "), fmt.Errorf("missing chains: %s", strings.Join(missing, ", ")))
	} else {
		add("chain.registry", true, fmt.Sprintf("%d chains registered", len(chainNames)), nil)
	}

	for _, chainName := range chainNames {
		chain, err := deps.Blockchains.GetChain(chainName)
		if err != nil {
			add("chain."+chainName+".registered", false, "", err)
			continue
		}
		v1AppendChainReadinessChecks(ctx, &checks, chain, deps.ProviderHealthRepo)
	}

	return checks
}

func v1AppendOperationalReadinessChecks(ctx context.Context, checks *[]types.V1ReadinessCheck, deps V1APIDeps) {
	add := func(name string, ok bool, details string, err error) {
		v1AppendReadinessCheck(checks, name, ok, details, err)
	}

	if deps.MoneyEventOutboxRepo == nil {
		add("money_event.outbox_backlog", false, "", errors.New("money event outbox repository is not configured"))
	} else {
		v1AppendMoneyEventOutboxReadiness(ctx, checks, deps.MoneyEventOutboxRepo)
	}

	webhookStatuses := []string{
		models.WebhookDeliveryStatusPending,
		models.WebhookDeliveryStatusProcessing,
		models.WebhookDeliveryStatusFailed,
		models.WebhookDeliveryStatusDeadLetter,
	}
	if deps.WebhookDeliveryRepo == nil {
		add("webhook.delivery_backlog", false, "", errors.New("webhook delivery repository is not configured"))
	} else if counts, err := deps.WebhookDeliveryRepo.CountByStatus(ctx, webhookStatuses...); err != nil {
		add("webhook.delivery_backlog", false, "", err)
	} else {
		add(
			"webhook.delivery_backlog",
			counts[models.WebhookDeliveryStatusDeadLetter] == 0,
			v1ReadinessCountDetails(counts, webhookStatuses...),
			nil,
		)
	}

	sweepStatuses := []string{
		models.SweepJobStatusPending,
		models.SweepJobStatusProcessing,
		models.SweepJobStatusFailed,
		models.SweepJobStatusDeadLetter,
	}
	if deps.SweepJobRepo == nil {
		add("sweep.job_backlog", false, "", errors.New("sweep job repository is not configured"))
	} else if counts, err := deps.SweepJobRepo.CountByStatus(ctx, sweepStatuses...); err != nil {
		add("sweep.job_backlog", false, "", err)
	} else {
		add(
			"sweep.job_backlog",
			counts[models.SweepJobStatusDeadLetter] == 0,
			v1ReadinessCountDetails(counts, sweepStatuses...),
			nil,
		)
	}

	reconciliationStatuses := []string{
		models.ReconciliationStatusOpen,
		models.ReconciliationStatusProcessing,
		models.ReconciliationStatusNeedsOperatorAction,
		models.ReconciliationStatusRetryScheduled,
		models.ReconciliationStatusFailed,
	}
	if deps.ReconciliationRepo == nil {
		add("reconciliation.drift", false, "", errors.New("reconciliation repository is not configured"))
	} else if counts, err := deps.ReconciliationRepo.CountByStatus(ctx, reconciliationStatuses...); err != nil {
		add("reconciliation.drift", false, "", err)
	} else {
		total := v1ReadinessCountTotal(counts, reconciliationStatuses...)
		add(
			"reconciliation.drift",
			total == 0,
			v1ReadinessCountDetails(counts, reconciliationStatuses...),
			nil,
		)
	}
}

type v1ReadinessStatusCounter interface {
	CountByStatus(context.Context, ...string) (map[string]int64, error)
}

func v1AppendMoneyEventOutboxReadiness(ctx context.Context, checks *[]types.V1ReadinessCheck, counter v1ReadinessStatusCounter) {
	statuses := []string{
		models.MoneyEventOutboxStatusPending,
		models.MoneyEventOutboxStatusProcessing,
		models.MoneyEventOutboxStatusFailed,
		models.MoneyEventOutboxStatusDeadLetter,
	}
	if counter == nil {
		v1AppendReadinessCheck(checks, "money_event.outbox_backlog", false, "", errors.New("money event outbox repository is not configured"))
		return
	}
	counts, err := counter.CountByStatus(ctx, statuses...)
	if err != nil {
		v1AppendReadinessCheck(checks, "money_event.outbox_backlog", false, "", err)
		return
	}
	v1AppendReadinessCheck(
		checks,
		"money_event.outbox_backlog",
		counts[models.MoneyEventOutboxStatusDeadLetter] == 0,
		v1ReadinessCountDetails(counts, statuses...),
		nil,
	)
}

func v1MigrationStrategyReadiness() (bool, string, error) {
	latestMigrationID, err := dbmigrations.LatestID()
	if err != nil {
		return false, "versioned migration artifacts are invalid", err
	}
	if strings.ToLower(strings.TrimSpace(os.Getenv("APP_ENV"))) != "production" {
		return true, "non-production AutoMigrate is enabled; latest migration artifact " + latestMigrationID, nil
	}
	if v1ReadinessEnvBool("ALLOW_AUTOMIGRATE_IN_PRODUCTION") {
		return false, "APP_ENV=production and ALLOW_AUTOMIGRATE_IN_PRODUCTION=true", errors.New("production AutoMigrate override must be disabled before launch")
	}
	appliedMigrationID := strings.TrimSpace(os.Getenv("GATEWAY_DB_MIGRATION_VERSION"))
	if appliedMigrationID == "" {
		return false, "production AutoMigrate is disabled but GATEWAY_DB_MIGRATION_VERSION is empty", fmt.Errorf("production schema migration evidence must reference latest migration %s", latestMigrationID)
	}
	if appliedMigrationID != latestMigrationID {
		return false, "production migration evidence is stale: " + appliedMigrationID, fmt.Errorf("latest required migration is %s", latestMigrationID)
	}
	return true, "production AutoMigrate is disabled; versioned migration evidence " + appliedMigrationID, nil
}

func v1ReadinessEnvBool(key string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func v1ProductionSignerReadiness() (bool, string, error) {
	return signer.ProductionReadiness()
}

func v1MetricsAccessReadiness() (bool, string, error) {
	if strings.ToLower(strings.TrimSpace(os.Getenv("APP_ENV"))) != "production" {
		return true, "non-production metrics access policy", nil
	}
	if strings.TrimSpace(os.Getenv("METRICS_BEARER_TOKEN")) == "" {
		return false, "METRICS_BEARER_TOKEN is empty in production", errors.New("production metrics endpoint must be protected")
	}
	return true, "production metrics bearer token is configured", nil
}

func v1PortalJWTReadiness() (bool, string, error) {
	if strings.ToLower(strings.TrimSpace(os.Getenv("APP_ENV"))) != "production" {
		return true, "non-production portal JWT secret policy", nil
	}
	for _, key := range []string{"PORTAL_JWT_SECRET", "DEALER_SESSION_SECRET", "SESSION_SECRET", "MASTER_KEY"} {
		if strings.TrimSpace(os.Getenv(key)) != "" {
			return true, key + " is configured", nil
		}
	}
	return false, "no stable portal JWT/session secret is configured", errors.New("production portal JWT signing requires a stable secret")
}

func v1ReadinessCountDetails(counts map[string]int64, statuses ...string) string {
	parts := make([]string, 0, len(statuses))
	for _, status := range statuses {
		parts = append(parts, fmt.Sprintf("%s=%d", status, counts[status]))
	}
	return strings.Join(parts, ", ")
}

func v1ReadinessCountTotal(counts map[string]int64, statuses ...string) int64 {
	var total int64
	for _, status := range statuses {
		total += counts[status]
	}
	return total
}

func v1AppendReadinessCheck(checks *[]types.V1ReadinessCheck, name string, ok bool, details string, err error) {
	check := types.V1ReadinessCheck{Name: name, OK: ok, Details: v1RedactReadinessText(details)}
	if err != nil {
		check.Error = v1RedactReadinessText(err.Error())
	}
	*checks = append(*checks, check)
}

func v1RedactReadinessText(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	lower := strings.ToLower(value)
	for _, marker := range []string{
		"api_secret",
		"webhook_secret",
		"x-api-secret",
		"authorization",
		"raw_signature",
		"signature=",
		"mnemonic",
		"private_key",
		"raw_tx",
		"signed_tx",
	} {
		if strings.Contains(lower, marker) {
			return "[redacted]"
		}
	}
	return value
}

type v1ProviderHealthLister interface {
	ListByChain(ctx context.Context, chainID constants.ChainID) ([]models.ProviderHealthSnapshot, error)
}

func v1AppendChainReadinessChecks(ctx context.Context, checks *[]types.V1ReadinessCheck, chain blockchain.Chain, providerHealth v1ProviderHealthLister) {
	add := func(name string, ok bool, details string, err error) {
		v1AppendReadinessCheck(checks, name, ok, details, err)
	}

	prefix := "chain." + chain.Name()
	if rpcCount := len(v1ProviderEndpoints(chain)); rpcCount == 0 {
		add(prefix+".rpc_config", false, "", errors.New("no RPC endpoint configured"))
	} else {
		add(prefix+".rpc_config", true, fmt.Sprintf("%d RPC endpoint(s) configured", rpcCount), nil)
	}

	workerCount := chain.WorkerCount()
	if workerCount == 0 {
		add(prefix+".worker", false, "", errors.New("no listener worker registered"))
	} else {
		add(prefix+".worker", true, fmt.Sprintf("%d listener worker(s) registered", workerCount), nil)
	}

	ok, details, err := walletDerivationReadiness(ctx, chain)
	add(prefix+".wallet_derivation", ok, details, err)
	v1AppendProviderHealthReadiness(ctx, add, prefix, chain, providerHealth)
}

func walletDerivationReadiness(ctx context.Context, chain blockchain.Chain) (bool, string, error) {
	wallet, err := chain.CreateHDWallet(ctx, 0, 0)
	switch {
	case err != nil:
		return false, "", errors.New("wallet derivation failed")
	case wallet == nil || strings.TrimSpace(wallet.Address) == "":
		return false, "", errors.New("derived wallet address is empty")
	case !chain.ValidateAddress(wallet.Address):
		return false, "", fmt.Errorf("derived wallet address is invalid for %s", chain.Name())
	case signer.IsProduction() && (!wallet.WatchOnly || wallet.PrivateKey != "" || wallet.MnemonicPhrase != ""):
		return false, "", errors.New("production requires a watch-only wallet from the external signer")
	case wallet.WatchOnly:
		return true, "external signer watch-only address derivation succeeded", nil
	default:
		return true, "Trust Wallet Core HD derivation succeeded", nil
	}
}

func v1AppendProviderHealthReadiness(ctx context.Context, add func(string, bool, string, error), prefix string, chain blockchain.Chain, providerHealth v1ProviderHealthLister) {
	if providerHealth == nil {
		add(prefix+".provider_health", false, "", errors.New("provider health repository is not configured"))
		return
	}
	snapshots, err := providerHealth.ListByChain(ctx, chain.ChainID())
	if err != nil {
		add(prefix+".provider_health", false, "", errors.New("provider health snapshot lookup failed"))
		return
	}
	production := strings.EqualFold(strings.TrimSpace(os.Getenv("APP_ENV")), "production")
	if len(snapshots) == 0 {
		details := "provider health snapshot unavailable"
		if production {
			add(prefix+".provider_health", false, details, errors.New("provider health snapshot is required in production"))
			return
		}
		add(prefix+".provider_health", true, details+"; non-production observe mode", nil)
		return
	}
	// ListByChain retains historical endpoints. Match exact URLs by hash,
	// including paths and credentials, without displaying any of them.
	current := make(map[string]bool)
	if production {
		for _, endpoint := range v1ProviderEndpoints(chain) {
			current[providerhealth.URLHash(endpoint)] = true
		}
	}
	cfg := providerhealth.LoadConfigFromEnv()
	now := time.Now()
	// Allow one missed probe cycle and the timeout of the next probe.
	maxAge := 2*cfg.Interval + cfg.Timeout
	var healthy, degraded, unhealthy, stale, selected, selectedHealthy int
	for _, snapshot := range snapshots {
		if production && (snapshot.ChainID != chain.ChainID() || !current[snapshot.ProviderURLHash]) {
			continue
		}
		if snapshot.Selected {
			selected++
		}
		switch {
		case production && (snapshot.CheckedAt.IsZero() || snapshot.CheckedAt.After(now) || now.Sub(snapshot.CheckedAt) > maxAge):
			stale++
		case snapshot.Status == models.ProviderHealthStatusDegraded:
			degraded++
		case snapshot.Status != models.ProviderHealthStatusHealthy:
			unhealthy++
		case production && (!snapshot.Reachable || snapshot.LatestHeight <= 0 || snapshot.ErrorCategory != "" ||
			snapshot.LagFromReference > cfg.StaleLag || cfg.RequireHashes && strings.TrimSpace(snapshot.HeadHash) == ""):
			unhealthy++
		default:
			healthy++
			if snapshot.Selected {
				selectedHealthy++
			}
		}
	}
	total := healthy + degraded + unhealthy + stale
	details := fmt.Sprintf("providers=%d healthy=%d degraded=%d unhealthy=%d stale=%d selected=%d",
		total, healthy, degraded, unhealthy, stale, selected)
	ok := healthy > 0 && unhealthy == 0
	if production {
		// A failed standby should not disable a working route. If the
		// probe selected one, it must be unambiguous and healthy.
		ok = healthy > 0 && (selected == 0 || selected == 1 && selectedHealthy == 1)
	}
	if !ok {
		err = errors.New("no usable provider health evidence for the active route")
	}
	add(prefix+".provider_health", ok, details, err)
}

func v1ReadinessOK(checks []types.V1ReadinessCheck) bool {
	if len(checks) == 0 {
		return false
	}
	for _, check := range checks {
		if !check.OK {
			return false
		}
	}
	return true
}

func v1ProviderEndpoints(chain blockchain.Chain) []string {
	if constants.IsTRONChain(chain.ChainID()) {
		return providerhealth.DefaultTRONEndpoints(chain.Name())
	}
	return chain.RPCs()
}
