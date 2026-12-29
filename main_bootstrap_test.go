package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"core/models"
	"core/repositories"
	"core/services/dbmigrations/testdb"
)

func bootstrapTestRepo(t *testing.T) (*repositories.AdminRepo, string) {
	t.Helper()
	db := testdb.Open(t, os.Getenv("TEST_DATABASE_URL"))
	if err := db.AutoMigrate(&models.Admin{}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APP_ENV", "development")
	t.Setenv("ADMIN_EMAIL", "Owner@example.com")
	t.Setenv("ADMIN_PASSWORD", "")
	t.Setenv("ADMIN_NAME", "Owner")
	return repositories.NewAdminRepo(db), filepath.Join(t.TempDir(), ".bootstrap_admin_password")
}

func TestBootstrapPasswordOnlyWrittenForNewOwner(t *testing.T) {
	repo, path := bootstrapTestRepo(t)
	ctx := t.Context()
	owner, err := ensureBootstrapAccount(ctx, repo, path)
	if err != nil || owner == nil {
		t.Fatalf("create initial owner: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("expected owner-only credential file: %v", err)
	}
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Authenticate(ctx, owner.Email, strings.TrimSpace(string(original))); err != nil {
		t.Fatal("generated password does not authenticate")
	}
	if changed, err := ensureBootstrapAccount(ctx, repo, path); err != nil || changed != nil {
		t.Fatalf("restart changed owner: %v", err)
	}
	if current, err := os.ReadFile(path); err != nil || !bytes.Equal(current, original) {
		t.Fatal("restart replaced first-run credentials")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetRole(ctx, owner.ID, models.AdminRoleOperator); err != nil {
		t.Fatal(err)
	}
	promoted, err := ensureBootstrapAccount(ctx, repo, path)
	if err != nil || promoted == nil || promoted.ID != owner.ID || promoted.Role != models.AdminRoleOwner {
		t.Fatalf("promote existing operator: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("promotion wrote an unused password")
	}
}

func TestBootstrapPasswordFileFailureRollsBackOwner(t *testing.T) {
	repo, path := bootstrapTestRepo(t)
	ctx := t.Context()
	if err := os.WriteFile(path, []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	if owner, err := ensureBootstrapAccount(ctx, repo, path); !errors.Is(err, os.ErrExist) || owner != nil {
		t.Fatalf("expected file conflict: %v", err)
	}
	if admins, err := repo.List(ctx); err != nil || len(admins) != 0 {
		t.Fatalf("failed credential setup left an owner: %v", err)
	}
	t.Setenv("ADMIN_PASSWORD", "ConfiguredPassword")
	if owner, err := ensureBootstrapAccount(ctx, repo, path); err != nil || owner == nil {
		t.Fatalf("create with configured password: %v", err)
	}
	if current, err := os.ReadFile(path); err != nil || string(current) != "existing" {
		t.Fatal("credential file was overwritten")
	}
}

func TestBootstrapProductionRequiresExplicitPassword(t *testing.T) {
	t.Setenv("APP_ENV", "production")
	t.Setenv("ADMIN_PASSWORD", "  ")
	if _, err := ensureBootstrapAccount(t.Context(), nil, ""); err == nil {
		t.Fatal("production accepted an empty password")
	}
}
