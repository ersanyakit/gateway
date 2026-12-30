package handlers

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	configuration "core/application/configuration"
	"core/constants"
	"core/models"
	"core/repositories"
	"core/services/dbmigrations/testdb"
	services "core/services/system"

	"github.com/gofiber/fiber/v3"
	fiberhtml "github.com/gofiber/template/html/v3"
	"github.com/google/uuid"
)

func TestDealerWithdrawalReserveUsesSelectedDomainBalance(t *testing.T) {
	t.Setenv("DEALER_SESSION_SECRET", "local-test-secret")
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db := testdb.Open(t)
	check(db.AutoMigrate(&models.Merchant{}, &models.Domain{}, &models.Wallet{}, &models.WithdrawalRequest{},
		&models.LedgerEntry{}, &models.LedgerBalanceProjection{}, &models.OutboundTransaction{}, &models.MoneyEventOutbox{}))
	merchants := repositories.NewMerchantRepo(db, nil)
	domains := repositories.NewDomainRepo(merchants)
	deps := DealerDeps{
		MerchantService: services.NewMerchantService(merchants), DomainService: services.NewDomainService(domains),
		WalletRepo: repositories.NewWalletRepo(domains), LedgerRepo: repositories.NewLedgerRepo(db),
		WithdrawalRepo: repositories.NewWithdrawalRequestRepo(db), OutboundRepo: repositories.NewOutboundTransactionRepo(db),
		MoneyEventOutboxRepo: repositories.NewMoneyEventOutboxRepo(db), WebhookDeliveryRepo: repositories.NewWebhookDeliveryRepo(db),
		AssetRegistry: configuration.NewAssetRegistry(),
	}
	merchant, other := uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{merchant, other} {
		check(db.Create(&models.Merchant{ID: id, Name: "Shop", Email: id.String() + "@example.test", IsActive: true}).Error)
	}
	// Each payment is credited to its own domain, separately from the system reserve.
	fund := func(owner uuid.UUID, name string, account, index uint32, amount string) models.Wallet {
		t.Helper()
		domain := models.Domain{ID: uuid.New(), DomainURL: name, MerchantID: owner, HDAccountID: account, APIKey: uuid.NewString()}
		check(db.Create(&domain).Error)
		addr := uuid.NewString()
		wallet := models.Wallet{
			ID: uuid.New(), MerchantID: owner, DomainID: domain.ID, HDAccountID: account, HDAddressId: index,
			BitcoinAddress: addr, EthereumAddress: addr, AvalancheAddress: addr, BinanceAddress: addr, BaseAddress: addr,
			ArbitrumAddress: addr, UnichainAddress: addr, TronAddress: addr, SolanaAddress: addr, ChilizAddress: addr,
		}
		check(db.Create(&wallet).Error)
		tx := models.Transaction{
			ID: uuid.New(), MerchantID: &owner, DomainID: &domain.ID, WalletID: &wallet.ID, UniqueHash: uuid.NewString(),
			ChainID: constants.Ethereum, Symbol: "ETH", Decimals: 18, Amount: amount, Hash: uuid.NewString(),
		}
		check(deps.LedgerRepo.CreateDepositPending(ctx, tx))
		check(deps.LedgerRepo.PostDepositAvailable(ctx, models.PaymentSession{ID: uuid.New()}, tx))
		return wallet
	}
	reserve := fund(merchant, "_reserve_", 1, 0, "1000000000000000000")
	shop := fund(merchant, "shop.example.test", 2, 1, "2000000000000000000")
	legacy := fund(merchant, "legacy.example.test", 3, 0, "3000000000000000000")
	foreign := fund(other, "foreign.example.test", 4, 0, "4000000000000000000")
	reserveKey := reserve.ID.String()
	shopKey := reserveKey + "|" + shop.DomainID.String()

	app := fiber.New(fiber.Config{Views: fiberhtml.New("../../views", ".html")})
	app.Get("/merchant/dashboard/:section", HandleDealerDashboard(deps))
	app.Post("/merchant/withdrawals", HandleDealerWithdrawalCreate(deps))
	app.Post("/merchant/withdrawals/validate-address", HandleDealerWithdrawalAddress(deps))
	request := func(req *http.Request) *http.Response {
		t.Helper()
		req.AddCookie(&http.Cookie{Name: dealerSessionCookie, Value: signedDealerSessionValue(merchant.String())})
		resp, err := app.Test(req)
		check(err)
		t.Cleanup(func() { resp.Body.Close() })
		return resp
	}
	resp := request(httptest.NewRequest(http.MethodGet, merchantDashboardWithdrawalsURL, nil))
	page, err := io.ReadAll(resp.Body)
	check(err)
	body := string(page)
	if resp.StatusCode != http.StatusOK || strings.Contains(body, foreign.DomainID.String()) || strings.Contains(body, foreign.ID.String()) {
		t.Fatalf("unexpected withdrawals page or foreign scope visible, status=%d", resp.StatusCode)
	}
	for key, raw := range map[string]string{
		reserveKey: "1000000000000000000", shopKey: "2000000000000000000", legacy.ID.String(): "3000000000000000000",
	} {
		_, rest, found := strings.Cut(body, `data-wallet-id="`+key+`"`)
		row, _, _ := strings.Cut(rest, ">")
		if !strings.Contains(body, `<option value="`+key+`"`) || !found || !strings.Contains(row, `data-available-raw="`+raw+`"`) {
			t.Fatalf("missing option or incorrect balance for %s: %s", key, row)
		}
	}

	native, _ := deps.AssetRegistry.GetNative(constants.Ethereum)
	validate := func(address string) *http.Request {
		form := url.Values{
			"asset": {fmt.Sprintf("%d|%s", constants.Ethereum, native.GetIdentifier())}, "to_address": {address},
		}
		req := httptest.NewRequest(http.MethodPost, "/merchant/withdrawals/validate-address", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return req
	}
	unauthenticated, err := app.Test(validate("invalid"))
	check(err)
	unauthenticated.Body.Close()
	if unauthenticated.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous address check returned %d", unauthenticated.StatusCode)
	}
	for address, valid := range map[string]bool{"invalid": false, "0x1111111111111111111111111111111111111111": true} {
		result := request(validate(address))
		payload, err := io.ReadAll(result.Body)
		check(err)
		if result.StatusCode != http.StatusOK || string(payload) != fmt.Sprintf(`{"valid":%t}`, valid) {
			t.Fatalf("address check returned %d, %s", result.StatusCode, payload)
		}
	}
	post := func(key, amount, wantFlash string) string {
		t.Helper()
		form := url.Values{
			"wallet_id": {key}, "asset": {fmt.Sprintf("%d|%s", constants.Ethereum, native.GetIdentifier())},
			"amount": {amount}, "to_address": {"0x1111111111111111111111111111111111111111"},
		}
		req := httptest.NewRequest(http.MethodPost, "/merchant/withdrawals", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp := request(req)
		for _, cookie := range resp.Cookies() {
			if cookie.Name == wantFlash && resp.Header.Get("Location") == merchantDashboardWithdrawalsURL {
				return flashCookieValue(cookie.Value)
			}
		}
		t.Fatalf("source %s, amount %s: expected %s, got %v", key, amount, wantFlash, resp.Cookies())
		return ""
	}
	invalid := post(reserveKey+"|", "1", flashErrorCookie)
	for _, key := range []string{shopKey + "|extra", reserveKey + "|" + foreign.DomainID.String(), legacy.ID.String() + "|" + shop.DomainID.String()} {
		if got := post(key, "1", flashErrorCookie); got != invalid {
			t.Fatalf("invalid scope %s did not fail the same ownership check: %s", key, got)
		}
	}
	post(shop.ID.String(), "1", flashErrorCookie)
	post(foreign.ID.String(), "1", flashErrorCookie)
	if got := post(shopKey, "2.1", flashErrorCookie); got == invalid {
		t.Fatalf("valid source rejected before balance check: %s", got)
	}
	post(reserveKey, "1.1", flashErrorCookie)
	post(shopKey, "1.5", flashSuccessCookie)
	updated, err := io.ReadAll(request(httptest.NewRequest(http.MethodGet, merchantDashboardWithdrawalsURL, nil)).Body)
	check(err)
	_, rest, _ := strings.Cut(string(updated), `data-wallet-id="`+shopKey+`"`)
	row, _, _ := strings.Cut(rest, ">")
	if !strings.Contains(row, `data-locked="1.5"`) || !strings.Contains(row, `data-available-raw="500000000000000000"`) {
		t.Fatalf("withdrawal form lost the scoped hold: %s", row)
	}

	var payouts []models.WithdrawalRequest
	check(db.Find(&payouts).Error)
	if len(payouts) != 1 || payouts[0].WalletID != reserve.ID || payouts[0].DomainID == nil || *payouts[0].DomainID != shop.DomainID {
		t.Fatalf("unexpected withdrawal scopes: %+v", payouts)
	}
	payout := payouts[0]
	event, err := deps.MoneyEventOutboxRepo.FindByEventID(ctx, payout.ID.String()+":"+constants.WebhookEventPayoutRequestedV1)
	check(err)
	if event.DomainID != shop.DomainID || event.MerchantID != merchant {
		t.Fatal("payout webhook routed to the wrong domain")
	}
	_, outbound, err := deps.WithdrawalRepo.ApproveForOutbound(ctx, payout.ID, "admin@example.test", deps.LedgerRepo, deps.OutboundRepo)
	check(err)
	if outbound.WalletID != reserve.ID || outbound.DomainID == nil || *outbound.DomainID != shop.DomainID {
		t.Fatal("approval lost the selected ledger domain or reserve wallet")
	}
	post(shopKey, "0.6", flashErrorCookie)
	post(reserveKey, "1", flashSuccessCookie)
	post(legacy.ID.String(), "3", flashSuccessCookie)
}
