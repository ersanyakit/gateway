package handlers

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"core/models"

	"github.com/gofiber/fiber/v3"
	fiberhtml "github.com/gofiber/template/html/v3"
)

func TestCheckoutOriginFromFirstVisit(t *testing.T) {
	t.Setenv("CHECKOUT_TRUSTED_PROXY_CIDRS", "")
	f := newHistoryFixture(t)
	f.seed(t, models.PaymentSession{SessionToken: "open", Status: models.PaymentStatusPending})
	f.seed(t, models.PaymentSession{SessionToken: "old", Status: models.PaymentStatusCanceled})
	f.seed(t, models.PaymentSession{SessionToken: "fallback", Status: models.PaymentStatusPending})

	deps := PaymentHandlerDeps{PaymentRepo: f.deps.PaymentRepo}
	app := fiber.New(fiber.Config{Views: fiberhtml.New("../../views", ".html")})
	app.Use(func(c fiber.Ctx) error {
		c.RequestCtx().SetRemoteAddr(&net.TCPAddr{IP: net.ParseIP(c.Get("Test-Peer"))})
		return c.Next()
	})
	app.Get("/checkout/:token", HandleCheckout(deps))
	app.Get("/checkout/:token/status.json", HandleCheckoutStatus(deps))
	app.Post("/checkout/:token/cancel", HandleCheckoutCancel(deps))

	const first = "88.224.0.1"
	const next = "2404:6800:4008:801::2004"
	checkPublic := func(b []byte) {
		t.Helper()
		for _, private := range []string{first, next, "checkout_ip", "CheckoutIP", "checkout_country_code", "CheckoutCountryCode"} {
			if bytes.Contains(b, []byte(private)) {
				t.Fatalf("checkout visitor metadata %q in public response", private)
			}
		}
	}
	visit := func(method, path, peer, purpose string) {
		t.Helper()
		req := httptest.NewRequest(method, "/checkout/"+path, nil)
		req.Header.Set("Test-Peer", peer)
		req.Header.Set("X-Forwarded-For", "8.8.8.8")
		if purpose != "" {
			req.Header.Set("Sec-Purpose", purpose)
		}
		res, err := app.Test(req, fiber.TestConfig{Timeout: 10 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != http.StatusOK {
			t.Fatalf("%s %s returned %d, err=%v", method, path, res.StatusCode, err)
		}
		checkPublic(body)
	}
	check := func(token, ip, country string) *models.PaymentSession {
		t.Helper()
		s, err := deps.PaymentRepo.FindByToken(t.Context(), token)
		if err != nil {
			t.Fatal(err)
		}
		if s.CheckoutIP != ip || s.CheckoutCountryCode != country {
			t.Fatalf("%s origin = %q %q, want %q %q", token, s.CheckoutIP, s.CheckoutCountryCode, ip, country)
		}
		return s
	}
	visit("GET", "old", next, "")
	check("old", "", "")
	visit("GET", "open/status.json", next, "")
	visit("HEAD", "open", next, "")
	visit("GET", "open", next, "prefetch;prerender")
	check("open", "", "")
	visit("GET", "open", first, "")
	check("open", first, "TR")
	visit("GET", "open?lang=ja", next, "")
	visit("GET", "open/status.json", next, "")
	visit("POST", "open/cancel", next, "")
	s := check("open", first, "TR")
	if s.Status != models.PaymentStatusCanceled {
		t.Fatal("payment was not canceled")
	}
	for _, payload := range []any{s, v1PaymentResponseAt(*s, time.Now()), CheckoutUpdate(s)} {
		b, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		checkPublic(b)
	}
	visit("POST", "fallback/cancel", next, "")
	check("fallback", next, "TW")
}

func TestPaymentOriginView(t *testing.T) {
	for _, v := range []struct{ ip, code, country, flag string }{
		{"", "", "", ""},
		{"::1", "", "Yerel ağ", ""},
		{"127.0.0.1", "US", "Yerel ağ", ""},
		{"100.64.1.2", "", "Yerel ağ", ""},
		{"192.168.0.12", "", "Yerel ağ", ""},
		{"203.0.113.1", "ZZ", "Bilinmiyor", ""},
		{"88.224.0.1", "TR", "Türkiye", "tr"},
		{"2404:6800:4008:801::2004", "TW", "Tayvan", "tw"},
	} {
		got := paymentOriginView(models.PaymentSession{CheckoutIP: v.ip, CheckoutCountryCode: v.code})
		if got.CheckoutIP != v.ip || got.CheckoutCountry != v.country || got.CheckoutFlag != v.flag {
			t.Errorf("%+v gave %+v", v, got)
		}
	}
}
