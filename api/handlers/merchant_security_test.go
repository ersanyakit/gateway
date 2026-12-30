package handlers

import (
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"core/helpers"
	"core/models"
	"core/repositories"
	"core/services/dbmigrations/testdb"
	services "core/services/system"

	"github.com/gofiber/fiber/v3"
	fiberhtml "github.com/gofiber/template/html/v3"
	"github.com/google/uuid"
	"github.com/pquerna/otp/totp"
	"golang.org/x/crypto/bcrypt"
)

type securityTestView struct {
	fiber.Views
	data DealerPageData
}

func (v *securityTestView) Render(w io.Writer, name string, binding any, layouts ...string) error {
	v.data = binding.(DealerPageData)
	return v.Views.Render(w, name, binding, layouts...)
}

type securityTestClient struct {
	app  *fiber.App
	view *securityTestView
	id   uuid.UUID
}

func newSecurityTestClient(t *testing.T) *securityTestClient {
	t.Helper()
	t.Setenv("MASTER_KEY", "test-merchant-security")
	t.Setenv("DEALER_SESSION_SECRET", "test-merchant-session")
	db := testdb.Open(t)
	if err := db.AutoMigrate(&models.Merchant{}, &models.APIRateLimitCounter{}); err != nil {
		t.Fatal(err)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte("test-password"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	m := models.Merchant{ID: uuid.New(), Name: "Merchant", Email: "security@example.test", Password: string(hash), IsActive: true}
	if err := db.Create(&m).Error; err != nil {
		t.Fatal(err)
	}
	view := &securityTestView{Views: fiberhtml.New("../../views", ".html")}
	app := fiber.New(fiber.Config{Views: view})
	handler := HandleMerchantSecurity(DealerDeps{MerchantService: services.NewMerchantService(repositories.NewMerchantRepo(db, nil))})
	app.Get(merchantSecurityURL, handler)
	app.Post(merchantSecurityURL, handler)
	return &securityTestClient{app, view, m.ID}
}

func (s *securityTestClient) session(t *testing.T, age time.Duration) string {
	t.Helper()
	raw, err := json.Marshal(merchantAuthClaims{
		Purpose: dealerSessionCookie, Login: merchantPasswordLogin, SessionID: uuid.NewString(), MerchantID: s.id, IssuedAt: time.Now().Add(-age).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return signedDealerSessionValue(string(raw))
}

func (s *securityTestClient) request(t *testing.T, session string, form url.Values, want int) (DealerPageData, string) {
	t.Helper()
	s.view.data = DealerPageData{}
	req := httptest.NewRequest(http.MethodGet, merchantSecurityURL, nil)
	if form != nil {
		req = httptest.NewRequest(http.MethodPost, merchantSecurityURL, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	req.AddCookie(&http.Cookie{Name: dealerSessionCookie, Value: session})
	resp, err := s.app.Test(req, fiber.TestConfig{Timeout: 10 * time.Second, FailOnTimeout: true})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != want {
		t.Fatalf("%s %s returned %d, want %d", req.Method, form.Get("action"), resp.StatusCode, want)
	}
	if !strings.Contains(resp.Header.Get("Cache-Control"), "no-store") || resp.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatal("security response missing privacy headers")
	}
	if want == http.StatusTooManyRequests && resp.Header.Get("Retry-After") == "" {
		t.Fatal("missing retry delay")
	}
	data := s.view.data
	if want == http.StatusOK {
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		body := html.UnescapeString(string(raw))
		if data.ActivePanel != "security" || !strings.Contains(body, "data-merchant-security") {
			t.Fatal("wrong security view")
		}
		if form == nil && (data.TOTPSecret != "" || data.TOTPQRDataURL != "" || data.Security.SetupToken != "" || len(data.Security.RecoveryCodes) != 0 || strings.Contains(body, "data-security-private")) {
			t.Fatal("GET exposed enrollment or recovery credentials")
		}
		if data.Security.SetupToken != "" && (!strings.Contains(body, `name="setup_token" value="`+data.Security.SetupToken+`"`) ||
			!strings.Contains(body, "data-setup-key>"+data.TOTPSecret) || !strings.Contains(body, `src="data:image/png;base64,`)) {
			t.Fatal("setup form missing its enrollment ticket, manual key or QR image")
		}
		for _, code := range data.Security.RecoveryCodes {
			if !strings.Contains(body, ">"+code+"</code>") {
				t.Fatal("recovery code was not displayed")
			}
		}
	}
	for _, cookie := range resp.Cookies() {
		if cookie.Name == dealerSessionCookie {
			return data, cookie.Value
		}
	}
	return data, ""
}

func TestMerchantSecurityEnableAndDisable(t *testing.T) {
	s := newSecurityTestClient(t)
	session := s.session(t, 0)
	s.request(t, "", nil, http.StatusSeeOther)
	s.request(t, session, nil, http.StatusOK)
	setup, _ := s.request(t, session, url.Values{"action": {"setup"}}, http.StatusOK)
	if setup.TOTPSecret == "" || setup.TOTPQRDataURL == "" || setup.Security.SetupToken == "" || setup.Security.Enabled {
		t.Fatal("setup must return a QR key and ticket without enabling TOTP")
	}
	if data, _ := s.request(t, session, nil, http.StatusOK); data.Security.Enabled {
		t.Fatal("unverified enrollment persisted")
	}
	form := url.Values{"action": {"enable"}, "setup_token": {setup.Security.SetupToken}, "code": {"invalid"}}
	retry, _ := s.request(t, session, form, http.StatusOK)
	if retry.Error == "" || retry.Security.SetupToken != setup.Security.SetupToken || retry.Security.Enabled || len(retry.Security.RecoveryCodes) != 0 {
		t.Fatal("invalid code must preserve only the unverified setup")
	}
	code, err := totp.GenerateCode(setup.TOTPSecret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	form.Set("code", code)
	enabled, current := s.request(t, session, form, http.StatusOK)
	if !enabled.Security.Enabled || len(enabled.Security.RecoveryCodes) != 8 || enabled.TOTPSecret != "" || enabled.Security.SetupToken != "" || current == "" {
		t.Fatal("successful enrollment must replace setup credentials with recovery codes and rotate the session")
	}
	s.request(t, session, nil, http.StatusSeeOther)
	if data, _ := s.request(t, current, nil, http.StatusOK); !data.Security.Enabled || data.Security.Remaining != 8 {
		t.Fatal("GET must show the enabled state and remaining count")
	}
	if replay, _ := s.request(t, current, form, http.StatusOK); replay.Error == "" || len(replay.Security.RecoveryCodes) != 0 {
		t.Fatal("repeated enable disclosed recovery codes")
	}
	disable := url.Values{"action": {"disable"}, "code": {code}}
	if denied, _ := s.request(t, current, disable, http.StatusOK); !denied.Security.Enabled || !denied.Security.DisableOpen || denied.Error == "" {
		t.Fatal("setup code was reusable for disabling TOTP")
	}
	disable.Set("code", enabled.Security.RecoveryCodes[0])
	_, replacement := s.request(t, current, disable, http.StatusSeeOther)
	s.request(t, current, nil, http.StatusSeeOther)
	if data, _ := s.request(t, replacement, nil, http.StatusOK); data.Security.Enabled || data.Security.Remaining != 0 {
		t.Fatal("disable left an active factor")
	}
}

func TestMerchantSecuritySetupTicket(t *testing.T) {
	s := newSecurityTestClient(t)
	session := s.session(t, merchantSetupTTL+time.Minute)
	setup := url.Values{"action": {"setup"}}
	if data, _ := s.request(t, session, setup, http.StatusOK); !data.Security.Reauthenticate || data.Error == "" || data.TOTPSecret != "" || data.Security.SetupToken != "" {
		t.Fatal("an old session obtained a setup key without reauthentication")
	}
	setup.Set("password", "test-password")
	data, _ := s.request(t, session, setup, http.StatusOK)
	token := data.Security.SetupToken
	raw, err := helpers.DecryptSecret(token)
	if err != nil {
		t.Fatal(err)
	}
	var proof merchantEnrollment
	if err := json.Unmarshal([]byte(raw), &proof); err != nil {
		t.Fatal(err)
	}
	proof.ExpiresAt = time.Now().Add(-time.Minute).Unix()
	expired, err := json.Marshal(proof)
	if err != nil {
		t.Fatal(err)
	}
	expiredToken, err := helpers.EncryptSecret(string(expired))
	if err != nil {
		t.Fatal(err)
	}
	code, err := totp.GenerateCode(data.TOTPSecret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, session, token string }{
		{"other session", s.session(t, 0), token},
		{"tampered", session, token[4:]},
		{"expired", session, expiredToken},
	} {
		form := url.Values{"action": {"enable"}, "setup_token": {tc.token}, "code": {code}}
		bad, cookie := s.request(t, tc.session, form, http.StatusOK)
		if bad.Error == "" || bad.Security.Enabled || bad.TOTPSecret != "" || bad.Security.SetupToken != "" || len(bad.Security.RecoveryCodes) != 0 || cookie != "" {
			t.Fatalf("%s ticket granted access or exposed credentials", tc.name)
		}
	}
}

func TestMerchantSecurityAttemptsSharedAcrossSessions(t *testing.T) {
	s := newSecurityTestClient(t)
	session := s.session(t, 0)
	for range 8 {
		s.request(t, session, url.Values{"action": {"enable"}, "code": {"invalid"}}, http.StatusOK)
	}
	other := s.session(t, 0)
	s.request(t, other, url.Values{"action": {"setup"}}, http.StatusTooManyRequests)
	s.request(t, other, nil, http.StatusOK)
}
