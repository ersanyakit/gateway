package repositories

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"core/models"

	"gorm.io/gorm"
)

func concurrentAccountRequests(t *testing.T, db *gorm.DB, request func(int)) {
	t.Helper()
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	// The test schema starts with a single connection, which would serialize
	// the transactions even if the repository took no lock.
	const requests = 6
	pool.SetMaxOpenConns(requests)
	var group sync.WaitGroup
	start := make(chan struct{})
	for i := range requests {
		group.Go(func() {
			<-start
			request(i)
		})
	}
	close(start)
	group.Wait()
}

func TestConcurrentBootstrapCreatesOneOwnerAcrossDifferentEmails(t *testing.T) {
	db := openMoneyEventOutboxPostgresTestDB(t)
	if err := db.AutoMigrate(&models.Admin{}); err != nil {
		t.Fatal(err)
	}
	repo := NewAdminRepo(db)
	var changed atomic.Int32
	concurrentAccountRequests(t, db, func(i int) {
		email := fmt.Sprintf(" Admin%d@Example.com ", i)
		admin, err := repo.EnsureBootstrapAdmin(t.Context(), email, "Owner", "secret")
		if err != nil {
			t.Errorf("bootstrap: %v", err)
		} else if admin != nil {
			changed.Add(1)
			if admin.Email != fmt.Sprintf("admin%d@example.com", i) || admin.Role != models.AdminRoleOwner {
				t.Errorf("unexpected owner %q role %q", admin.Email, admin.Role)
			}
		}
	})
	admins, err := repo.List(t.Context())
	if err != nil || len(admins) != 1 || changed.Load() != 1 {
		t.Fatalf("admins=%d changed=%d err=%v", len(admins), changed.Load(), err)
	}
}

func TestConcurrentOIDCAdminResolvesToOneAccount(t *testing.T) {
	db := openMoneyEventOutboxPostgresTestDB(t)
	if err := db.AutoMigrate(&models.Admin{}); err != nil {
		t.Fatal(err)
	}
	repo := NewAdminRepo(db)
	concurrentAccountRequests(t, db, func(i int) {
		email := []string{" Admin@example.COM ", "admin@example.com"}[i%2]
		admin, err := repo.EnsureOIDCAdmin(t.Context(), email, "Admin")
		if err != nil || admin == nil || admin.Email != "admin@example.com" || admin.Role != models.AdminRoleOperator {
			t.Errorf("OIDC provisioning did not return the active operator: %v", err)
		}
	})
	requirePostgresCount(t, db, &models.Admin{}, lowerEq("email", "admin@example.com"), 1)
}

func TestAdminRegistrationRespectsLegacyCaseAndInactiveAccounts(t *testing.T) {
	db := openMoneyEventOutboxPostgresTestDB(t)
	if err := db.AutoMigrate(&models.Admin{}); err != nil {
		t.Fatal(err)
	}
	seed := models.Admin{Email: "Legacy@Example.COM", Role: models.AdminRoleOperator}
	if err := db.Create(&seed).Error; err != nil {
		t.Fatal(err)
	}
	repo := NewAdminRepo(db)
	ctx := t.Context()
	const email = " legacy@example.com "
	if admin, err := repo.FindByEmail(ctx, email); err != nil || admin.ID != seed.ID {
		t.Fatalf("legacy lookup: %v", err)
	}
	if _, err := repo.Create(ctx, email, "Other", "secret"); !errors.Is(err, gorm.ErrDuplicatedKey) {
		t.Fatalf("duplicate admin: %v", err)
	}
	if err := repo.SetActive(ctx, seed.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.EnsureOIDCAdmin(ctx, email, "Other"); !errors.Is(err, ErrAdminInactive) {
		t.Fatalf("inactive OIDC login: %v", err)
	}
	if admin, err := repo.EnsureBootstrapAdmin(ctx, email, "Other", "secret"); err != nil || admin != nil {
		t.Fatalf("unexpected inactive account promotion: %v", err)
	}
	requirePostgresCount(t, db, &models.Admin{}, lowerEq("email", "legacy@example.com"), 1)
}
