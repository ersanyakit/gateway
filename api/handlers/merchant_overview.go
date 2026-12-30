package handlers

import (
	"context"
	"math/big"
	"sort"
	"strings"
	"time"

	"core/models"

	"github.com/google/uuid"
)

const (
	merchantOverviewDays           = 30
	merchantOverviewRecentPayments = 8
	merchantOverviewBalances       = 6
)

// DealerOverviewView is the merchant landing page summary. Days and the
// settled figures cover the last merchantOverviewDays UTC days, today included.
type DealerOverviewView struct {
	Volume         []DealerOverviewAmount
	Trend          string
	TrendUp        bool
	SettledCount   int
	OpenCount      int64
	MismatchCount  int64
	PendingPayouts int64
	Days           []DealerOverviewDay
	PeakCount      int
	Balances       []DealerVaultAssetView
	MoreBalances   int
	Statuses       []DealerOverviewStatus
	Networks       []DealerSettingsNetworkView
}

// DealerOverviewStatus is one slice of the all-time payment outcome breakdown.
type DealerOverviewStatus struct {
	Label   string
	Tone    string
	URL     string
	Count   int64
	Percent int64
}

type DealerOverviewAmount struct {
	Amount   string
	Currency string
}

type DealerOverviewDay struct {
	Label   string
	Count   int
	Percent int
}

func loadMerchantOverview(ctx context.Context, deps DealerDeps, merchantID uuid.UUID, now time.Time) (*DealerOverviewView, error) {
	var settled []models.PaymentSession
	statuses := map[string]int64{}
	payouts := map[string]int64{}
	var err error
	if deps.PaymentRepo != nil {
		if settled, err = deps.PaymentRepo.ListSettledSince(ctx, merchantID, merchantOverviewStart(now).AddDate(0, 0, -merchantOverviewDays)); err != nil {
			return nil, err
		}
		if statuses, err = deps.PaymentRepo.StatsByMerchant(ctx, merchantID); err != nil {
			return nil, err
		}
	}
	if deps.WithdrawalRepo != nil {
		if payouts, err = deps.WithdrawalRepo.CountByMerchantStatus(ctx, merchantID); err != nil {
			return nil, err
		}
	}
	view := merchantOverviewFrom(settled, now)
	view.OpenCount = statuses[models.PaymentStatusPending] + statuses[models.PaymentStatusAwaitingPayment]
	view.MismatchCount = statuses[models.PaymentStatusUnderpaid] + statuses[models.PaymentStatusPartialPaid] + statuses[models.PaymentStatusOverpaid]
	view.PendingPayouts = payouts[models.WithdrawalStatusPending]
	view.setStatuses(statuses)
	return view, nil
}

func merchantOverviewStart(now time.Time) time.Time {
	year, month, day := now.UTC().Date()
	return time.Date(year, month, day-merchantOverviewDays+1, 0, 0, 0, 0, time.UTC)
}

func merchantOverviewFrom(settled []models.PaymentSession, now time.Time) *DealerOverviewView {
	start := merchantOverviewStart(now)
	view := &DealerOverviewView{Days: make([]DealerOverviewDay, merchantOverviewDays)}
	for i := range view.Days {
		view.Days[i].Label = start.AddDate(0, 0, i).Format("02.01")
	}
	previousStart := start.AddDate(0, 0, -merchantOverviewDays)
	totals, previous := map[string]*big.Rat{}, map[string]*big.Rat{}
	for _, payment := range settled {
		if payment.PaidAt == nil || payment.PaidAt.Before(previousStart) {
			continue
		}
		sums := previous
		if !payment.PaidAt.Before(start) {
			index := int(payment.PaidAt.Sub(start) / (24 * time.Hour))
			if index >= len(view.Days) {
				continue
			}
			view.Days[index].Count++
			view.SettledCount++
			sums = totals
		}
		// Donations have no fixed price, so they count as payments but not as volume.
		currency := strings.ToUpper(strings.TrimSpace(payment.Currency))
		amount, ok := new(big.Rat).SetString(strings.TrimSpace(payment.Amount))
		if !ok || currency == "" || amount.Sign() <= 0 || models.IsDonationLinkType(models.NormalizePaymentLinkType(payment.LinkType)) {
			continue
		}
		if sums[currency] == nil {
			sums[currency] = new(big.Rat)
		}
		sums[currency].Add(sums[currency], amount)
	}
	for _, day := range view.Days {
		view.PeakCount = max(view.PeakCount, day.Count)
	}
	for i := range view.Days {
		if view.PeakCount > 0 {
			view.Days[i].Percent = view.Days[i].Count * 100 / view.PeakCount
		}
	}
	currencies := make([]string, 0, len(totals))
	for currency := range totals {
		currencies = append(currencies, currency)
	}
	sort.Slice(currencies, func(i, j int) bool {
		if order := totals[currencies[i]].Cmp(totals[currencies[j]]); order != 0 {
			return order > 0
		}
		return currencies[i] < currencies[j]
	})
	for _, currency := range currencies {
		view.Volume = append(view.Volume, DealerOverviewAmount{Amount: groupThousands(totals[currency].FloatString(2)), Currency: currency})
	}
	if len(currencies) > 0 {
		view.setTrend(totals[currencies[0]], previous[currencies[0]])
	}
	return view
}

// setTrend compares the leading currency with the preceding period of equal
// length. Without earlier volume there is nothing to compare against.
func (v *DealerOverviewView) setTrend(current, previous *big.Rat) {
	if previous == nil || previous.Sign() == 0 {
		return
	}
	change := new(big.Rat).Quo(new(big.Rat).Sub(current, previous), previous)
	change.Mul(change, big.NewRat(100, 1))
	v.TrendUp = change.Sign() >= 0
	v.Trend = "%" + new(big.Rat).Abs(change).FloatString(0)
}

func (v *DealerOverviewView) setStatuses(counts map[string]int64) {
	rows := []DealerOverviewStatus{
		{Label: "Tamamlandı", Tone: "paid", Count: counts[models.PaymentStatusPaid]},
		{Label: "Ödeme bekleniyor", Tone: "open", Count: v.OpenCount},
		{Label: "Eksik veya fazla", Tone: "mismatch", Count: v.MismatchCount},
		{Label: "İptal edilenler", Tone: "canceled", URL: merchantDashboardActivityPaymentsURL + "?status=canceled", Count: counts[models.PaymentStatusCanceled]},
		{Label: "Süresi dolanlar ve hatalar", Tone: "closed", Count: counts[models.PaymentStatusExpired] + counts[models.PaymentStatusFailed]},
	}
	var total int64
	for _, row := range rows {
		total += row.Count
	}
	if total == 0 {
		return
	}
	for i := range rows {
		rows[i].Percent = (rows[i].Count*100 + total/2) / total
	}
	v.Statuses = rows
}

func (v *DealerOverviewView) setBalances(groups []DealerVaultAssetView) {
	for _, group := range groups {
		if strings.Trim(group.AvailableRaw, "0") == "" {
			continue
		}
		if len(v.Balances) == merchantOverviewBalances {
			v.MoreBalances++
			continue
		}
		v.Balances = append(v.Balances, group)
	}
}

func groupThousands(value string) string {
	whole, fraction, _ := strings.Cut(value, ".")
	for i := len(whole) - 3; i > 0; i -= 3 {
		whole = whole[:i] + "," + whole[i:]
	}
	if fraction == "" {
		return whole
	}
	return whole + "." + fraction
}
