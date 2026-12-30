package handlers

import (
	"crypto/hmac"
	"strconv"
	"strings"
	"time"

	"core/repositories"
	services "core/services/system"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/gofiber/fiber/v3"
)

const (
	oidcPortalSecurity    = "merchant-security"
	merchantReauthPrefix  = "enroll."
	merchantResumeCookie  = "merchant_resume_2fa"
	oidcReauthUnavailable = "Kurumsal doğrulama şu anda kullanılamıyor. Lütfen daha sonra tekrar deneyin."
)

// Keep the provider identity bound to the session without exposing a raw subject.
func merchantOIDCLogin(token *oidc.IDToken) string {
	return "oidc:" + dealerSessionSignature(token.Issuer+"\x00"+token.Subject)
}

func merchantReauthState(c fiber.Ctx, random string, now time.Time) string {
	state := merchantReauthPrefix + strconv.FormatInt(now.Unix(), 10) + "." + random
	return state + "." + dealerSessionSignature(state+"|"+c.Cookies(dealerSessionCookie))
}

func validMerchantReauth(c fiber.Ctx, state string, token *oidc.IDToken, now time.Time) bool {
	parts := strings.Split(state, ".")
	if len(parts) != 4 || parts[2] == "" || token.Subject == "" {
		return false
	}
	started, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || started > now.Unix() || now.Unix()-started > 300 {
		return false
	}
	expected := merchantReauthState(c, parts[2], time.Unix(started, 0))
	if !hmac.Equal([]byte(state), []byte(expected)) {
		return false
	}
	var claims struct {
		AuthTime int64 `json:"auth_time"`
	}
	// max_age=0 requires the provider to attest to fresh authentication.
	return token.Claims(&claims) == nil && claims.AuthTime >= started-30 && claims.AuthTime <= now.Unix()+30
}

func completeMerchantReauth(c fiber.Ctx, service *services.MerchantService, logRepo *repositories.ActivityLogRepo, state string, token *oidc.IDToken, email string) error {
	merchant, session, ok := merchantForCookie(c, service, dealerSessionCookie)
	if !ok {
		return redirectDealerLogin(c)
	}
	login := merchantOIDCLogin(token)
	// Old UUID-only sessions have no provider subject. They still require a
	// fresh, verified email on the existing merchant account.
	if merchant.TOTPEnabled() || !strings.EqualFold(merchant.Email, email) ||
		(session.Login != "" && session.Login != login) || !validMerchantReauth(c, state, token, time.Now()) {
		const message = "Kurumsal doğrulama tamamlanamadı. Aynı hesapla yeniden doğrulayın."
		logDealerActivity(c, logRepo, &merchant.ID, "dealer", merchant.Email, "dealer.oidc_reauth", "failed", "merchant", merchant.ID.String(), message)
		return redirectWithError(c, merchantSecurityURL, message)
	}
	id := setMerchantSession(c, merchant, login)
	setOIDCCookie(c, merchantResumeCookie, dealerSessionSignature("resume-enrollment:"+id))
	logDealerActivity(c, logRepo, &merchant.ID, "dealer", merchant.Email, "dealer.oidc_reauth", "success", "merchant", merchant.ID.String(), "Kurumsal hesap yeniden doğrulandı.")
	return c.Redirect().To(merchantSecurityURL)
}
