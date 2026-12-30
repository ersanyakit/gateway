package repositories

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"core/helpers"
	"core/models"
	"core/services/dbmigrations/testdb"

	"github.com/google/uuid"
	"github.com/pquerna/otp/totp"
)

const merchantTestSecret = "JBSWY3DPEHPK3PXP"

func merchantTOTPFixture(t *testing.T) (*MerchantRepo, *models.Merchant, time.Time) {
	t.Helper()
	t.Setenv("MASTER_KEY", "merchant-totp-test")
	db := testdb.Open(t)
	if err := db.AutoMigrate(&models.Merchant{}); err != nil {
		t.Fatal(err)
	}
	m := &models.Merchant{ID: uuid.New(), Name: "Test", Email: "merchant@example.test", IsActive: true}
	if err := db.Create(m).Error; err != nil {
		t.Fatal(err)
	}
	return NewMerchantRepo(db, nil), m, time.Unix(1800000000, 0)
}

func merchantTestCode(t *testing.T, now time.Time) string {
	t.Helper()
	code, err := totp.GenerateCode(merchantTestSecret, now)
	if err != nil {
		t.Fatal(err)
	}
	return code
}

func TestMerchantTOTPLifecycle(t *testing.T) {
	repo, m, now := merchantTOTPFixture(t)
	ctx := t.Context()
	before := *m
	setup := merchantTestCode(t, now)
	if codes, err := repo.EnableTOTP(ctx, m, merchantTestSecret, "bad", now); !errors.Is(err, ErrInvalidMerchantTOTP) || codes != nil {
		t.Fatal("invalid enrollment returned recovery codes")
	}
	codes, err := repo.EnableTOTP(ctx, m, merchantTestSecret, setup, now)
	if err != nil {
		t.Fatal(err)
	}
	if !m.TOTPEnabled() || m.TOTPEpoch != 1 || m.TOTPLastStep != now.Unix()/30 || len(codes) != 8 || m.RecoveryCodesRemaining() != 8 {
		t.Fatal("enrollment did not consume its step or return eight codes")
	}
	stored, err := repo.FindAnyByID(ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if secret, err := helpers.DecryptSecret(stored.TOTPSecret); err != nil || secret != merchantTestSecret || stored.TOTPSecret != m.TOTPSecret {
		t.Fatal("stored merchant secret is not encrypted")
	}
	body, err := json.Marshal(stored)
	if err != nil || strings.Contains(strings.ToLower(string(body)), "totp") || strings.Contains(string(body), stored.TOTPSecret) {
		t.Fatal("merchant JSON exposes TOTP fields")
	}
	if retry, err := repo.EnableTOTP(ctx, &before, merchantTestSecret, setup, now); !errors.Is(err, ErrInvalidMerchantTOTP) || retry != nil {
		t.Fatal("stale enrollment replaced the existing factor")
	}
	if err := repo.VerifyTOTP(ctx, stored, setup, now); !errors.Is(err, ErrInvalidMerchantTOTP) {
		t.Fatal("setup step was reusable")
	}
	if err := repo.DisableTOTP(ctx, stored, "wrong", now); !errors.Is(err, ErrInvalidMerchantTOTP) {
		t.Fatal("invalid code disabled TOTP")
	}
	for i, code := range codes {
		raw := strings.ReplaceAll(code, "-", "")
		if len(raw) < 26 || strings.Contains(stored.TOTPRecoveryHashes, code) || strings.Contains(stored.TOTPRecoveryHashes, raw) {
			t.Fatal("recovery code was weak or stored as plaintext")
		}
		if err := repo.VerifyTOTP(ctx, stored, strings.ToLower(raw), now); err != nil {
			t.Fatal(err)
		}
		if stored.RecoveryCodesRemaining() != 7-i || stored.TOTPEpoch != 1 || stored.TOTPLastStep != now.Unix()/30 {
			t.Fatal("recovery changed another factor or failed to consume the code")
		}
		if err := repo.DisableTOTP(ctx, stored, code, now); !errors.Is(err, ErrInvalidMerchantTOTP) {
			t.Fatal("used recovery code disabled TOTP")
		}
	}
	later := now.Add(time.Minute)
	if err := repo.DisableTOTP(ctx, stored, merchantTestCode(t, later), later); err != nil {
		t.Fatal(err)
	}
	if stored.TOTPEnabled() || stored.TOTPEpoch != 2 || stored.TOTPLastStep != 0 || stored.TOTPRecoveryHashes != "" {
		t.Fatal("disable failed to clear factors or revoke old sessions")
	}
	if err := repo.VerifyTOTP(ctx, m, codes[0], later); !errors.Is(err, ErrInvalidMerchantTOTP) {
		t.Fatal("stale factor worked after disabling")
	}
	if retry, err := repo.EnableTOTP(ctx, &before, merchantTestSecret, setup, now); !errors.Is(err, ErrInvalidMerchantTOTP) || retry != nil {
		t.Fatal("stale setup worked across an epoch change")
	}
}

func TestMerchantTOTPSkewAndReplay(t *testing.T) {
	repo, m, now := merchantTOTPFixture(t)
	ctx := t.Context()
	initial := now.Add(-2 * time.Minute)
	codes, err := repo.EnableTOTP(ctx, m, merchantTestSecret, merchantTestCode(t, initial), initial)
	if err != nil {
		t.Fatal(err)
	}
	for _, offset := range []int{-2, 2, -1, 1, 0, 1} {
		at := now.Add(time.Duration(offset) * 30 * time.Second)
		allowed := offset >= -1 && offset <= 1 && at.Unix()/30 > m.TOTPLastStep
		err := repo.VerifyTOTP(ctx, m, merchantTestCode(t, at), now)
		if allowed && (err != nil || m.TOTPLastStep != at.Unix()/30) || !allowed && !errors.Is(err, ErrInvalidMerchantTOTP) {
			t.Fatalf("step offset %d: allowed=%v, err=%v", offset, allowed, err)
		}
	}
	if err := repo.DisableTOTP(ctx, m, codes[0], now); err != nil || m.TOTPEnabled() || m.RecoveryCodesRemaining() != 0 || m.TOTPEpoch != 2 {
		t.Fatalf("recovery could not disable and clear TOTP: %v", err)
	}
}

func TestMerchantTOTPConcurrentUse(t *testing.T) {
	repo, m, now := merchantTOTPFixture(t)
	ctx := t.Context()
	codes, err := repo.EnableTOTP(ctx, m, merchantTestSecret, merchantTestCode(t, now), now)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(30 * time.Second)
	for _, code := range []string{merchantTestCode(t, now), codes[0]} {
		start := make(chan struct{})
		results := make(chan error, 4)
		for range cap(results) {
			go func(snapshot models.Merchant) {
				<-start
				results <- repo.VerifyTOTP(ctx, &snapshot, code, now)
			}(*m)
		}
		close(start)
		success := 0
		for range cap(results) {
			if err := <-results; err == nil {
				success++
			} else if !errors.Is(err, ErrInvalidMerchantTOTP) {
				t.Fatal(err)
			}
		}
		if success != 1 {
			t.Fatalf("code accepted %d times", success)
		}
		m, err = repo.FindAnyByID(ctx, m.ID)
		if err != nil {
			t.Fatal(err)
		}
	}
	if m.RecoveryCodesRemaining() != 7 || m.TOTPLastStep != now.Unix()/30 {
		t.Fatal("one verification overwrote another")
	}
}

func TestMerchantTOTPRejectsInactiveAndFailedWrites(t *testing.T) {
	repo, m, now := merchantTOTPFixture(t)
	ctx := t.Context()
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if codes, err := repo.EnableTOTP(canceled, m, merchantTestSecret, merchantTestCode(t, now), now); err == nil || codes != nil || m.TOTPEnabled() {
		t.Fatal("failed write enabled TOTP or disclosed recovery codes")
	}
	codes, err := repo.EnableTOTP(ctx, m, merchantTestSecret, merchantTestCode(t, now), now)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.SetActive(ctx, m.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := repo.VerifyTOTP(ctx, m, codes[0], now); !errors.Is(err, ErrInvalidMerchantTOTP) || m.RecoveryCodesRemaining() != 8 {
		t.Fatal("inactive account consumed a recovery code")
	}
	if err := repo.DisableTOTP(ctx, m, codes[0], now); !errors.Is(err, ErrInvalidMerchantTOTP) || !m.TOTPEnabled() {
		t.Fatal("inactive account disabled TOTP")
	}
}
