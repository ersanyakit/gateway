package handlers

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/coreos/go-oidc/v3/oidc/oidctest"
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
)

const merchantTestCallback = "https://portal.test/auth/oidc/callback"

// Exercise discovery, authorization, code exchange and signature verification on
// loopback. Only fresh authorization requests can alter the identity or auth_time.
func merchantTestIssuer(t *testing.T, email string, onReauth func(map[string]any)) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	const clientID = "portal-test"
	const kid = "test-signing-key"
	var codes sync.Map
	mux := http.NewServeMux()
	mux.Handle("/keys", &oidctest.Server{PublicKeys: []oidctest.PublicKey{
		{PublicKey: key.Public(), KeyID: kid, Algorithm: oidc.ES256},
	}})
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		base := "http://" + r.Host
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": base, "authorization_endpoint": base + "/authorize", "token_endpoint": base + "/token",
			"jwks_uri": base + "/keys", "id_token_signing_alg_values_supported": []string{oidc.ES256},
		})
	})
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("client_id") != clientID || q.Get("redirect_uri") != merchantTestCallback ||
			q.Get("response_type") != "code" || q.Get("nonce") == "" || q.Get("state") == "" {
			http.Error(w, "invalid authorization request", 400)
			return
		}
		now := time.Now()
		claims := map[string]any{
			"iss": "http://" + r.Host, "sub": "merchant-subject", "aud": clientID,
			"email": email, "email_verified": true, "nonce": q.Get("nonce"),
			"iat": now.Unix(), "exp": now.Add(time.Minute).Unix(), "auth_time": now.Unix(),
		}
		if q.Get("max_age") == "0" && onReauth != nil {
			onReauth(claims)
		}
		raw, err := json.Marshal(claims)
		if err != nil {
			http.Error(w, "invalid claims", 500)
			return
		}
		code := uuid.NewString()
		codes.Store(code, oidctest.SignIDToken(key, kid, oidc.ES256, string(raw)))
		values := url.Values{"state": {q.Get("state")}, "code": {code}}
		http.Redirect(w, r, merchantTestCallback+"?"+values.Encode(), http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		token, ok := codes.LoadAndDelete(r.PostFormValue("code"))
		if !ok || r.PostFormValue("grant_type") != "authorization_code" || r.PostFormValue("redirect_uri") != merchantTestCallback {
			http.Error(w, "invalid code exchange", 400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "test", "token_type": "Bearer", "id_token": token})
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	t.Setenv("OIDC_AUTHORITY", server.URL)
	t.Setenv("OIDC_CLIENT_ID", clientID)
	t.Setenv("OIDC_CLIENT_SECRET", "mock-client-secret")
	t.Setenv("OIDC_REDIRECT_URI", merchantTestCallback)
	t.Setenv("OIDC_PROVIDER_NAME", "Test Identity")
	t.Setenv("OIDC_PROMPT", "")
	return server.URL
}

type merchantOIDCClient struct {
	app    *fiber.App
	issuer string
	jar    *cookiejar.Jar
}

