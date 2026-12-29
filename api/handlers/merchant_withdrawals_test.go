package handlers

import (
	"testing"

	"core/models"
)

func TestMerchantWithdrawalFiltersCoverEveryStatusOnce(t *testing.T) {
	counts := map[string]int64{
		models.WithdrawalStatusPending:    1,
		models.WithdrawalStatusApproved:   2,
		models.WithdrawalStatusProcessing: 4,
		models.WithdrawalStatusFinalized:  8,
		models.WithdrawalStatusRejected:   16,
		models.WithdrawalStatusFailed:     32,
	}
	views := merchantWithdrawalFilterViews(counts, "active")
	want := []int64{63, 1, 6, 8, 48}
	if len(views) != len(want) {
		t.Fatalf("filters = %+v", views)
	}
	for i, view := range views {
		if view.Count != want[i] || view.Active != (i == 2) {
			t.Errorf("filter %d = %+v, want count %d", i, view, want[i])
		}
	}
	if got := views[2].URL; got != "/merchant/dashboard/withdrawals?status=active" {
		t.Errorf("active URL = %q", got)
	}
	if got := merchantWithdrawalFilterFor("unknown").url(); got != merchantDashboardWithdrawalsURL {
		t.Errorf("unknown filter URL = %q", got)
	}
}
