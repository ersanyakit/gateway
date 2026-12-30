package handlers

import (
	"crypto/hmac"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"core/helpers"
	"core/models"
	"core/repositories"
	"core/types"

	"github.com/gofiber/fiber/v3"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
)

const (
	merchantSecurityURL = "/merchant/dashboard/settings/security"
	merchantSetupTTL    = 10 * time.Minute
)

type MerchantSecurityView struct {
	Enabled        bool
	Reauthenticate bool
	PasswordLogin  bool
	ProviderReady  bool
	LegacyLogin    bool
	DisableOpen    bool
	Remaining      int
	SessionExpiry  string
	SetupToken     string
	RecoveryCodes  []string
}

// Bind the short-lived enrollment to this session without persisting an unverified key.
type merchantEnrollment struct {
	Session   string
	ExpiresAt int64
	OTPURL    string
}

func merchantSetupKey(c fiber.Ctx, merchant *models.Merchant, now time.Time, start bool) (*otp.Key, string, error) {
	session := dealerSessionSignature("merchant-enrollment:" + c.Cookies(dealerSessionCookie))
	if start {
		key, err := totp.Generate(totp.GenerateOpts{Issuer: "Gateway", AccountName: merchant.Email})
		if err != nil {
			return nil, "", err
		}
		raw, err := json.Marshal(merchantEnrollment{session, now.Add(merchantSetupTTL).Unix(), key.URL()})
		if err != nil {
			return nil, "", err
		}
		token, err := helpers.EncryptSecret(string(raw))
		return key, token, err
	}
	token := string(c.Request().PostArgs().Peek("setup_token"))
	if len(token) == 0 || len(token) > 4096 {
		return nil, "", errors.New("invalid enrollment token")
	}
	raw, err := helpers.DecryptSecret(token)
	var proof merchantEnrollment
	if err != nil || json.Unmarshal([]byte(raw), &proof) != nil || proof.Session != session || now.Unix() >= proof.ExpiresAt {
		return nil, "", errors.New("invalid or expired enrollment")
	}
	key, err := otp.NewKeyFromURL(proof.OTPURL)
	return key, token, err
}

// Share the attempt budget between portal aliases, sessions and application instances.
func merchantTOTPAttempt(c fiber.Ctx, deps DealerDeps, merchant *models.Merchant) (bool, error) {
	key := dealerSessionSignature("merchant-2fa:" + merchant.ID.String())
	allowed, err := repositories.NewAPIRateLimitRepo(deps.MerchantService.Repo().DB()).Allow(c.Context(), key, 8, time.Minute)
	if err != nil {
		return false, c.Status(fiber.StatusServiceUnavailable).SendString("Doğrulama şu anda kullanılamıyor. Lütfen tekrar deneyin.")
	}
	if !allowed {
		c.Set(fiber.HeaderRetryAfter, "60")
		return false, c.Status(fiber.StatusTooManyRequests).SendString("Çok fazla doğrulama denemesi yaptınız. Bir dakika sonra tekrar deneyin.")
	}
	return true, nil
}

