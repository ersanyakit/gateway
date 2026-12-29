package handlers

import (
	"testing"
	"time"

	"core/models"
)

func TestMerchantOverviewBucketsSettledPayments(t *testing.T) {
	now := time.Date(2026, 3, 10, 15, 0, 0, 0, time.UTC)
	paid := func(amount, currency, link string, at time.Time) models.PaymentSession {
		return models.PaymentSession{Amount: amount, Currency: currency, LinkType: link, PaidAt: &at}
	}
	start := merchantOverviewStart(now)
	view := merchantOverviewFrom([]models.PaymentSession{
		paid("1000.10", "usd", "fixed", now),
		paid("234.20", "USD", "fixed", now.Add(-time.Hour)),
		paid("50", "EUR", "fixed", start),
		paid("0", "USD", "donation", now),
		paid("999", "USD", "fixed", start.Add(-time.Second)),
		{Amount: "5", Currency: "USD"},
	}, now)

	if len(view.Days) != 30 || view.Days[0].Label != "09.02" || view.Days[29].Label != "10.03" {
		t.Fatalf("days = %+v", view.Days)
	}
	if view.SettledCount != 4 || view.PeakCount != 3 || view.Days[29].Count != 3 || view.Days[29].Percent != 100 || view.Days[0].Count != 1 {
		t.Fatalf("overview = %+v", view)
	}
	if len(view.Volume) != 2 || view.Volume[0] != (DealerOverviewAmount{"1,234.30", "USD"}) || view.Volume[1] != (DealerOverviewAmount{"50.00", "EUR"}) {
		t.Fatalf("volume = %+v", view.Volume)
	}
}

func TestMerchantOverviewShowsOnlyFundedBalances(t *testing.T) {
	view := &DealerOverviewView{}
	groups := []DealerVaultAssetView{{Symbol: "ZERO", AvailableRaw: "0"}, {Symbol: "NONE"}}
	for range merchantOverviewBalances + 2 {
		groups = append(groups, DealerVaultAssetView{Symbol: "ETH", AvailableRaw: "10"})
	}
	view.setBalances(groups)
	if len(view.Balances) != merchantOverviewBalances || view.MoreBalances != 2 || view.Balances[0].Symbol != "ETH" {
		t.Fatalf("balances = %+v, more = %d", view.Balances, view.MoreBalances)
	}
}
