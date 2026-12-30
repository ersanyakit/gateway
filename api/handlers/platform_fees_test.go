package handlers

import (
	"testing"

	"core/models"
	"core/repositories"
	"core/services/dbmigrations/testdb"
)

func TestFeePercentParsing(t *testing.T) {
	for raw, want := range map[string]uint32{"0,1": 10, "0.1": 10, "0": 0, "0.10": 10, "1": 100, "2,5": 250, "10": 1000, "0,05": 5} {
		got, err := parseFeePercent(raw)
		if err != nil || got != want {
			t.Errorf("parseFeePercent(%q) = %d, %v", raw, got, err)
		}
	}
	for _, raw := range []string{"", "-1", "10.01", "0.001", "abc", "1.", ".5", "1,2,3", "+1", "%1"} {
		if got, err := parseFeePercent(raw); err == nil {
			t.Errorf("parseFeePercent(%q) = %d, want an error", raw, got)
		}
	}
	for bps, want := range map[uint32]string{0: "%0", 5: "%0,05", 10: "%0,1", 100: "%1", 1000: "%10"} {
		if got := feePercentLabel(bps, "tr"); got != want {
			t.Errorf("label for %d = %s, want %s", bps, got, want)
		}
	}
}

func TestDisplayedFeesFollowStoredRates(t *testing.T) {
	db := testdb.Open(t)
	if err := db.AutoMigrate(&models.PlatformFeeSetting{}); err != nil {
		t.Fatal(err)
	}
	repo := repositories.NewPlatformFeeRepo(db)
	if _, err := repo.Update(t.Context(), 25, 50, 0, "admin"); err != nil {
		t.Fatal(err)
	}
	SetPlatformFeeRepo(repo)
	t.Cleanup(func() { SetPlatformFeeRepo(nil) })
	fees := DealerPageData{}.PlatformFees()
	if fees.Payment("tr") != "%0,25" || fees.Withdrawal("en") != "0.5%" || fees.Refund("tr") != "%0" {
		t.Fatalf("displayed fees = %+v", fees)
	}
	// The fee for 99503 units rounds down to 497, consuming exactly 100000.
	if got := (DealerWalletBalanceRow{AvailableRaw: "100000"}).MaxWithdrawal(); got != "99503" {
		t.Fatalf("largest withdrawal = %s", got)
	}
}
