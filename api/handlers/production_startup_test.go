package handlers

import (
	"context"
	"strings"
	"testing"

	configuration "core/application/configuration"
	"core/constants"
	"core/services/dbmigrations"
	"core/services/signer"
)

type productionProbe struct {
	fakeV1SignerAdapter
	seen   map[int]bool
	reject int
}

func (f *productionProbe) DeriveAddress(_ context.Context, req signer.DeriveAddressRequest) (signer.DeriveAddressResponse, error) {
	f.seen[req.ChainID] = true
	address := "0x1111111111111111111111111111111111111111"
	switch constants.ChainID(req.ChainID) {
	case constants.Bitcoin:
		address = "1BoatSLRHtKNngkdXEeobR76b53LETtpyT"
	case constants.TRON, constants.TRONTestnet:
		address = "TLa2f6VPqDgRE67v1736s7bJ8Ray5wYjU7"
	case constants.Solana:
		address = "So11111111111111111111111111111111111111112"
	}
	if req.ChainID == f.reject {
		address = ""
	}
	return signer.DeriveAddressResponse{Address: address, KeyReference: req.KeyReference, DerivationPath: req.DerivationPath, SignerMode: "vault"}, nil
}

func TestProductionStartupRejectsIncompleteSettingsBeforeWorkers(t *testing.T) {
	latest, err := dbmigrations.LatestID()
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{"APP_ENV": "production", "GATEWAY_DB_MIGRATION_VERSION": latest, "ALLOW_AUTOMIGRATE_IN_PRODUCTION": "false",
		"METRICS_BEARER_TOKEN": "test-metrics", "PORTAL_JWT_SECRET": "test-portal", "ADMIN_PASSWORD": "configured",
		"MASTER_KEY": "", "SESSION_SECRET": "", "DEALER_SESSION_SECRET": "test-session", "SIGNER_MODE": "vault", "CUSTODY_SIGNER_HMAC_SECRET": ""} {
		t.Setenv(k, v)
	}
	probe := &productionProbe{fakeV1SignerAdapter: fakeV1SignerAdapter{health: signer.AdapterHealth{Ready: true, Mode: "vault"}}, seen: make(map[int]bool), reject: -1}
	defer signer.RegisterCustodyAdapter(probe)()
	if err := ValidateProductionConfiguration(t.Context()); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{"APP_ENV": "development", "SIGNER_MODE": "software", "DEALER_SESSION_SECRET": "", "ADMIN_PASSWORD": "  ", "METRICS_BEARER_TOKEN": "", "ALLOW_AUTOMIGRATE_IN_PRODUCTION": "true", "GATEWAY_DB_MIGRATION_VERSION": "outdated", "PORTAL_JWT_SECRET": "replace-with-32-byte-or-longer-secret-from-secret-manager"} {
		t.Run(k, func(t *testing.T) {
			t.Setenv(k, v)
			if err := ValidateProductionConfiguration(t.Context()); err == nil || !strings.Contains(err.Error(), k) {
				t.Fatalf("missing setting diagnostic for %s: %v", k, err)
			}
		})
	}
	probe.health.Ready = false
	if err := ValidateProductionConfiguration(t.Context()); err == nil {
		t.Fatal("offline signer accepted")
	}
	probe.health.Ready = true
	factory := configuration.NewChainFactory()
	if err := VerifyProductionWalletAccess(t.Context(), factory); err != nil {
		t.Fatal(err)
	}
	if len(probe.seen) != len(constants.AllChainIDs()) {
		t.Fatal("wallet test missed a chain")
	}
	probe.reject = int(constants.Bitcoin)
	if err := VerifyProductionWalletAccess(t.Context(), factory); err == nil || !strings.Contains(err.Error(), "bitcoin") {
		t.Fatalf("missing failed chain diagnostic: %v", err)
	}
}
