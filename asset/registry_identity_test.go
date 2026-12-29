package asset

import (
	"testing"

	"core/constants"
)

func TestRegistryPreservesCaseSensitiveContractIdentity(t *testing.T) {
	for _, chainID := range []constants.ChainID{constants.TRON, constants.TRONTestnet, constants.Solana} {
		t.Run(constants.ChainName(chainID), func(t *testing.T) {
			registry := NewRegistry()
			token := func(id string) Asset {
				if chainID == constants.Solana {
					return NewSPL(chainID, id, "USD", "USD", 6)
				}
				return NewTRC20(chainID, id, "USD", "USD", 6)
			}
			first, second := token("TAbC"), token("TabC")
			registry.Register(first)
			if registry.Exists(chainID, second.GetIdentifier()) {
				t.Fatal("looked up a different token by case")
			}
			registry.Register(second)
			for _, want := range []Asset{first, second} {
				got, ok := registry.Get(chainID, " "+want.GetIdentifier()+" ")
				if !ok || got != want {
					t.Fatalf("wrong token for %s", want.GetIdentifier())
				}
			}
			if list := registry.ListByChain(chainID); len(list) != 2 || list[0] != first || list[1] != second {
				t.Fatal("case-sensitive tokens were not retained in stable order")
			}
		})
	}
}

func TestRegistryNativeSymbolLookupRemainsCaseInsensitive(t *testing.T) {
	registry := NewRegistry()
	registry.Register(NewSOL(constants.Solana))
	if !registry.Exists(constants.Solana, " sol ") {
		t.Fatal("native SOL symbol must remain case insensitive")
	}
}
