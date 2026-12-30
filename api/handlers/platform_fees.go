package handlers

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"sync"
	"time"

	"core/models"
	"core/repositories"

	"github.com/gofiber/fiber/v3"
)

const platformFeeCacheTTL = 30 * time.Second

// Public pages show the rates on every request. The ledger always reads the
// stored setting when it charges, so a short display cache is safe.
var platformFeeCache struct {
	sync.Mutex
	repo    *repositories.PlatformFeeRepo
	setting *models.PlatformFeeSetting
	expires time.Time
}

func SetPlatformFeeRepo(repo *repositories.PlatformFeeRepo) {
	platformFeeCache.Lock()
	defer platformFeeCache.Unlock()
	platformFeeCache.repo, platformFeeCache.setting, platformFeeCache.expires = repo, nil, time.Time{}
}

func currentPlatformFees() PlatformFeeView {
	platformFeeCache.Lock()
	defer platformFeeCache.Unlock()
	if platformFeeCache.repo != nil && time.Now().After(platformFeeCache.expires) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if setting, err := platformFeeCache.repo.Get(ctx); err == nil {
			platformFeeCache.setting = &setting
		}
		platformFeeCache.expires = time.Now().Add(platformFeeCacheTTL)
	}
	if platformFeeCache.setting != nil {
		return PlatformFeeView{*platformFeeCache.setting}
	}
	return PlatformFeeView{models.DefaultPlatformFeeSetting()}
}

type PlatformFeeView struct{ setting models.PlatformFeeSetting }

func (v PlatformFeeView) Payment(lang string) string {
	return feePercentLabel(v.setting.PaymentBps, lang)
}
func (v PlatformFeeView) Withdrawal(lang string) string {
	return feePercentLabel(v.setting.WithdrawalBps, lang)
}
func (v PlatformFeeView) Refund(lang string) string {
	return feePercentLabel(v.setting.RefundBps, lang)
}

// The plain numbers fill form fields.
func (v PlatformFeeView) PaymentInput() string    { return feePercent(v.setting.PaymentBps) }
func (v PlatformFeeView) WithdrawalInput() string { return feePercent(v.setting.WithdrawalBps) }
func (v PlatformFeeView) WithdrawalBps() uint32   { return v.setting.WithdrawalBps }
func (v PlatformFeeView) RefundInput() string     { return feePercent(v.setting.RefundBps) }

func (DealerPageData) PlatformFees() PlatformFeeView { return currentPlatformFees() }

func feePercent(bps uint32) string {
	value := fmt.Sprintf("%d.%02d", bps/100, bps%100)
	return strings.TrimSuffix(strings.TrimRight(value, "0"), ".")
}

func feePercentLabel(bps uint32, lang string) string {
	if lang == "en" {
		return feePercent(bps) + "%"
	}
	return "%" + strings.Replace(feePercent(bps), ".", ",", 1)
}

// parseFeePercent accepts at most two decimals: one basis point is 0.01%.
func parseFeePercent(raw string) (uint32, error) {
	raw = strings.Replace(strings.TrimSpace(raw), ",", ".", 1)
	whole, fraction, _ := strings.Cut(raw, ".")
	if whole == "" || len(whole) > 3 || len(fraction) > 2 || strings.HasSuffix(raw, ".") {
		return 0, models.ErrPlatformFeeRate
	}
	for len(fraction) < 2 {
		fraction += "0"
	}
	bps, err := strconv.ParseUint(whole+fraction, 10, 32)
	if err != nil || uint32(bps) > models.MaxPlatformFeeBps {
		return 0, models.ErrPlatformFeeRate
	}
	return uint32(bps), nil
}

// MaxWithdrawal leaves room for the commission charged on top of the amount.
func (r DealerWalletBalanceRow) MaxWithdrawal() string {
	available, ok := new(big.Int).SetString(strings.TrimSpace(r.AvailableRaw), 10)
	if !ok || available.Sign() <= 0 {
		return "0"
	}
	bps := int64(currentPlatformFees().setting.WithdrawalBps)
	// The ledger rounds the commission down. Solve x + floor(x*bps/10000)
	// <= available, including the last spendable unit for small balances.
	available.Mul(available, big.NewInt(10_000))
	available.Add(available, big.NewInt(9_999))
	available.Quo(available, big.NewInt(10_000+bps))
	return formatTokenAmount(available.String(), r.Decimals)
}

func HandleAdminPlatformFeeUpdate(deps DealerDeps) fiber.Handler {
	const page = "/admin/vault"
	return func(c fiber.Ctx) error {
		adminEmail, ok := requireAdmin(c)
		if !ok {
			return redirectWithError(c, "/admin/login", "Admin girişi gerekli.")
		}
		fail := func(err error, message string) error {
			logDealerActivity(c, deps.ActivityLogRepo, nil, "admin", adminEmail, "platform_fee.update", "failed", "platform_fee", "global", err.Error())
			return redirectWithError(c, page, message)
		}
		if err := requirePrivilegedAdmin(c, deps.AdminRepo); err != nil {
			return fail(err, err.Error())
		}
		if deps.PlatformFeeRepo == nil {
			return fail(errors.New("platform fee repo is not ready"), "Komisyon ayarları hazır değil.")
		}
		var rates [3]uint32
		for i, field := range []string{"payment_percent", "withdrawal_percent", "refund_percent"} {
			bps, err := parseFeePercent(c.FormValue(field))
			if err != nil {
				return fail(err, "Komisyon oranı %0 ile %10 arasında ve en fazla iki ondalıklı olmalı.")
			}
			rates[i] = bps
		}
		if _, err := deps.PlatformFeeRepo.Update(c.Context(), rates[0], rates[1], rates[2], adminEmail); err != nil {
			return fail(err, "Komisyon oranları kaydedilemedi.")
		}
		SetPlatformFeeRepo(deps.PlatformFeeRepo)
		logDealerActivity(c, deps.ActivityLogRepo, nil, "admin", adminEmail, "platform_fee.update", "success", "platform_fee", "global",
			fmt.Sprintf("Komisyon oranları: ödeme %d, çekim %d, iade %d baz puan.", rates[0], rates[1], rates[2]))
		return redirectWithSuccess(c, page, "Komisyon oranları kaydedildi. Yeni işlemlerde geçerli.")
	}
}
