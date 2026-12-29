package services

import (
	"os"
	"strings"
	"testing"

	"core/models"
	"core/repositories"
	"core/services/dbmigrations/testdb"
	"core/types"

	"golang.org/x/crypto/bcrypt"
)

func TestMerchantAuthenticateRequiresExactPassword(t *testing.T) {
	db := testdb.Open(t, os.Getenv("TEST_DATABASE_URL"))
	if err := db.AutoMigrate(&models.Merchant{}); err != nil {
		t.Fatal(err)
	}
	service := NewMerchantService(repositories.NewMerchantRepo(db, nil))
	for _, tc := range []struct {
		name, stored, incorrect string
	}{
		{"lowercase", "oldpassword", "OldPassword"},
		{"spaces", " Password ", "Password"},
		{"bcrypt-limit", strings.Repeat("ş", 36), strings.Repeat("ş", 36) + "x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hash, err := bcrypt.GenerateFromPassword([]byte(tc.stored), bcrypt.MinCost)
			if err != nil {
				t.Fatal(err)
			}
			merchant := models.Merchant{Name: tc.name, Email: tc.name + "@example.test", Password: string(hash)}
			if err := db.Create(&merchant).Error; err != nil {
				t.Fatal(err)
			}
			email := " " + strings.ToUpper(merchant.Email) + " "
			params := types.MerchantParams{Context: t.Context(), Email: &email, Password: &tc.stored}
			got, err := service.Authenticate(params)
			if err != nil || got.ID != merchant.ID {
				t.Fatalf("exact password rejected: %v", err)
			}
			params.Password = &tc.incorrect
			if got, err := service.Authenticate(params); got != nil || err == nil {
				t.Fatal("accepted a password other than the stored value")
			}
		})
	}
}
