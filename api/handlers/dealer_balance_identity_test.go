package handlers

import (
	"testing"

	"core/asset"
	"core/constants"
	"core/models"
	"core/repositories"

	"github.com/google/uuid"
)

func TestDealerBalancesKeepDistinctSolanaMints(t *testing.T) {
	registry := asset.NewRegistry()
	first, second := "TAbC", "TabC"
	walletID := uuid.New()
	for _, mint := range []string{first, second} {
		registry.Register(asset.NewSPL(constants.Solana, mint, "USD", "USD", 6))
	}
	row := func(token *string, account, raw string) repositories.LedgerBalanceRow {
		return repositories.LedgerBalanceRow{WalletID: &walletID, ChainID: int64(constants.Solana),
			Token: token, Symbol: "USD", Decimals: 6, Account: account, BalanceRaw: raw}
	}
	rows := []repositories.LedgerBalanceRow{
		row(&first, models.LedgerAccountMerchantAvailable, "100"),
		row(&second, models.LedgerAccountMerchantAvailable, "200"),
		row(&second, models.LedgerAccountSweepTransit, "50"),
	}
	wallet := dealerWalletBalanceRows(rows, registry)[walletID]
	if len(wallet) != 2 || wallet[0].AssetKey == wallet[1].AssetKey ||
		wallet[0].Token != first || wallet[0].AvailableRaw != "100" || wallet[0].LockedRaw != "0" ||
		wallet[1].Token != second || wallet[1].AvailableRaw != "200" || wallet[1].LockedRaw != "50" {
		t.Fatalf("wallet balances: %+v", wallet)
	}
	vault := dealerVaultNetworkBalanceViews(rows, registry)
	if len(vault) != 2 || vault[0].Token != first || vault[0].VaultRaw != "100" ||
		vault[1].Token != second || vault[1].VaultRaw != "250" {
		t.Fatalf("vault balances: %+v", vault)
	}
	balances := dealerAllBalanceViews(registry, dealerLedgerBalanceViews(rows, registry))
	if len(balances) != 2 || balances[0].AmountRaw != "100" || balances[1].AmountRaw != "200" {
		t.Fatalf("registry balances: %+v", balances)
	}
	options := dealerWithdrawalAssetViews(balances, registry)
	if len(options) != 2 || options[0].AssetKey == options[1].AssetKey {
		t.Fatalf("withdrawal options: %+v", options)
	}
}

func TestDealerTRONRejectsCaseMismatchWithoutSymbolFallback(t *testing.T) {
	registry := asset.NewRegistry()
	chainID := constants.TRON
	registry.Register(asset.NewTRC20(chainID, "TAbC", "USD", "USD", 6))
	other := "TabC"
	balances := []DealerBalanceView{{Chain: "TRON", Token: other, Symbol: "USD", AmountRaw: "100"}}
	if len(dealerWithdrawalBalanceRows(balances, registry)) != 0 || len(dealerWithdrawalAssetViews(balances, registry)) != 0 {
		t.Fatal("wrong contract offered for withdrawal")
	}
	if _, err := adminPaymentSessionAsset(registry, models.PaymentSession{
		SelectedChainID: &chainID, SelectedToken: &other, SelectedSymbol: "USD",
	}); err == nil {
		t.Fatal("wrong contract resolved via matching symbol")
	}
	if _, ok := adminBalanceResultForAddress([]models.BalanceResult{{Address: "TAbC"}}, other); ok {
		t.Fatal("used the balance of a different address")
	}
}

func TestDealerBalanceKeysStillFoldEVMCase(t *testing.T) {
	for _, chain := range []constants.ChainID{constants.Ethereum, constants.Base, constants.Binance, constants.ChilizSpicy} {
		label := chainLabel(chain)
		if dealerAssetKey(chain, " 0xAbC ") != dealerAssetKey(chain, "0xabc") ||
			balanceKey(label, "USD", "0xAbC") != balanceKey(label, "usd", "0xabc") {
			t.Errorf("%s EVM identifiers must match", label)
		}
	}
}
