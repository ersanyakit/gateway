package repositories

import (
	"errors"
	"os"
	"testing"

	"core/models"
	"core/services/dbmigrations/testdb"
	"core/types"

	"gorm.io/gorm"
)

func TestMerchantLookupByIDHonorsDeactivationAndDeletion(t *testing.T) {
	db := testdb.Open(t, os.Getenv("TEST_DATABASE_URL"))
	if err := db.AutoMigrate(&models.Merchant{}); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	repo := NewMerchantRepo(db, nil)
	account, err := repo.Create(registrationParams(t, "owner@example.test", "owner@example.test"))
	if err != nil {
		t.Fatal(err)
	}
	params := types.MerchantParams{Context: ctx, ID: &account.ID}
	if found, err := repo.FindByID(params); err != nil || found.ID != account.ID {
		t.Fatalf("active account lookup failed: %v", err)
	}
	if err := repo.SetActive(ctx, account.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.FindByID(params); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("inactive account visible to merchant lookup: %v", err)
	}
	if found, err := repo.FindAnyByID(ctx, account.ID); err != nil || found.IsActive {
		t.Fatalf("administrator could not retrieve inactive account: %v", err)
	}
	if err := repo.DeleteByID(params); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.FindAnyByID(ctx, account.ID); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("deleted account visible to administrator lookup: %v", err)
	}
}
