package handlers

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	"core/models"
	"core/repositories"
	services "core/services/system"
	"core/types"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
)

const (
	merchantPasswordLogin     = "password"
	merchantSessionTTL        = 12 * time.Hour
	merchantPendingTOTPCookie = "merchant_totp_pending"
	merchantPendingTOTPTTL    = 5 * time.Minute
	merchantVerifyPath        = "/merchant/2fa/verify"
)

// Both the cookie purpose and issuance time are signed. A pending login must
// never become a session by changing the cookie name or browser expiration.
type merchantAuthClaims struct {
	Purpose    string    `json:"purpose"`
	SessionID  string    `json:"session_id"`
	MerchantID uuid.UUID `json:"merchant_id"`
	Epoch      int64     `json:"epoch"`
	IssuedAt   int64     `json:"iat"`
	Login      string    `json:"login,omitempty"`
}

func merchantCookieTTL(name string) time.Duration {
	if name == merchantPendingTOTPCookie {
		return merchantPendingTOTPTTL
	}
	return merchantSessionTTL
}

func setMerchantCookie(c fiber.Ctx, name, value string, expires time.Time, maxAge int) {
	c.Cookie(&fiber.Cookie{
		Name: name, Value: value, Path: "/", HTTPOnly: true, SameSite: "Lax",
		MaxAge: maxAge, Expires: expires,
		Secure: strings.EqualFold(c.Protocol(), "https") || strings.EqualFold(c.Get("X-Forwarded-Proto"), "https"),
	})
}

func issueMerchantCookie(c fiber.Ctx, merchant *models.Merchant, name, login string) string {
	now, ttl := time.Now(), merchantCookieTTL(name)
	claims := merchantAuthClaims{
		Purpose: name, SessionID: uuid.NewString(), MerchantID: merchant.ID,
		Epoch: merchant.TOTPEpoch, IssuedAt: now.Unix(), Login: login,
	}
	raw, err := json.Marshal(claims)
	if err != nil {
		return ""
	}
	setMerchantCookie(c, name, signedDealerSessionValue(string(raw)), now.Add(ttl), int(ttl.Seconds()))
	return claims.SessionID
}

func setMerchantSession(c fiber.Ctx, merchant *models.Merchant, login string) string {
	clearMerchantPendingTOTP(c)
	return issueMerchantCookie(c, merchant, dealerSessionCookie, login)
}

func clearDealerSessionCookie(c fiber.Ctx) {
	setMerchantCookie(c, dealerSessionCookie, "", time.Unix(1, 0), -1)
}

func clearMerchantPendingTOTP(c fiber.Ctx) {
	if c.Cookies(merchantPendingTOTPCookie) != "" {
		setMerchantCookie(c, merchantPendingTOTPCookie, "", time.Unix(1, 0), -1)
	}
}

func merchantCookieClaims(c fiber.Ctx, name string) (merchantAuthClaims, bool) {
	value, err := verifyDealerSessionValue(c.Cookies(name))
	if err != nil {
		return merchantAuthClaims{}, false
	}
	if name == dealerSessionCookie && !strings.HasPrefix(value, "{") {
		// Pre-2FA sessions carry no issuance time. Their epoch is always zero.
		id, err := uuid.Parse(value)
		return merchantAuthClaims{MerchantID: id}, err == nil && id != uuid.Nil
	}
	var claims merchantAuthClaims
	if json.Unmarshal([]byte(value), &claims) != nil || claims.Purpose != name ||
		claims.SessionID == "" || claims.MerchantID == uuid.Nil || claims.IssuedAt <= 0 {
		return merchantAuthClaims{}, false
	}
	issued, now := time.Unix(claims.IssuedAt, 0), time.Now()
	return claims, !issued.After(now) && now.Before(issued.Add(merchantCookieTTL(name)))
}

func (claims merchantAuthClaims) issuedAt() time.Time {
	if claims.IssuedAt == 0 {
		return time.Time{}
	}
	return time.Unix(claims.IssuedAt, 0)
}

// Public navigation only needs a hint. Every protected request also checks
// the active merchant and the current 2FA epoch in requireDealerMerchant.
func requireDealerSession(c fiber.Ctx) (string, bool) {
	claims, ok := merchantCookieClaims(c, dealerSessionCookie)
	if !ok {
		return "", false
	}
	return claims.MerchantID.String(), true
}

