package repositories

import (
	"errors"
	"sync/atomic"
	"testing"

	"core/models"
	"core/types"

	"gorm.io/gorm"
)

func registrationParams(t *testing.T, email, repeated string) types.MerchantParams {
	t.Helper()
	name, password := "Merchant", "MixedPassword"
	return types.MerchantParams{
		Context: t.Context(), Name: &name, Email: &email, EmailRepeat: &repeated,
		Password: &password, PasswordRepeat: &password,
	}
}

func TestConcurrentMerchantRegistrationNormalizesBeforeInsert(t *testing.T) {
	db := openMoneyEventOutboxPostgresTestDB(t)
	if err := db.AutoMigrate(&models.Merchant{}); err != nil {
		t.Fatal(err)
	}
	repo := NewMerchantRepo(db, nil)
	const canonical = "merchant+test@example.com"
	var created atomic.Int32
	concurrentAccountRequests(t, db, func(i int) {
		email := []string{" Merchant+TEST@Example.com ", canonical}[i%2]
		params := registrationParams(t, email, " Merchant+test@example.COM ")
		merchant, err := repo.Create(params)
		switch {
		case err == nil:
			created.Add(1)
			if merchant.Email != canonical {
				t.Errorf("stored email=%q", merchant.Email)
			}
		case !errors.Is(err, ErrMerchantEmailExists):
			t.Errorf("create: %v", err)
		}
		if *params.Email != email {
			t.Error("registration modified the caller's email")
		}
	})
	if created.Load() != 1 {
		t.Fatalf("created %d accounts", created.Load())
	}
	requirePostgresCount(t, db, &models.Merchant{}, eq("email", canonical), 1)
	if _, err := repo.Create(registrationParams(t, "other@example.com", canonical)); err == nil {
		t.Fatal("accepted different confirmation email")
	}
}

func TestMerchantRegistrationPreservesInactiveAndSoftDeleteRules(t *testing.T) {
	db := openMoneyEventOutboxPostgresTestDB(t)
	if err := db.AutoMigrate(&models.Merchant{}); err != nil {
		t.Fatal(err)
	}
	legacy := models.Merchant{Name: "Merchant", Email: "Legacy@Example.COM"}
	if err := db.Create(&legacy).Error; err != nil {
		t.Fatal(err)
	}
	repo := NewMerchantRepo(db, nil)
	params := registrationParams(t, " legacy@example.com ", "legacy@example.com")
	if merchant, err := repo.FindByEmail(params); err != nil || merchant.ID != legacy.ID {
		t.Fatalf("legacy lookup: %v", err)
	}
	if err := repo.SetActive(t.Context(), legacy.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Create(params); !errors.Is(err, ErrMerchantEmailExists) {
		t.Fatalf("inactive duplicate: %v", err)
	}
	if err := repo.DeleteByEmail(params); err != nil {
		t.Fatal(err)
	}
	if merchant, err := repo.Create(params); err != nil || merchant.ID == legacy.ID {
		t.Fatalf("registration after soft delete: %v", err)
	}
	if err := db.Create(&models.Merchant{Name: "Legacy duplicate", Email: "LEGACY@example.com"}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := repo.FindByEmail(params); !errors.Is(err, gorm.ErrDuplicatedKey) {
		t.Fatalf("ambiguous lookup: %v", err)
	}
	if err := repo.DeleteByEmail(params); !errors.Is(err, gorm.ErrDuplicatedKey) {
		t.Fatalf("ambiguous deletion: %v", err)
	}
	requirePostgresCount(t, db, &models.Merchant{}, lowerEq("email", "legacy@example.com"), 2)
}
