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
	SettledCount   int
	OpenCount      int64
	MismatchCount  int64
	PendingPayouts int64
	Days           []DealerOverviewDay
	PeakCount      int
	Balances       []DealerVaultAssetView
	MoreBalances   int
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
		if settled, err = deps.PaymentRepo.ListSettledSince(ctx, merchantID, merchantOverviewStart(now)); err != nil {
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
	totals := map[string]*big.Rat{}
	for _, payment := range settled {
		if payment.PaidAt == nil || payment.PaidAt.Before(start) {
			continue
		}
		index := int(payment.PaidAt.Sub(start) / (24 * time.Hour))
		if index >= len(view.Days) {
			continue
		}
		view.Days[index].Count++
		view.SettledCount++
		// Donations have no fixed price, so they count as payments but not as volume.
		currency := strings.ToUpper(strings.TrimSpace(payment.Currency))
		amount, ok := new(big.Rat).SetString(strings.TrimSpace(payment.Amount))
		if !ok || currency == "" || amount.Sign() <= 0 || models.IsDonationLinkType(models.NormalizePaymentLinkType(payment.LinkType)) {
			continue
		}
		if totals[currency] == nil {
			totals[currency] = new(big.Rat)
		}
		totals[currency].Add(totals[currency], amount)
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
	return view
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
