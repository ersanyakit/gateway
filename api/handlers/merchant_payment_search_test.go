package handlers

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"core/models"
	"core/repositories"
	services "core/services/system"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
)

type paymentSearchView struct{ data DealerPageData }

func (*paymentSearchView) Load() error { return nil }
func (v *paymentSearchView) Render(_ io.Writer, _ string, binding any, _ ...string) error {
	v.data = binding.(DealerPageData)
	return nil
}

func TestMerchantPaymentSearch(t *testing.T) {
	f := newHistoryFixture(t)
	t.Setenv("DEALER_SESSION_SECRET", "merchant-search-test")
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(f.db.AutoMigrate(&models.Product{}, &models.Transaction{}))
	deps := DealerDeps{
		MerchantService: services.NewMerchantService(repositories.NewMerchantRepo(f.db, nil)),
		DomainService:   services.NewDomainService(f.deps.DomainRepo),
		ProductRepo:     repositories.NewProductRepo(f.db),
		PaymentRepo:     f.deps.PaymentRepo,
		TransactionRepo: repositories.NewTransactionRepo(f.db),
	}
	product := models.Product{MerchantID: f.wallet.MerchantID, DomainID: f.wallet.DomainID,
		Name: "Özel workshop", Description: "ignore-description", Amount: "12.00", Currency: "USD"}
	check(deps.ProductRepo.Create(t.Context(), &product))
	snapshot, err := models.MarshalPaymentProductSnapshot(product)
	check(err)
	productID := product.ID.String()
	const customer = "Buyer & Co+"
	for i, token := range []string{"old", "new", "pending", "direct"} {
		row := models.PaymentSession{SessionToken: token, OrderID: "order-" + token, UserID: customer,
			ProductID: productID, ProductSnapshot: snapshot, Status: models.PaymentStatusCanceled,
			CreatedAt: time.Now().Add(time.Duration(i-5) * time.Hour)}
		switch token {
		case "old":
			row.CheckoutIP, row.CheckoutCountryCode = "88.224.0.1", "TR"
		case "new":
			row.OrderID = "sale!_%"
		case "pending":
			row.Status = models.PaymentStatusPending
		case "direct":
			row.ProductSnapshot = ""
		}
		f.seed(t, row)
	}
	view := new(paymentSearchView)
	app := fiber.New(fiber.Config{Views: view})
	app.Get("/merchant/dashboard/:section/:subsection", HandleDealerDashboard(deps))
	get := func(path string) DealerPageData {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Merchant-Navigation", "partial")
		req.AddCookie(&http.Cookie{Name: dealerSessionCookie, Value: signedDealerSessionValue(f.wallet.MerchantID.String())})
		resp, err := app.Test(req)
		check(err)
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("GET %s: %d", path, resp.StatusCode)
		}
		return view.data
	}
	base := merchantDashboardActivityPaymentsURL
	for query, want := range map[string]int{
		"ORDER-OLD": 1, "buyer": 4, "workShop": 3, "Özel": 3, "ignore-description": 0,
		"88.224.0": 1, "Türkiye": 1, "tr": 1, "_": 1, "%": 1, "!_%": 1, "' OR 1=1": 0,
	} {
		data := get(base + "?q=" + url.QueryEscape(query))
		if len(data.Payments) != want || data.ActivityPaymentPage.Total != int64(want) || data.PaymentCount != 4 {
			t.Errorf("query %q returned %d rows of %d, want %d, payment tab count %d", query, len(data.Payments), data.ActivityPaymentPage.Total, want, data.PaymentCount)
		}
	}
	first := get(base + "?product_id=" + productID + "&status=canceled&q=" + url.QueryEscape(customer) + "&limit=1")
	if first.PaymentSearch != customer || first.PaymentProductID != productID || first.ActivityPaymentPage.Total != 2 ||
		len(first.Payments) != 1 || first.Payments[0].OrderID != "sale!_%" {
		t.Fatal("payment search did not combine product, status and customer before pagination")
	}
	next := get(first.ActivityPaymentPage.NextURL)
	if len(next.Payments) != 1 || next.Payments[0].OrderID != "order-old" || next.PaymentSearch != customer {
		t.Fatal("next page lost the search or the product filter")
	}
	var pending paymentFilterView
	for _, filter := range next.PaymentFilters {
		if filter.Label == "Varlık seçilmedi" {
			pending = filter
		}
	}
	if pending.Count != 1 {
		t.Fatalf("pending matches %d, want 1", pending.Count)
	}
	switched := get(pending.URL)
	if switched.PaymentSearch != customer || switched.PaymentProductID != productID ||
		switched.ActivityPaymentPage.Page != 1 || len(switched.Payments) != 1 || switched.Payments[0].OrderID != "order-pending" {
		t.Fatal("status change lost the query or failed to reset the current page")
	}
	cleared := get(next.PaymentClearSearchURL)
	if cleared.PaymentSearch != "" || cleared.PaymentProductID != productID || cleared.PaymentStatusFilter != models.PaymentStatusCanceled {
		t.Fatal("clearing the search also removed a filter")
	}
	search := repositories.MerchantPaymentSearch{Query: "workshop", CountryCodes: []string{"TR"}}
	other := uuid.New()
	rows, total, err := deps.PaymentRepo.SearchMerchantPaymentPage(t.Context(), other, search, "", 1, 10)
	check(err)
	counts, err := deps.PaymentRepo.SearchMerchantPaymentStats(t.Context(), other, search)
	check(err)
	if len(rows) != 0 || total != 0 || len(counts) != 0 {
		t.Fatal("search returned another merchant's payment rows or counts")
	}
}
