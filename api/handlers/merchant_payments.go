package handlers

import (
	"core/models"
	"net/url"

	"github.com/google/uuid"
)

type paymentFilterView struct {
	Label, URL string
	Count      int64
	Active     bool
}

func paymentHistoryURL(base, status string, productID uuid.UUID) string {
	query := url.Values{}
	if status != "" {
		query.Set("status", status)
	}
	if productID != uuid.Nil {
		query.Set("product_id", productID.String())
	}
	if len(query) == 0 {
		return base
	}
	return base + "?" + query.Encode()
}

// Keep product scope when changing status, and always start the new filter on page one.
func paymentHistoryFilters(base, current string, productID uuid.UUID, counts map[string]int64) []paymentFilterView {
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
			URL: paymentHistoryURL(base, option.status, productID),
		})
	}
	return filters
}