func (b *merchantOIDCClient) request(t *testing.T, path string, form url.Values, want int) (*http.Response, string) {
	t.Helper()
	method := http.MethodGet
	if form != nil {
		method = http.MethodPost
	}
	req := httptest.NewRequest(method, "https://portal.test"+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, cookie := range b.jar.Cookies(req.URL) {
		req.AddCookie(cookie)
	}
	resp, err := b.app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b.jar.SetCookies(req.URL, resp.Cookies())
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != want {
		t.Fatalf("%s %s returned %d, want %d (read error %v)", method, req.URL.Path, resp.StatusCode, want, err)
	}
	if path == merchantSecurityURL && (strings.Contains(string(body), `type="password"`) || strings.Contains(string(body), `name="password"`)) {
		t.Fatal("OIDC enrollment displayed a local password field")
	}
	return resp, string(body)
}

func (b *merchantOIDCClient) authorize(t *testing.T, setup bool) *http.Response {
	t.Helper()
	path, want := "/auth/oidc/login", "/merchant/dashboard"
	var form url.Values
	if setup {
		path, want = merchantSecurityURL, merchantSecurityURL
		form = url.Values{"action": {"setup"}}
	}
	begin, _ := b.request(t, path, form, http.StatusSeeOther)
	target, err := begin.Location()
	if err != nil || target.Scheme+"://"+target.Host+target.Path != b.issuer+"/authorize" {
		t.Fatal("expected a redirect to the local identity provider")
	}
	q := target.Query()
	if setup && (q.Get("prompt") != "login" || q.Get("max_age") != "0") {
		t.Fatal("enrollment must request fresh provider authentication")
	}
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	authorization, err := client.Get(target.String())
	if err != nil {
		t.Fatal(err)
	}
	authorization.Body.Close()
	redirect, err := authorization.Location()
	if err != nil || redirect.Scheme+"://"+redirect.Host+redirect.Path != merchantTestCallback {
		t.Fatal("invalid provider callback")
	}
	callback, _ := b.request(t, redirect.RequestURI(), nil, http.StatusSeeOther)
	if callback.Header.Get("Location") != want {
		t.Fatalf("expected callback to return to %s", want)
	}
	return callback
}

func TestMerchantOIDCReauthentication(t *testing.T) {
	for _, tc := range []struct {
		name   string
		legacy bool
		change func(map[string]any)
	}{
		{"legacy account", true, nil},
		{"returning OIDC account", false, nil},
		{"different email", true, func(c map[string]any) { c["email"] = "other@example.test" }},
		{"different subject", false, func(c map[string]any) { c["sub"] = "different-subject" }},
		{"old provider authentication", true, func(c map[string]any) { c["auth_time"] = time.Now().Add(-time.Hour).Unix() }},
		{"future authentication time", false, func(c map[string]any) { c["auth_time"] = time.Now().Add(time.Hour).Unix() }},
		{"missing authentication time", true, func(c map[string]any) { delete(c, "auth_time") }},
		{"wrong nonce", true, func(c map[string]any) { c["nonce"] = "wrong" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, deps, merchant := merchantAuthFixture(t)
			app.Get("/auth/oidc/login", HandleOIDCLogin())
			app.Get("/auth/oidc/callback", HandleOIDCCallback(deps.MerchantService, deps.ActivityLogRepo, deps))
			app.Get(merchantSecurityURL, HandleMerchantSecurity(deps))
			app.Post(merchantSecurityURL, HandleMerchantSecurity(deps))
			jar, err := cookiejar.New(nil)
			if err != nil {
				t.Fatal(err)
			}
			client := merchantOIDCClient{app, merchantTestIssuer(t, merchant.Email, tc.change), jar}
			session := signedDealerSessionValue(merchant.ID.String())
			if !tc.legacy {
				login := client.authorize(t, false)
				cookie := merchantAuthCookie(t, login, dealerSessionCookie, merchantSessionTTL)
				raw, err := verifyDealerSessionValue(cookie.Value)
				var claims merchantAuthClaims
				if err != nil || json.Unmarshal([]byte(raw), &claims) != nil || claims.MerchantID != merchant.ID ||
					!strings.HasPrefix(claims.Login, "oidc:") || strings.Contains(raw, "merchant-subject") {
					t.Fatal("normal OIDC callback did not bind the session to the provider identity")
				}
				// Age the actual signed-in session beyond the enrollment freshness window.
				claims.IssuedAt = time.Now().Add(-merchantSetupTTL - time.Minute).Unix()
				aged, err := json.Marshal(claims)
				if err != nil {
					t.Fatal(err)
				}
				session = signedDealerSessionValue(string(aged))
			}
			portal, _ := url.Parse(merchantTestCallback)
			jar.SetCookies(portal, []*http.Cookie{{Name: dealerSessionCookie, Value: session, Path: "/"}})
			_, before := client.request(t, merchantSecurityURL, nil, 200)
			if strings.Contains(before, "data-setup-key") || !strings.Contains(before, "Test Identity ile doğrula") {
				t.Fatal("expected provider verification before showing the enrollment key")
			}
			client.authorize(t, true)
			resp, html := client.request(t, merchantSecurityURL, nil, 200)
			wantSetup := tc.change == nil
			if strings.Contains(html, "data-setup-key") != wantSetup || strings.Contains(html, `name="setup_token"`) != wantSetup ||
				!strings.Contains(resp.Header.Get("Cache-Control"), "no-store") {
				t.Fatalf("unexpected security page after callback (want setup %t)", wantSetup)
			}
			if wantSetup {
				_, again := client.request(t, merchantSecurityURL, nil, 200)
				if strings.Contains(again, "data-setup-key") {
					t.Fatal("reloading settings repeated enrollment")
				}
			}
		})
	}
}
