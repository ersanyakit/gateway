package handlers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	configuration "core/application/configuration"
	"core/blockchain"
	"core/constants"
	"core/models"
	"core/repositories"
	"core/services/chainresource"
	"core/services/dbmigrations/testdb"
	services "core/services/system"
	"core/types"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
)

// Replace wallet derivation and broadcasting at the chain boundary. No
// private keys, signers or external providers are used by these tests.
type simulatedWithdrawalChain struct {
	blockchain.Chain
	from, token, amount, to string
}

func (c *simulatedWithdrawalChain) CreateHDWallet(ctx context.Context, account, index int) (*blockchain.WalletDetails, error) {
	if account != 1 || index != 0 || !chainresource.HasDatabaseReservation(ctx) {
		return nil, fmt.Errorf("expected reserved wallet 1/0, got %d/%d", account, index)
	}
	return &blockchain.WalletDetails{Address: c.from}, nil
}

func (c *simulatedWithdrawalChain) Withdraw(ctx context.Context, wallet blockchain.WalletDetails, amount, to string) (*blockchain.TransactionResult, error) {
	return c.WithdrawToken(ctx, wallet, "", amount, to)
}

func (c *simulatedWithdrawalChain) WithdrawToken(ctx context.Context, wallet blockchain.WalletDetails, token, amount, to string) (*blockchain.TransactionResult, error) {
	if wallet.Address != c.from || token != c.token || amount != c.amount || to != c.to {
		return nil, fmt.Errorf("unexpected transfer from %q to %q of %s token %q", wallet.Address, to, amount, token)
	}
	return &blockchain.TransactionResult{TxHash: "local-broadcast"}, nil
}

func withdrawalTestAddresses(id constants.ChainID) (string, string) {
	switch id {
	case constants.Bitcoin:
		return "1BoatSLRHtKNngkdXEeobR76b53LETtpyT", "1BitcoinEaterAddressDontSendf59kuE"
	case constants.Solana:
		return "So11111111111111111111111111111111111111112", "TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA"
	case constants.TRON, constants.TRONTestnet:
		return "TLa2f6VPqDgRE67v1736s7bJ8Ray5wYjU7", "TJRabPrwbZy45sbavfcjinPJC18kjpRTv8"
	default:
		return "0x" + strings.Repeat("11", 20), "0x" + strings.Repeat("22", 20)
	}
}