func HandleMerchantSecurity(deps DealerDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		c.Set(fiber.HeaderCacheControl, "private, no-store")
		c.Set("Referrer-Policy", "no-referrer")
		merchant, session, ok := merchantForCookie(c, deps.MerchantService, dealerSessionCookie)
		if !ok {
			clearDealerSessionCookie(c)
			return redirectDealerLogin(c)
		}
		data := dealerPageData("Güvenlik Ayarları", "dashboard")
		fillDealerMerchant(&data, merchant)
		data.ActivePanel = "security"
		applyFlash(c, &data)
		now := time.Now()
		issued := session.issuedAt()
		view := &data.Security
		view.PasswordLogin = session.Login == merchantPasswordLogin
		view.LegacyLogin = session.Login == ""
		_, view.ProviderReady = configuredOIDCLogin()
		view.Reauthenticate = now.Sub(issued) >= merchantSetupTTL
		render := func() error {
			view.Enabled = merchant.TOTPEnabled()
			view.Remaining = merchant.RecoveryCodesRemaining()
			if !issued.IsZero() {
				view.SessionExpiry = issued.Add(merchantSessionTTL).UTC().Format("02.01.2006 15:04 UTC")
			}
			return c.Render("dealer/dashboard", data, "dealer/layout")
		}
		form := c.Request().PostArgs()
		action := string(form.Peek("action"))
		if c.Method() != fiber.MethodPost {
			resume := c.Cookies(merchantResumeCookie)
			if resume != "" {
				clearOIDCCookie(c, merchantResumeCookie)
			}
			expected := dealerSessionSignature("resume-enrollment:" + session.SessionID)
			if c.Method() != fiber.MethodGet || view.Reauthenticate || !strings.HasPrefix(session.Login, "oidc:") ||
				!hmac.Equal([]byte(resume), []byte(expected)) {
				return render()
			}
			action = "setup"
		} else if allowed, err := merchantTOTPAttempt(c, deps, merchant); !allowed {
			return err
		}
		code := strings.TrimSpace(string(form.Peek("code")))
		repo := deps.MerchantService.Repo()
		audit := func(event, status, message string) {
			logDealerActivity(c, deps.ActivityLogRepo, &merchant.ID, "dealer", merchant.Email,
				"dealer.2fa_"+event, status, "merchant", merchant.ID.String(), message)
		}
		fail := func(message string) error {
			data.Error = message
			audit("settings", "failed", message)
			return render()
		}
		switch action {
		case "setup", "enable":
			if merchant.TOTPEnabled() {
				return fail("İki adımlı doğrulama zaten açık.")
			}
			if action == "setup" && view.Reauthenticate {
				if !view.PasswordLogin {
					return startOIDCLogin(c, oidcPortalSecurity)
				}
				password := string(form.Peek("password"))
				account, err := deps.MerchantService.Authenticate(types.MerchantParams{
					Context: c.Context(), Email: &merchant.Email, Password: &password,
				})
				if err != nil || account.ID != merchant.ID {
					return fail("Şifreniz doğrulanamadı. Tekrar deneyin veya yeniden giriş yapın.")
				}
			}
			key, token, err := merchantSetupKey(c, merchant, now, action == "setup")
			if err != nil {
				return fail("Kurulum başlatılamadı veya süresi doldu. Lütfen kurulumu yeniden başlatın.")
			}
			if action == "enable" {
				codes, err := repo.EnableTOTP(c.Context(), merchant, key.Secret(), code, now)
				if err == nil {
					setMerchantSession(c, merchant, session.Login)
					issued = now
					view.RecoveryCodes = codes
					audit("enable", "success", "İki adımlı doğrulama açıldı.")
					return render()
				}
				if !errors.Is(err, repositories.ErrInvalidMerchantTOTP) {
					return fail("İki adımlı doğrulama açılamadı. Lütfen tekrar deneyin.")
				}
				data.Error = "Kod doğrulanamadı. Uygulamadaki güncel altı haneli kodu girin."
				audit("enable", "failed", data.Error)
			}
			data.TOTPSecret = key.Secret()
			data.TOTPQRDataURL = totpQRDataURL(key.URL())
			view.SetupToken = token
			return render()
		case "disable":
			if !merchant.TOTPEnabled() {
				return fail("İki adımlı doğrulama zaten kapalı.")
			}
			if err := repo.DisableTOTP(c.Context(), merchant, code, now); err != nil {
				view.DisableOpen = true
				if errors.Is(err, repositories.ErrInvalidMerchantTOTP) {
					return fail("Kod geçersiz veya kullanılmış. Yeni bir kod girin.")
				}
				return fail("İki adımlı doğrulama kapatılamadı. Lütfen tekrar deneyin.")
			}
			setMerchantSession(c, merchant, session.Login)
			audit("disable", "success", "İki adımlı doğrulama kapatıldı.")
			return redirectWithSuccess(c, merchantSecurityURL, "İki adımlı doğrulama kapatıldı.")
		default:
			return c.SendStatus(fiber.StatusBadRequest)
		}
	}
}
