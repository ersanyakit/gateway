package handlers

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"core/models"
	"core/repositories"
	"core/services/dbmigrations/testdb"
	services "core/services/system"
	"core/types"

	"github.com/gofiber/fiber/v3"
	fiberhtml "github.com/gofiber/template/html/v3"
	"github.com/google/uuid"
	"github.com/pquerna/otp/totp"
	"golang.org/x/crypto/bcrypt"
)

const merchantAuthPassword = "test-merchant-password"

func merchantAuthFixture(t *testing.T) (*fiber.App, DealerDeps, *models.Merchant) {
	t.Helper()
	t.Setenv("MASTER_KEY", "merchant-login-test-key")
	t.Setenv("DEALER_SESSION_SECRET", "merchant-login-session-test")
	db := testdb.Open(t)
	if err := db.AutoMigrate(&models.Merchant{}, &models.ActivityLog{}, &models.APIRateLimitCounter{}); err != nil {
		t.Fatal(err)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(merchantAuthPassword), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	m := &models.Merchant{ID: uuid.New(), Email: "merchant@example.test", Password: string(hash), IsActive: true}
	if err := db.Create(m).Error; err != nil {
		t.Fatal(err)
	}
	deps := DealerDeps{
		MerchantService: services.NewMerchantService(repositories.NewMerchantRepo(db, nil)),
		ActivityLogRepo: repositories.NewActivityLogRepo(db),
	}
	app := fiber.New(fiber.Config{Views: fiberhtml.New("../../views", ".html")})
	app.Post("/merchant/login", HandleDealerLoginSubmit(deps.MerchantService, deps.ActivityLogRepo))
	app.Get("/merchant/logout", HandleDealerLogout(deps.MerchantService, deps.ActivityLogRepo))
	app.Get(merchantVerifyPath, HandleMerchantTOTPVerify(deps))
	app.Post(merchantVerifyPath, HandleMerchantTOTPVerify(deps))
	app.Get("/protected", func(c fiber.Ctx) error {
		if _, ok := requireDealerMerchant(c, deps.MerchantService); !ok {
			return c.SendStatus(401)
		}
		if claims, _ := merchantCookieClaims(c, dealerSessionCookie); claims.issuedAt().IsZero() {
			return c.SendString("legacy")
		}
		return c.SendString("current")
	})
	// Enter the callback after the identity provider has verified the email.
	app.Get("/oidc", func(c fiber.Ctx) error {
		merchant, err := findOrCreateOIDCMerchant(c, deps.MerchantService, &oidcUserInfo{Email: m.Email})
		if err != nil {
			return err
		}
		return continueMerchantLogin(c, merchant, deps, "oidc:test-account")
	})
	return app, deps, m
}

func merchantAuthRequest(t *testing.T, app *fiber.App, path string, form url.Values, status int, location string, cookies ...*http.Cookie) (*http.Response, string) {
	t.Helper()
	method := http.MethodGet
	if form != nil {
		method = http.MethodPost
	}
	req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, cookie := range cookies {
		req.AddCookie(cookie)
	}
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != status || resp.Header.Get("Location") != location {
		t.Fatalf("%s %s: got %d %q, want %d %q", method, path, resp.StatusCode, resp.Header.Get("Location"), status, location)
	}
	return resp, string(body)
}

func merchantAuthCookie(t *testing.T, resp *http.Response, name string, ttl time.Duration) *http.Cookie {
	t.Helper()
	for _, cookie := range resp.Cookies() {
		if cookie.Name == name {
			if !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode ||
				(ttl > 0 && (cookie.Value == "" || cookie.MaxAge != int(ttl.Seconds()))) ||
				(ttl == 0 && cookie.Value != "") {
				t.Fatalf("unexpected %s cookie attributes", name)
			}
			return cookie
		}
	}
	t.Fatalf("missing %s cookie", name)
	return nil
}

func enableMerchantLoginTOTP(t *testing.T, deps DealerDeps, m *models.Merchant) (string, []string) {
	t.Helper()
	key, err := totp.Generate(totp.GenerateOpts{Issuer: "Test", AccountName: m.Email})
	if err != nil {
		t.Fatal(err)
	}
	earlier := time.Now().Add(-2 * time.Minute)
	code, err := totp.GenerateCode(key.Secret(), earlier)
	if err != nil {
		t.Fatal(err)
	}
	recovery, err := deps.MerchantService.Repo().EnableTOTP(t.Context(), m, key.Secret(), code, earlier)
	if err != nil {
		t.Fatal(err)
	}
	return key.Secret(), recovery
}

func TestMerchantLoginSessionEpochAndTOTP(t *testing.T) {
	app, deps, m := merchantAuthFixture(t)
	form := url.Values{"email": {m.Email}, "password": {merchantAuthPassword}}
	legacy := &http.Cookie{Name: dealerSessionCookie, Value: signedDealerSessionValue(m.ID.String())}
	if _, body := merchantAuthRequest(t, app, "/protected", nil, 200, "", legacy); body != "legacy" {
		t.Fatal("legacy session acquired a fresh timestamp")
	}
	login, _ := merchantAuthRequest(t, app, "/merchant/login", form, 303, "/merchant/dashboard")
	before := merchantAuthCookie(t, login, dealerSessionCookie, merchantSessionTTL)
	second, _ := merchantAuthRequest(t, app, "/merchant/login", form, 303, "/merchant/dashboard")
	if merchantAuthCookie(t, second, dealerSessionCookie, merchantSessionTTL).Value == before.Value {
		t.Fatal("independent logins shared the same session")
	}
	if _, body := merchantAuthRequest(t, app, "/protected", nil, 200, "", before); body != "current" {
		t.Fatal("session missing its issuance time")
	}

	secret, recovery := enableMerchantLoginTOTP(t, deps, m)
	merchantAuthRequest(t, app, "/protected", nil, 401, "", before)
	merchantAuthRequest(t, app, "/protected", nil, 401, "", legacy)
	login, _ = merchantAuthRequest(t, app, "/merchant/login", form, 303, merchantVerifyPath, before)
	merchantAuthCookie(t, login, dealerSessionCookie, 0)
	pending := merchantAuthCookie(t, login, merchantPendingTOTPCookie, merchantPendingTOTPTTL)
	merchantAuthRequest(t, app, "/protected", nil, 401, "", &http.Cookie{Name: dealerSessionCookie, Value: pending.Value})
	failure, _ := merchantAuthRequest(t, app, merchantVerifyPath, url.Values{"code": {"wrong"}}, 303, merchantVerifyPath, pending)
	page, html := merchantAuthRequest(t, app, merchantVerifyPath, nil, 200, "", pending, merchantAuthCookie(t, failure, flashErrorCookie, 120*time.Second))
	if !strings.Contains(page.Header.Get("Cache-Control"), "no-store") || page.Header.Get("Referrer-Policy") != "no-referrer" ||
		!strings.Contains(html, `name="code"`) || !strings.Contains(html, "geçersiz") || strings.Contains(html, secret) {
		t.Fatal("verification form did not render a safe retry")
	}

	code, err := totp.GenerateCode(secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	submit := url.Values{"code": {code}}
	verified, _ := merchantAuthRequest(t, app, merchantVerifyPath, submit, 303, "/merchant/dashboard", pending)
	merchantAuthCookie(t, verified, merchantPendingTOTPCookie, 0)
	session := merchantAuthCookie(t, verified, dealerSessionCookie, merchantSessionTTL)
	merchantAuthRequest(t, app, "/protected", nil, 200, "", session)
	merchantAuthRequest(t, app, merchantVerifyPath, submit, 303, merchantVerifyPath, pending)
	merchantAuthRequest(t, app, merchantVerifyPath, nil, 303, "/merchant/login", &http.Cookie{Name: merchantPendingTOTPCookie, Value: session.Value})
	logout, _ := merchantAuthRequest(t, app, "/merchant/logout", nil, 303, "/merchant/login", session, pending)
	merchantAuthCookie(t, logout, dealerSessionCookie, 0)
	merchantAuthCookie(t, logout, merchantPendingTOTPCookie, 0)

	current, err := deps.MerchantService.FindByID(types.MerchantParams{ID: &m.ID, Context: t.Context()})
	if err != nil {
		t.Fatal(err)
	}
	if err = deps.MerchantService.Repo().DisableTOTP(t.Context(), current, recovery[0], time.Now()); err != nil {
		t.Fatal(err)
	}
	merchantAuthRequest(t, app, "/protected", nil, 401, "", session)
	merchantAuthRequest(t, app, "/protected", nil, 401, "", legacy)
	merchantAuthRequest(t, app, merchantVerifyPath, nil, 303, "/merchant/login", pending)
}

func TestMerchantOIDCTOTPBeforeReserveAndRecoveryCode(t *testing.T) {
	app, deps, m := merchantAuthFixture(t)
	_, recovery := enableMerchantLoginTOTP(t, deps, m)
	start, _ := merchantAuthRequest(t, app, "/oidc", nil, 303, merchantVerifyPath)
	pending := merchantAuthCookie(t, start, merchantPendingTOTPCookie, merchantPendingTOTPTTL)
	for _, cookie := range start.Cookies() {
		if cookie.Name == dealerSessionCookie {
			t.Fatal("OIDC issued a full session before verification")
		}
	}
	events, err := deps.ActivityLogRepo.List(t.Context(), 20)
	if err != nil || len(events) != 0 {
		t.Fatal("login or reserve activity before verification")
	}
	submit := url.Values{"code": {recovery[0]}}
	success, _ := merchantAuthRequest(t, app, merchantVerifyPath, submit, 303, "/merchant/dashboard", pending)
	merchantAuthCookie(t, success, dealerSessionCookie, merchantSessionTTL)
	if !strings.Contains(flashCookieValue(merchantAuthCookie(t, success, flashErrorCookie, 120*time.Second).Value), "rezerv") {
		t.Fatal("missing reserve service was not reported after the verified login")
	}
	merchantAuthRequest(t, app, merchantVerifyPath, submit, 303, merchantVerifyPath, pending)
}

func TestMerchantAuthSignedCookieLifetime(t *testing.T) {
	app, deps, m := merchantAuthFixture(t)
	enableMerchantLoginTOTP(t, deps, m)
	for _, name := range []string{dealerSessionCookie, merchantPendingTOTPCookie} {
		for _, issued := range []time.Time{time.Now().Add(-merchantCookieTTL(name)), time.Now().Add(time.Hour)} {
			claims := merchantAuthClaims{Purpose: name, SessionID: uuid.NewString(), MerchantID: m.ID, Epoch: m.TOTPEpoch, IssuedAt: issued.Unix()}
			raw, err := json.Marshal(claims)
			if err != nil {
				t.Fatal(err)
			}
			cookie := &http.Cookie{Name: name, Value: signedDealerSessionValue(string(raw))}
			if name == dealerSessionCookie {
				merchantAuthRequest(t, app, "/protected", nil, 401, "", cookie)
			} else {
				merchantAuthRequest(t, app, merchantVerifyPath, nil, 303, "/merchant/login", cookie)
			}
		}
	}
}

func TestMerchantLoginRejectsInactiveAccountDuringVerification(t *testing.T) {
	app, deps, m := merchantAuthFixture(t)
	_, recovery := enableMerchantLoginTOTP(t, deps, m)
	start, _ := merchantAuthRequest(t, app, "/oidc", nil, 303, merchantVerifyPath)
	pending := merchantAuthCookie(t, start, merchantPendingTOTPCookie, merchantPendingTOTPTTL)
	if err := deps.MerchantService.Repo().DB().Model(m).Update("is_active", false).Error; err != nil {
		t.Fatal(err)
	}
	failed, _ := merchantAuthRequest(t, app, merchantVerifyPath, url.Values{"code": {recovery[0]}}, 303, "/merchant/login", pending)
	merchantAuthCookie(t, failed, merchantPendingTOTPCookie, 0)
	for _, cookie := range failed.Cookies() {
		if cookie.Name == dealerSessionCookie && cookie.Value != "" {
			t.Fatal("disabled merchant received a session")
		}
	}
}