func TestMerchantWithdrawalForRegisteredAssets(t *testing.T) {
	t.Setenv("DEALER_SESSION_SECRET", "test-withdrawal-session")
	db := testdb.Open(t)
	if err := db.AutoMigrate(&models.Merchant{}, &models.Domain{}, &models.Wallet{}, &models.WithdrawalRequest{},
		&models.LedgerEntry{}, &models.LedgerBalanceProjection{}, &models.OutboundTransaction{}, &models.MoneyEventOutbox{}); err != nil {
		t.Fatal(err)
	}
	factory, registry := configuration.NewChainFactory(), configuration.NewAssetRegistry()
	for _, item := range registry.ListAll() {
		id, slug := item.GetChainID(), constants.ChainName(item.GetChainID())
		t.Run(slug+"/"+item.GetSymbol(), func(t *testing.T) {
			check := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			ctx := t.Context()
			tx := db.Begin()
			check(tx.Error)
			defer tx.Rollback()
			merchants := repositories.NewMerchantRepo(tx, nil)
			domains := repositories.NewDomainRepo(merchants)
			deps := DealerDeps{
				MerchantService: services.NewMerchantService(merchants), WalletRepo: repositories.NewWalletRepo(domains),
				LedgerRepo: repositories.NewLedgerRepo(tx), WithdrawalRepo: repositories.NewWithdrawalRequestRepo(tx),
				OutboundRepo: repositories.NewOutboundTransactionRepo(tx), AssetRegistry: registry,
			}
			merchant, domain := uuid.New(), uuid.New()
			check(tx.Create(&models.Merchant{ID: merchant, Name: "Store", Email: "shop@example.test", IsActive: true}).Error)
			check(tx.Create(&models.Domain{ID: domain, MerchantID: merchant, DomainURL: "_reserve_", HDAccountID: 1, APIKey: uuid.NewString()}).Error)
			from, to := withdrawalTestAddresses(id)
			wallet := models.Wallet{
				ID: uuid.New(), MerchantID: merchant, DomainID: domain, HDAccountID: 1,
				BitcoinAddress: from, EthereumAddress: from, AvalancheAddress: from, BinanceAddress: from, BaseAddress: from,
				ArbitrumAddress: from, UnichainAddress: from, TronAddress: from, SolanaAddress: from, ChilizAddress: from, ChilizSpicyAddress: from,
			}
			check(tx.Create(&wallet).Error)
			amount := "1" + strings.Repeat("0", int(item.GetDecimals()))
			deposit := models.Transaction{
				ID: uuid.New(), MerchantID: &merchant, DomainID: &domain, WalletID: &wallet.ID, UniqueHash: uuid.NewString(),
				ChainID: id, Symbol: item.GetSymbol(), Decimals: item.GetDecimals(), Amount: amount, Hash: uuid.NewString(),
				Status: models.TransactionStatusConfirmed, Confirmations: 12,
			}
			token := ""
			if !item.IsNative() {
				token = item.GetIdentifier()
				deposit.Token = &token
			}
			check(deps.LedgerRepo.PostStandaloneDepositAvailable(ctx, deposit))
			rows, err := deps.LedgerRepo.DomainBalances(ctx, merchant, domain)
			check(err)
			balances := dealerLedgerBalanceViews(rows, registry)
			options, available := dealerWithdrawalAssetViews(balances, registry), dealerWithdrawalBalanceRows(balances, registry)
			if len(options) != 1 || len(available) != 1 || options[0].AssetKey != available[0].AssetKey ||
				options[0].Token != token || options[0].Symbol != item.GetSymbol() || available[0].AvailableRaw != amount {
				t.Fatalf("wrong form option or balance: %+v %+v", options, available)
			}
			app := fiber.New()
			app.Post("/withdraw", HandleDealerWithdrawalCreate(deps))
			walletID := wallet.ID.String()
			post := func(asset, destination, quantity, expected string) {
				t.Helper()
				form := url.Values{"wallet_id": {walletID}, "asset": {asset}, "amount": {quantity}, "to_address": {destination}}
				req := httptest.NewRequest(http.MethodPost, "/withdraw", strings.NewReader(form.Encode()))
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				req.AddCookie(&http.Cookie{Name: dealerSessionCookie, Value: signedDealerSessionValue(merchant.String())})
				resp, err := app.Test(req, fiber.TestConfig{Timeout: 10 * time.Second})
				check(err)
				defer resp.Body.Close()
				for _, cookie := range resp.Cookies() {
					if cookie.Name == expected {
						return
					}
				}
				t.Fatalf("form did not set %s: status=%d, cookies=%v", expected, resp.StatusCode, resp.Cookies())
			}
			post(options[0].Value+"-unknown", to, "1", flashErrorCookie)
			post(options[0].Value, "invalid", "1", flashErrorCookie)
			post(options[0].Value, to, "1."+strings.Repeat("0", int(item.GetDecimals()))+"1", flashErrorCookie)
			post(options[0].Value, to, options[0].AvailableInput, flashSuccessCookie)
			var requests []models.WithdrawalRequest
			check(tx.Find(&requests).Error)
			if len(requests) != 1 || requests[0].Status != models.WithdrawalStatusPending || requests[0].AmountRaw != amount {
				t.Fatalf("expected a single pending withdrawal of %s, got %+v", amount, requests)
			}
			request, outbound, err := deps.WithdrawalRepo.ApproveForOutbound(ctx, requests[0].ID, "admin@example.test", deps.LedgerRepo, deps.OutboundRepo)
			check(err)
			if request.Status != models.WithdrawalStatusProcessing || outbound.ChainID != id || outbound.ChainName != slug ||
				outbound.Symbol != item.GetSymbol() || outbound.Decimals != item.GetDecimals() || outbound.WalletID != wallet.ID {
				t.Fatalf("incorrect outbound intent: %+v", outbound)
			}
			chain, err := factory.GetChain(outbound.ChainName)
			check(err)
			if chain.ChainID() != id {
				t.Fatalf("chain %s routed to %d", slug, chain.ChainID())
			}
			offline := blockchain.NewChainFactory()
			check(offline.RegisterChain(slug, &simulatedWithdrawalChain{chain, from, token, amount, to}))
			params := types.TransferParams{Context: ctx, WalletID: &walletID, Chain: &outbound.ChainName, Token: outbound.Token, ToAddress: &outbound.ToAddress, AmountRaw: &outbound.AmountRaw}
			check(params.ValidateWithdraw())
			result, err := ExecuteReservedWalletTransfer(deps.WalletRepo, offline, params, false)
			check(err)
			if result == nil || result.TxHash != "local-broadcast" {
				t.Fatalf("missing simulated broadcast: %+v", result)
			}
		})
	}
}
