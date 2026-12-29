package handlers

import (
	"errors"
	"os"
	"strings"
	"testing"

	"core/models"
	"core/repositories"
	"core/services/dbmigrations/testdb"
)

func TestOutboundWhitelistEnvironmentMatchesByNetwork(t *testing.T) {
	clearOutboundPolicyTestEnv(t)
	t.Setenv("OUTBOUND_ADDRESS_WHITELIST_REQUIRED", "true")
	for _, tc := range []struct {
		chain, address string
		foldCase       bool
	}{
		{"ethereum", "0xMixedCase", true},
		{"chiliz-spicy", "0xMixedCase", true},
		{"tron", "TGcDAbcDEF", false},
		{"tron-testnet", "TAbcDEf", false},
		{"solana", "GAbcDEfg", false},
		{"bitcoin", "1AbcDEfg", false},
		{"unknown", "AbcDEfg", false},
	} {
		t.Run(tc.chain, func(t *testing.T) {
			t.Setenv("OUTBOUND_ADDRESS_WHITELIST", "other;"+tc.address)
			check := outboundPolicyTestCheck()
			check.Chain, check.ToAddress = tc.chain, " "+tc.address+" "
			if err := enforceOutboundPolicy(t.Context(), outboundPolicyRepos{}, check); err != nil {
				t.Fatalf("exact address rejected: %v", err)
			}
			check.ToAddress = strings.ToLower(tc.address)
			err := enforceOutboundPolicy(t.Context(), outboundPolicyRepos{}, check)
			if tc.foldCase && err != nil || !tc.foldCase && !errors.Is(err, errOutboundPolicyRejected) {
				t.Fatalf("changed address case: %v", err)
			}
		})
	}
}

func TestOutboundWhitelistStoredAndEnvironmentOnlyDeferNewRefund(t *testing.T) {
	clearOutboundPolicyTestEnv(t)
	db := testdb.Open(t, os.Getenv("TEST_DATABASE_URL"))
	if err := db.AutoMigrate(&models.OutboundPolicySetting{}, &models.OutboundAddressWhitelist{}); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	repo := repositories.NewOutboundPolicyRepo(db)
	if _, err := repo.Upsert(ctx, repositories.OutboundPolicyUpdate{WhitelistRequired: true}); err != nil {
		t.Fatal(err)
	}
	const address = "TAbcDEfg"
	if _, err := repo.AddWhitelist(ctx, repositories.OutboundWhitelistCreate{Address: address}); err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{"stored", "environment"} {
		t.Run(source, func(t *testing.T) {
			repos := outboundPolicyRepos{PolicyRepo: repo}
			if source == "environment" {
				repos.PolicyRepo = nil
				t.Setenv("OUTBOUND_ADDRESS_WHITELIST_REQUIRED", "true")
				t.Setenv("OUTBOUND_ADDRESS_WHITELIST_TRON", address)
			}
			check := outboundPolicyTestCheck()
			check.Chain = "tron"
			for _, tc := range []struct {
				resource, destination string
				approval, allowed     bool
			}{
				{"payout", " ", false, false},
				{"payout", address, false, true},
				{"payout", "TAbcDefg", false, false},
				{"refund", " ", false, true},
				{"refund", " ", true, false},
				{"refund", "TAbcDefg", true, false},
				{"refund", address, true, true},
			} {
				check.ResourceType, check.ToAddress, check.CurrentAlreadyRecorded = tc.resource, tc.destination, tc.approval
				err := enforceOutboundPolicy(ctx, repos, check)
				if tc.allowed && err != nil || !tc.allowed && !errors.Is(err, errOutboundPolicyRejected) {
					t.Fatalf("%+v: %v", tc, err)
				}
			}
		})
	}
}
