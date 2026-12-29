package sweeps

import (
	"testing"
	"time"

	"core/constants"

	"github.com/google/uuid"
)

func TestSweepBatchesRespectChainTokenIdentity(t *testing.T) {
	merchant, reserve := uuid.New(), uuid.New()
	for _, tc := range []struct {
		chain         constants.ChainID
		first, second string
		merge         bool
	}{
		{constants.Solana, "TAbC", "TabC", false},
		{constants.TRON, "TAbC", "TabC", false},
		{constants.TRONTestnet, "TAbC", "TabC", false},
		{constants.Ethereum, "0xAbC", "0xabc", true},
	} {
		t.Run(constants.ChainName(tc.chain), func(t *testing.T) {
			planner := NewPlanner(map[constants.ChainID]ChainCapability{
				tc.chain: {SupportsBatch: true, MaxBatchSize: 5},
			})
			plans, err := planner.Plan([]Candidate{
				testCandidate(merchant, reserve, tc.chain, &tc.first, "100", "policy", time.Now()),
				testCandidate(merchant, reserve, tc.chain, &tc.second, "200", "policy", time.Now()),
			}, Policy{})
			if err != nil {
				t.Fatal(err)
			}
			if tc.merge {
				if len(plans) != 1 || plans[0].Asset != tc.second || plans[0].TotalAmountRaw != "300" {
					t.Fatalf("expected one EVM batch, got %+v", plans)
				}
				return
			}
			if len(plans) != 2 || plans[0].BatchKey == plans[1].BatchKey ||
				plans[0].Asset != tc.first || plans[0].TotalAmountRaw != "100" ||
				plans[1].Asset != tc.second || plans[1].TotalAmountRaw != "200" {
				t.Fatalf("expected separate sweep batches, got %+v", plans)
			}
		})
	}
}
