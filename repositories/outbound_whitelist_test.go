package repositories

import (
	"strings"
	"testing"

	"core/models"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

func TestOutboundWhitelistLegacyRowsNeedExplicitNonEVMReentry(t *testing.T) {
	db := openMoneyEventOutboxPostgresTestDB(t)
	if err := db.AutoMigrate(&models.OutboundAddressWhitelist{}); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	repo := NewOutboundPolicyRepo(db)
	merchant, domain := uuid.New(), uuid.New()
	check := func(chain, address string, want bool) {
		t.Helper()
		ok, err := repo.IsAddressWhitelisted(ctx, merchant, &domain, chain, nil, address)
		if err != nil || ok != want {
			t.Fatalf("%s %q: matched %v, want %v, err %v", chain, address, ok, want, err)
		}
	}
	// Existing rows get the database default, without running the create hook.
	legacy := []models.OutboundAddressWhitelist{
		{ID: uuid.New(), Address: "abcdef", IsActive: true},
		{ID: uuid.New(), Chain: "bitcoin", Address: "bc1abcdefgh", IsActive: true},
		{ID: uuid.New(), Chain: "ethereum", Address: "0xabc", IsActive: true},
	}
	if err := db.Session(&gorm.Session{SkipHooks: true}).Omit("CasePreserved").Create(&legacy).Error; err != nil {
		t.Fatal(err)
	}
	check("ethereum", "0xAbC", true)
	check("ethereum", "AbcDef", true)
	check("solana", "AbcDef", false)
	check("solana", "abcdef", false)
	check("bitcoin", "bc1abcdefgh", false)
	if err := repo.SetWhitelistActive(ctx, legacy[1].ID, true, "reviewer"); err != nil {
		t.Fatal(err)
	}
	check("bitcoin", "bc1abcdefgh", false)
	entry, err := repo.AddWhitelist(ctx, OutboundWhitelistCreate{
		Scope: OutboundPolicyScope{Chain: "bitcoin"}, Address: legacy[1].Address,
	})
	if err != nil || entry.ID != legacy[1].ID || !entry.CasePreserved {
		t.Fatalf("explicit re-entry failed: %+v, %v", entry, err)
	}
	check("bitcoin", "bc1abcdefgh", true)
	if _, err := repo.AddWhitelist(ctx, OutboundWhitelistCreate{Address: "AbcDef"}); err != nil {
		t.Fatal(err)
	}
	check("solana", "AbcDef", true)
	check("solana", "abcdef", false)
}

func TestOutboundWhitelistExactTokenGrantsKeepLegacyTokenLimits(t *testing.T) {
	db := openMoneyEventOutboxPostgresTestDB(t)
	if err := db.AutoMigrate(&models.OutboundPolicySetting{}, &models.OutboundAddressWhitelist{}); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	repo := NewOutboundPolicyRepo(db)
	merchant, domain := uuid.New(), uuid.New()
	token, address := "AbcDeFg", "MixedCase"
	lowerToken := strings.ToLower(token)
	for _, chain := range []string{"solana", "tron", "ethereum"} {
		scope := OutboundPolicyScope{DomainID: &domain, Chain: chain, Token: &lowerToken}
		if _, err := repo.Upsert(ctx, OutboundPolicyUpdate{Scope: scope, MaxAmountRaw: "25", VelocityLimitRaw: "75"}); err != nil {
			t.Fatal(err)
		}
		effective, err := repo.FindEffective(ctx, merchant, &domain, chain, &token)
		if err != nil || effective.MaxAmountRaw != "25" || effective.VelocityLimitRaw != "75" {
			t.Fatalf("%s legacy token limits missing: %+v, %v", chain, effective, err)
		}
		scope.Token = &token
		if _, err := repo.AddWhitelist(ctx, OutboundWhitelistCreate{Scope: scope, Address: " " + address + " "}); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			token, address string
			want           bool
		}{
			{token, address, true},
			{lowerToken, address, chain == "ethereum"},
			{token, strings.ToLower(address), chain == "ethereum"},
		} {
			ok, err := repo.IsAddressWhitelisted(ctx, merchant, &domain, chain, &tc.token, tc.address)
			if err != nil || ok != tc.want {
				t.Fatalf("%s %+v: matched %v, err %v", chain, tc, ok, err)
			}
		}
	}
}
