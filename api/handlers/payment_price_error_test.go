package handlers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"core/asset"
	"core/models"

	"github.com/gofiber/fiber/v3"
	fiberhtml "github.com/gofiber/template/html/v3"
	"github.com/google/uuid"
)

type offlinePriceOracle struct{ calls int }

func (o *offlinePriceOracle) Price(context.Context, string, string) (*big.Rat, error) {
	o.calls++
	return nil, &url.Error{
		Op:  "Get",
		URL: "https://provider.invalid/quote?key=secret-token",
		Err: errors.New("private upstream failure"),
	}
}

func assertPrivatePriceErrorHidden(t *testing.T, text string) {
	t.Helper()
	for _, detail := range []string{"provider.invalid", "secret-token", "private upstream failure"} {
		if strings.Contains(text, detail) {
			t.Errorf("provider detail %q leaked", detail)
		}
	}
}

func TestCheckoutPriceError(t *testing.T) {
	registry := asset.NewRegistry()
	registry.Register(asset.NewBTC())
	future := time.Now().Add(10 * time.Minute)
	session := &models.PaymentSession{
		ID:           uuid.New(),
		SessionToken: "offline",
		Amount:       "10",
		Currency:     "USD",
		Status:       models.PaymentStatusPending,
		ExpiresAt:    &future,
		Wallet:       models.Wallet{BitcoinAddress: "bc1qw508d6qejxtdg4y5r3zarvary0c5xw7kygt080"},
	}
	repo := &fakePaymentSessionRepo{sessions: []*models.PaymentSession{session}}
	oracle := &offlinePriceOracle{}
	app := fiber.New(fiber.Config{Views: fiberhtml.New("../../views", ".html")})
	app.Post("/checkout/:token/select", HandleCheckoutSelectAsset(PaymentHandlerDeps{
		PaymentRepo:   repo,
		AssetRegistry: registry,
		PriceOracle:   oracle,
	}))

	var previous string
	for _, lang := range []string{"tr", "en"} {
		req := httptest.NewRequest(http.MethodPost, "/checkout/offline/select?lang="+lang, strings.NewReader("chain_id=0&symbol=BTC"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != fiber.StatusServiceUnavailable {
			t.Errorf("%s status = %d, want 503", lang, resp.StatusCode)
		}
		assertPrivatePriceErrorHidden(t, string(body))
		header, _, _ := strings.Cut(string(body), `<section class="crypto-selection-panel">`)
		_, alert, _ := strings.Cut(header, `<div class="crypto-alert">`)
		message, _, found := strings.Cut(alert, "</div>")
		if !found || strings.TrimSpace(message) == "" || message == previous {
			t.Errorf("%s missing localized checkout error", lang)
		}
		previous = message
	}
	if oracle.calls != 2 || repo.selectCalls != 0 || len(repo.quotes) != 0 || session.Status != models.PaymentStatusPending {
		t.Errorf("unexpected checkout state: price calls=%d selections=%d quotes=%d status=%s", oracle.calls, repo.selectCalls, len(repo.quotes), session.Status)
	}
}

func TestPaymentCreatePriceError(t *testing.T) {
	for _, tc := range []struct {
		path, field string
		mode        paymentCreateMode
	}{
		{"/payments/create", "error", paymentCreateModeLegacy},
		{"/api/v1/payment/create", "message", paymentCreateModeV1},
	} {
		t.Run(strings.TrimPrefix(tc.path, "/"), func(t *testing.T) {
			registry := asset.NewRegistry()
			registry.Register(asset.NewBTC())
			deps, wallets, payments, keys := newPaymentCreateHandlerTestDeps(nil, registry)
			oracle := &offlinePriceOracle{}
			deps.PriceOracle = oracle
			app := fiber.New()
			app.Post(tc.path, handlePaymentCreate(deps, tc.mode))
			const payload = `{"order_id":"offline","amount":"10","currency":"USD","chain_id":0,"symbol":"BTC"}`
			status, body := performPaymentCreateRequest(t, app, tc.path, payload, "price-offline")
			message, _ := body[tc.field].(string)
			if status != fiber.StatusServiceUnavailable || strings.TrimSpace(message) == "" {
				t.Errorf("expected 503 and nonempty %s, got %d %v", tc.field, status, body)
			}
			assertPrivatePriceErrorHidden(t, fmt.Sprint(body))
			if oracle.calls != 1 || wallets.createCalls != 0 || payments.createCalls != 0 || payments.selectCalls != 0 || len(payments.quotes) != 0 {
				t.Errorf("unexpected price/wallet/payment/selection/quote counts: %d/%d/%d/%d/%d", oracle.calls, wallets.createCalls, payments.createCalls, payments.selectCalls, len(payments.quotes))
			}
			if keys.failCalls != 1 || len(keys.records) != 1 {
				t.Fatalf("idempotency failures/records = %d/%d, want 1/1", keys.failCalls, len(keys.records))
			}
			for _, record := range keys.records {
				assertPrivatePriceErrorHidden(t, record.Error+record.ResponseBody)
				if record.Status != models.IdempotencyStatusFailed || record.PaymentSessionID != nil {
					t.Error("expected failed idempotency record without a payment")
				}
			}
		})
	}
}