func merchantForCookie(c fiber.Ctx, service *services.MerchantService, name string) (*models.Merchant, merchantAuthClaims, bool) {
	claims, ok := merchantCookieClaims(c, name)
	if !ok || service == nil {
		return nil, merchantAuthClaims{}, false
	}
	merchant, err := service.FindByID(types.MerchantParams{Context: c.Context(), ID: &claims.MerchantID})
	if err != nil || merchant == nil || merchant.TOTPEpoch != claims.Epoch || (claims.IssuedAt == 0 && merchant.TOTPEnabled()) {
		return nil, merchantAuthClaims{}, false
	}
	return merchant, claims, true
}

func requireDealerMerchant(c fiber.Ctx, service *services.MerchantService) (*models.Merchant, bool) {
	merchant, _, ok := merchantForCookie(c, service, dealerSessionCookie)
	if !ok {
		clearDealerSessionCookie(c)
	}
	return merchant, ok
}

func continueMerchantLogin(c fiber.Ctx, merchant *models.Merchant, deps DealerDeps, login string) error {
	if !merchant.TOTPEnabled() {
		return completeMerchantLogin(c, merchant, deps, login)
	}
	if c.Cookies(dealerSessionCookie) != "" {
		clearDealerSessionCookie(c)
	}
	issueMerchantCookie(c, merchant, merchantPendingTOTPCookie, login)
	return c.Redirect().To(merchantVerifyPath)
}

func completeMerchantLogin(c fiber.Ctx, merchant *models.Merchant, deps DealerDeps, login string) error {
	setMerchantSession(c, merchant, login)
	if !strings.HasPrefix(login, "oidc:") {
		logDealerActivity(c, deps.ActivityLogRepo, &merchant.ID, "dealer", merchant.Email, "dealer.login", "success", "merchant", merchant.ID.String(), "Üye işyeri e-posta ile giriş yaptı.")
		return c.Redirect().To("/merchant/dashboard")
	}
	logDealerActivity(c, deps.ActivityLogRepo, &merchant.ID, "dealer", merchant.Email, "dealer.oidc_login", "success", "merchant", merchant.ID.String(), "Üye işyeri OIDC ile giriş yaptı.")
	if err := provisionMerchantReserve(c.Context(), merchant.ID, deps); err != nil {
		logDealerActivity(c, deps.ActivityLogRepo, &merchant.ID, "dealer", merchant.Email, "dealer.reserve_provision", "failed", "merchant", merchant.ID.String(), "Rezerv cüzdanı hazırlanamadı.")
		return redirectWithError(c, "/merchant/dashboard", "Giriş tamamlandı ancak rezerv cüzdanı hazırlanamadı. Lütfen tekrar deneyin.")
	}
	return redirectWithSuccess(c, "/merchant/dashboard", "OIDC ile giriş yapıldı.")
}

func HandleMerchantTOTPVerify(deps DealerDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		c.Set(fiber.HeaderCacheControl, "private, no-store")
		c.Set("Referrer-Policy", "no-referrer")
		merchant, pending, ok := merchantForCookie(c, deps.MerchantService, merchantPendingTOTPCookie)
		if !ok || !merchant.TOTPEnabled() {
			clearMerchantPendingTOTP(c)
			return redirectWithError(c, "/merchant/login", "Doğrulama süresi doldu. Lütfen yeniden giriş yapın.")
		}
		if c.Method() != fiber.MethodPost {
			data := dealerPageData("İki adımlı doğrulama", "merchant-2fa-verify")
			applyFlash(c, &data)
			return c.Render("dealer/merchant_2fa_verify", data, "dealer/layout")
		}
		if allowed, err := merchantTOTPAttempt(c, deps, merchant); !allowed {
			return err
		}
		code := strings.TrimSpace(string(c.Request().PostArgs().Peek("code")))
		if err := deps.MerchantService.Repo().VerifyTOTP(c.Context(), merchant, code, time.Now()); err != nil {
			message := "Doğrulama kodu geçersiz veya daha önce kullanılmış."
			if !errors.Is(err, repositories.ErrInvalidMerchantTOTP) {
				message = "Kod doğrulanamadı. Lütfen tekrar deneyin."
			}
			logDealerActivity(c, deps.ActivityLogRepo, &merchant.ID, "dealer", merchant.Email, "dealer.2fa_verify", "failed", "merchant", merchant.ID.String(), message)
			return redirectWithError(c, merchantVerifyPath, message)
		}
		logDealerActivity(c, deps.ActivityLogRepo, &merchant.ID, "dealer", merchant.Email, "dealer.2fa_verify", "success", "merchant", merchant.ID.String(), "İki adımlı doğrulama tamamlandı.")
		return completeMerchantLogin(c, merchant, deps, pending.Login)
	}
}
