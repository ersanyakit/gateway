package repositories

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"time"

	"core/helpers"
	"core/models"

	"github.com/google/uuid"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var ErrInvalidMerchantTOTP = errors.New("invalid or already used merchant verification code")

// Validate one step at a time to record the actual counter matched within
// the ±1 window. A future code cannot be reused when the server catches up.
func merchantTOTPStep(secret, code string, last int64, now time.Time) (int64, error) {
	const period = 30
	opts := totp.ValidateOpts{Period: period, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1}
	current := now.Unix() / period
	for step := current + 1; step >= current-1 && step > last; step-- {
		ok, err := totp.ValidateCustom(code, secret, time.Unix(step*period, 0), opts)
		if err != nil {
			break
		}
		if ok {
			return step, nil
		}
	}
	return 0, ErrInvalidMerchantTOTP
}

func recoveryHash(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}

func (r *MerchantRepo) EnableTOTP(ctx context.Context, merchant *models.Merchant, secret, code string, now time.Time) ([]string, error) {
	secret = strings.TrimSpace(secret)
	if merchant == nil || merchant.TOTPEnabled() || secret == "" {
		return nil, ErrInvalidMerchantTOTP
	}
	step, err := merchantTOTPStep(secret, code, 0, now)
	if err != nil {
		return nil, err
	}
	encrypted, err := helpers.EncryptSecret(secret)
	if err != nil {
		return nil, err
	}
	codes := make([]string, 8)
	hashes := make([]string, len(codes))
	for i := range codes {
		raw := rand.Text()
		codes[i] = raw[:5] + "-" + raw[5:10] + "-" + raw[10:15] + "-" + raw[15:20] + "-" + raw[20:]
		hashes[i] = recoveryHash(raw)
	}
	next := *merchant
	next.TOTPSecret = encrypted
	next.TOTPLastStep = step
	next.TOTPEpoch++
	next.TOTPRecoveryHashes = strings.Join(hashes, " ")
	if err := r.saveMerchantTOTP(ctx, merchant, next); err != nil {
		return nil, err
	}
	return codes, nil
}

func (r *MerchantRepo) VerifyTOTP(ctx context.Context, merchant *models.Merchant, code string, now time.Time) error {
	return r.consumeMerchantTOTP(ctx, merchant, code, now, false)
}

func (r *MerchantRepo) DisableTOTP(ctx context.Context, merchant *models.Merchant, code string, now time.Time) error {
	return r.consumeMerchantTOTP(ctx, merchant, code, now, true)
}

func (r *MerchantRepo) consumeMerchantTOTP(ctx context.Context, merchant *models.Merchant, code string, now time.Time, disable bool) error {
	if merchant == nil || !merchant.TOTPEnabled() {
		return ErrInvalidMerchantTOTP
	}
	next := *merchant
	code = strings.TrimSpace(code)
	if len(code) == 6 {
		secret, err := helpers.DecryptSecret(merchant.TOTPSecret)
		if err != nil {
			return err
		}
		next.TOTPLastStep, err = merchantTOTPStep(secret, code, merchant.TOTPLastStep, now)
		if err != nil {
			return err
		}
	} else {
		raw := strings.ToUpper(strings.ReplaceAll(strings.ReplaceAll(code, "-", ""), " ", ""))
		hash := recoveryHash(raw)
		hashes := strings.Fields(merchant.TOTPRecoveryHashes)
		i := slices.IndexFunc(hashes, func(stored string) bool {
			return subtle.ConstantTimeCompare([]byte(stored), []byte(hash)) == 1
		})
		if i < 0 {
			return ErrInvalidMerchantTOTP
		}
		next.TOTPRecoveryHashes = strings.Join(slices.Delete(hashes, i, i+1), " ")
	}
	if disable {
		next.TOTPSecret = ""
		next.TOTPLastStep = 0
		next.TOTPRecoveryHashes = ""
		next.TOTPEpoch++
	}
	return r.saveMerchantTOTP(ctx, merchant, next)
}

// Compare all the state used to verify the code in the same UPDATE that
// consumes it. Two requests holding the same snapshot cannot both succeed.
func (r *MerchantRepo) saveMerchantTOTP(ctx context.Context, merchant *models.Merchant, next models.Merchant) error {
	if r.DB() == nil {
		return gorm.ErrInvalidDB
	}
	if ctx == nil || merchant.ID == uuid.Nil || !merchant.IsActive {
		return ErrInvalidMerchantTOTP
	}
	result := r.db.WithContext(ctx).Model(&models.Merchant{}).
		Where(clause.And(
			eq("id", merchant.ID), eq("is_active", true),
			eq("totp_epoch", merchant.TOTPEpoch), eq("totp_secret", merchant.TOTPSecret),
			eq("totp_last_step", merchant.TOTPLastStep), eq("totp_recovery_hashes", merchant.TOTPRecoveryHashes),
		)).Updates(map[string]any{
		"totp_epoch": next.TOTPEpoch, "totp_secret": next.TOTPSecret,
		"totp_last_step": next.TOTPLastStep, "totp_recovery_hashes": next.TOTPRecoveryHashes,
	})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrInvalidMerchantTOTP
	}
	*merchant = next
	return nil
}
