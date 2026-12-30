package handlers

import (
	"context"
	"testing"

	"core/asset"
	"core/constants"
	"core/services/signer"
	requesttypes "core/types"
)

func TestTransferContextWithSignerAuditPropagatesActorAndCorrelation(t *testing.T) {
	ctx := transferContextWithSignerAudit(context.Background(), requesttypes.TransferParams{
		ActorID:       " admin@example.com ",
		JobID:         " payout-job-1 ",
		CorrelationID: " request-123:withdrawal-456 ",
	})

	audit := signer.AuditContextFrom(ctx)
	if audit.ActorID != "admin@example.com" {
		t.Fatalf("ActorID = %q, want admin@example.com", audit.ActorID)
	}
	if audit.JobID != "payout-job-1" {
		t.Fatalf("JobID = %q, want payout-job-1", audit.JobID)
	}
	if audit.CorrelationID != "request-123:withdrawal-456" {
		t.Fatalf("CorrelationID = %q, want request-123:withdrawal-456", audit.CorrelationID)
	}
}

func TestWithdrawalDestinationByChain(t *testing.T) {
	for _, id := range constants.AllChainIDs() {
		slug := constants.ChainName(id)
		good, bad := "0x1234567890123456789012345678901234567890", "0x0000000000000000000000000000000000000000"
		switch id {
		case constants.Bitcoin:
			good, bad = "1BoatSLRHtKNngkdXEeobR76b53LETtpyT", "1BoatSLRHtKNngkdXEeobR76b53LETtpyU"
		case constants.Solana:
			good, bad = "So11111111111111111111111111111111111111112", "11111111111111111111111111111111"
		case constants.TRON, constants.TRONTestnet:
			good, bad = "TXLAQ63Xg1NAzckPwKHvzw7CSEmLMEqcdj", "T9yD14Nj9j7xAB4dbGeiX9h8unkKHxuWwb"
		}
		if !validWithdrawalDestination(slug, good) || validWithdrawalDestination(slug, bad) || validWithdrawalDestination(slug, "invalid") {
			t.Errorf("wrong destination validation on %s", slug)
		}
	}
	if validWithdrawalDestination("unknown", "0x1234567890123456789012345678901234567890") {
		t.Fatal("unknown chain allowed")
	}
}

func TestWithdrawalAssetRequiresConsistentIdentifier(t *testing.T) {
	registry := asset.NewRegistry()
	contract := "0x1111111111111111111111111111111111111111"
	registry.Register(asset.NewERC20(constants.Ethereum, contract, "USDC", "USD Coin", 6))
	if _, _, _, _, err := resolveWithdrawalAsset(registry, "eth", "USDT", contract); err == nil {
		t.Fatal("accepted a different token than the requested symbol")
	}
	if _, _, _, _, err := resolveWithdrawalAsset(nil, "eth", "USDC", contract); err == nil {
		t.Fatal("accepted an asset without verifying decimals")
	}
	chain, token, symbol, decimals, err := resolveWithdrawalAsset(registry, "eth", "usdc", contract)
	if err != nil || chain != "ethereum" || token == nil || *token != contract || symbol != "USDC" || decimals != 6 {
		t.Fatalf("asset resolution failed: %v %s %v %s %d", err, chain, token, symbol, decimals)
	}
}
