package handlers

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"core/constants"
	"core/models"
	"core/repositories"
	services "core/services/system"

	"github.com/gofiber/fiber/v3"
	fiberhtml "github.com/gofiber/template/html/v3"
)

func TestMerchantCanceledPaymentHistory(t *testing.T) {
	f := newHistoryFixture(t)
	t.Setenv("DEALER_SESSION_SECRET", "payment-history-test")
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(f.db.AutoMigrate(&models.Product{}, &models.Transaction{}))
	merchantID := f.wallet.MerchantID
	merchants := repositories.NewMerchantRepo(f.db, nil)
	deps := DealerDeps{
		MerchantService: services.NewMerchantService(merchants),
		DomainService:   services.NewDomainService(f.deps.DomainRepo),
		ProductRepo:     repositories.NewProductRepo(f.db),
		PaymentRepo:     f.deps.PaymentRepo,
		TransactionRepo: repositories.NewTransactionRepo(f.db),
	}
	product := models.Product{MerchantID: merchantID, DomainID: f.wallet.DomainID, Name: "Workshop", Amount: "12.00", Currency: "USD"}
	check(deps.ProductRepo.Create(t.Context(), &product))
	productID := product.ID.String()
	snapshot, err := models.MarshalPaymentProductSnapshot(product)
	check(err)
	chain := constants.Ethereum
	for _, token := range []string{"first", "second", "open", "direct"} {
		session := models.PaymentSession{SessionToken: token, ProductID: productID, SelectedChainID: &chain, SelectedSymbol: "ETH", Status: models.PaymentStatusAwaitingPayment}
		if token != "direct" {
			session.ProductSnapshot = snapshot
		}
		if token == "first" {
			session.CheckoutIP, session.CheckoutCountryCode = "88.224.0.1", "TR"
		}
		if token == "open" {
			until := time.Now().Add(time.Hour)
			session.CheckoutPendingUntil = &until
			session.CheckoutPendingTransfers = []models.CheckoutPendingTransfer{{TxHash: "test-pending-hash", AmountRaw: "123", ConfirmationsRequired: 12}}
		}
		f.seed(t, session)
		if token != "open" {
			_, changed, err := deps.PaymentRepo.Cancel(t.Context(), token)
			check(err)
			if !changed {
				t.Fatalf("cancel %s did not change the checkout", token)
			}
		}
	}
	app := fiber.New(fiber.Config{Views: fiberhtml.New("../../views", ".html")})
	app.Get("/merchant/dashboard/:section/:subsection", HandleDealerDashboard(deps))
	get := func(path string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Merchant-Navigation", "partial")
		req.AddCookie(&http.Cookie{Name: dealerSessionCookie, Value: signedDealerSessionValue(merchantID.String())})
		resp, err := app.Test(req)
		check(err)
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		check(err)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s returned %d", path, resp.StatusCode)
		}
		return string(body)
	}
	require := func(body string, values ...string) {
		t.Helper()
		for _, value := range values {
			if !strings.Contains(body, value) {
				t.Errorf("payment history missing %q", value)
			}
		}
	}
	payments := get(merchantDashboardActivityPaymentsURL)
	for _, status := range []string{"underpaid", "overpaid", "partial_paid", "awaiting_payment", "canceled", "expired", "pending", "failed", "paid"} {
		require(payments, `href="`+merchantDashboardActivityPaymentsURL+"?status="+status+`"`)
	}
	require(payments, `İptal <span>3</span>`, `title="canceled"`, `title="Workshop"`, "Ağ onayı bekleniyor")
	if strings.Contains(payments, "test-pending-hash") {
		t.Fatal("unconfirmed transaction leaked into payment history")
	}
	require(get(merchantDashboardActivityDepositsURL), `İptal edilen ödemeler (3)`, `0–0 / 0 transfer`)
	require(get(merchantDashboardProductsURL), `href="`+merchantDashboardActivityPaymentsURL+"?product_id="+productID+`"`)
	require(get(merchantDashboardLinksURL+"?status=canceled&limit=1"), `?status=canceled&amp;page=2&amp;limit=1`)
	scope := merchantDashboardActivityPaymentsURL + "?product_id=" + productID
	require(get(scope+"&status=canceled"), "88.224.0.1", "/static/icons/flags/tr.svg", "Türkiye", "IP —")
	body := get(scope + "&status=canceled&limit=1")
	require(body, `İptal <span>2</span>`, `Ödeme bekliyor <span>1</span>`, `Ödemeler <span data-merchant-live>4</span>`,
		`href="`+scope+`"`, scope+`&amp;status=canceled&amp;page=2&amp;limit=1`, `1–1 / 2 ödeme`)
	if strings.Contains(body, "/checkout/direct") || strings.Contains(body, "/checkout/open") || strings.Count(body, `title="canceled"`) != 1 {
		t.Fatal("product or status filter was lost")
	}
}
