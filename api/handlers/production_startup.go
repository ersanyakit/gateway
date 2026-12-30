package handlers

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"core/blockchain"
	"core/constants"
	"core/services/signer"
)

// ValidateProductionConfiguration reuses the runtime checks before opening
// the database, starting fund-moving workers or accepting HTTP requests.
// Report setting names only. A bad endpoint can include credentials in errors.
func ValidateProductionConfiguration(ctx context.Context) error {
	if !signer.IsProduction() {
		return errors.New("APP_ENV=production is required")
	}
	var issues []error
	if ok, _, _ := v1MigrationStrategyReadiness(); !ok {
		issues = append(issues, errors.New("disable ALLOW_AUTOMIGRATE_IN_PRODUCTION and verify GATEWAY_DB_MIGRATION_VERSION"))
	}
	if ok, _, _ := v1MetricsAccessReadiness(); !ok {
		issues = append(issues, errors.New("METRICS_BEARER_TOKEN is required"))
	}
	if ok, _, _ := v1PortalJWTReadiness(); !ok {
		issues = append(issues, errors.New("stable portal signing secret is required"))
	}
	if strings.TrimSpace(os.Getenv("DEALER_SESSION_SECRET")) == "" && strings.TrimSpace(os.Getenv("SESSION_SECRET")) == "" && strings.TrimSpace(os.Getenv("MASTER_KEY")) == "" {
		issues = append(issues, errors.New("DEALER_SESSION_SECRET, SESSION_SECRET or MASTER_KEY is required for dashboard sessions"))
	}
	if strings.TrimSpace(os.Getenv("ADMIN_PASSWORD")) == "" {
		issues = append(issues, errors.New("ADMIN_PASSWORD is required"))
	}
	for _, name := range []string{"PORTAL_JWT_SECRET", "DEALER_SESSION_SECRET", "SESSION_SECRET", "MASTER_KEY", "CUSTODY_SIGNER_HMAC_SECRET", "METRICS_BEARER_TOKEN", "ADMIN_PASSWORD"} {
		if strings.TrimSpace(os.Getenv(name)) == "replace-with-32-byte-or-longer-secret-from-secret-manager" {
			issues = append(issues, fmt.Errorf("%s still uses the example value", name))
		}
	}
	if !signer.IsExternalMode(signer.CurrentMode()) {
		issues = append(issues, errors.New("SIGNER_MODE must select external custody"))
	}
	if len(issues) > 0 {
		return errors.Join(issues...)
	}
	if ok, _, _ := signer.ProductionReadinessContext(ctx); !ok {
		return errors.New("external signer unavailable or mode mismatch. Check SIGNER_MODE, CUSTODY_SIGNER_URL, HMAC credentials and signer health")
	}
	return ctx.Err()
}

// VerifyProductionWalletAccess exercises only watch-only derivation. It never
// signs, broadcasts, creates wallets in the database or polls chain history.
func VerifyProductionWalletAccess(ctx context.Context, factory *blockchain.ChainFactory) error {
	if !signer.IsProduction() || factory == nil {
		return errors.New("production chain registry is required")
	}
	var issues []error
	for _, id := range constants.AllChainIDs() {
		if err := ctx.Err(); err != nil {
			return errors.Join(err, errors.Join(issues...))
		}
		chain, err := factory.GetChainByID(id)
		if err != nil {
			return fmt.Errorf("missing production chain %s", constants.ChainName(id))
		}
		if ok, _, err := walletDerivationReadiness(ctx, chain); !ok {
			issues = append(issues, fmt.Errorf("%s: %w", chain.Name(), err))
		}
	}
	return errors.Join(issues...)
}
