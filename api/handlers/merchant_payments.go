package handlers

import (
	"core/models"
	"net/url"
	"strings"

	"github.com/google/uuid"
	"golang.org/x/text/language"
	"golang.org/x/text/language/display"
)

type paymentFilterView struct {
	Label, URL string
	Count      int64
	Active     bool
}

func paymentHistoryURL(base, status string, productID uuid.UUID) string {
	return merchantPaymentURL(base, status, productID, "")
}

func merchantPaymentURL(base, status string, productID uuid.UUID, search string) string {
	query := url.Values{}
	if status != "" {
		query.Set("status", status)
	}
	if productID != uuid.Nil {
		query.Set("product_id", productID.String())
	}
	if search != "" {
		query.Set("q", search)
	}
	if len(query) == 0 {
		return base
	}
	return base + "?" + query.Encode()
}

// Keep product scope when changing status, and always start the new filter on page one.
func paymentHistoryFilters(base, current string, productID uuid.UUID, search string, counts map[string]int64) []paymentFilterView {
	options := []struct{ status, label string }{
		{"", "Tümü"},
		{models.PaymentStatusPaid, "Ödendi"},
		{models.PaymentStatusCanceled, "İptal"},
		{models.PaymentStatusPending, "Varlık seçilmedi"},
		{models.PaymentStatusAwaitingPayment, "Ödeme bekliyor"},
		{models.PaymentStatusExpired, "Süresi doldu"},
		{models.PaymentStatusFailed, "Hatalı"},
		{models.PaymentStatusUnderpaid, "Eksik"},
		{models.PaymentStatusOverpaid, "Fazla"},
		{models.PaymentStatusPartialPaid, "Kısmi"},
	}
	filters := make([]paymentFilterView, 0, len(options))
	for _, option := range options {
		filters = append(filters, paymentFilterView{
			Label: option.label, Count: counts[option.status], Active: current == option.status,
			URL: merchantPaymentURL(base, option.status, productID, search),
		})
	}
	return filters
}

// Resolve the country label displayed in the dashboard without querying the
// address database again. Two-letter searches match ISO codes exactly.
func paymentSearchCountries(search string) []string {
	if len(search) == 2 {
		if region, ok := checkoutRegion(search); ok {
			return []string{region.String()}
		}
	}
	if len(search) < 3 {
		return nil
	}
	query := strings.ToLower(search)
	names := display.Turkish.Regions()
	var codes []string
	for _, region := range language.Supported.Regions() {
		if region.IsCountry() && !region.IsPrivateUse() && strings.Contains(strings.ToLower(names.Name(region)), query) {
			codes = append(codes, region.String())
		}
	}
	return codes
}
