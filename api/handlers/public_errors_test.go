package handlers

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"core/models"
	"core/repositories"
	"core/types"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"golang.org/x/oauth2"
)

const privateDiagnostic = "dial tcp 127.0.0.1:1: connect: connection refused (private-marker)"

func TestOIDCExchangeReasonOmitsPrivateDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{&oauth2.RetrieveError{ErrorCode: "invalid_client", ErrorDescription: privateDiagnostic}, "invalid_client"},
		{fmt.Errorf("exchange: %w", &oauth2.RetrieveError{ErrorCode: "invalid_grant"}), "invalid_grant"},
		{&oauth2.RetrieveError{ErrorCode: privateDiagnostic, ErrorDescription: privateDiagnostic,
			ErrorURI: privateDiagnostic, Body: []byte(privateDiagnostic)}, "provider_error"},
		{fmt.Errorf("exchange: %w", context.DeadlineExceeded), "timeout"},
		{errors.New(privateDiagnostic), "exchange_failed"},
	} {
		if got := oidcExchangeReason(tc.err); got != tc.want {
			t.Errorf("expected safe OIDC reason %q, got %q", tc.want, got)
		}
	}
}

type unavailablePaymentDomain struct{ fakeV1DomainLookup }

func (unavailablePaymentDomain) FindByAPIKey(types.DomainParams) (*models.Domain, error) {
	return nil, errors.New(privateDiagnostic)
}

type unavailablePaymentWallet struct{ *fakePaymentWalletRepo }

func (unavailablePaymentWallet) Create(types.WalletParams) (*models.Wallet, error) {
	return nil, errors.New(privateDiagnostic)
}

type unavailablePaymentKeys struct{ *fakePaymentIdempotencyRepo }

func (unavailablePaymentKeys) Begin(context.Context, uuid.UUID, uuid.UUID, string, string, time.Duration) (*models.IdempotencyKey, bool, error) {
	return nil, false, errors.New(privateDiagnostic)
}

func TestPaymentErrorEnvelopesOmitInternalFailures(t *testing.T) {
	const payload = `{"order_id":"offline","amount":"10","currency":"USD"}`
	for _, version := range []struct {
		mode        paymentCreateMode
		path, field string
	}{
		{paymentCreateModeLegacy, "/payments/create", "error"},
		{paymentCreateModeV1, "/api/v1/payment/create", "message"},
	} {
		for _, tc := range []struct {
			name    string
			setup   func(*PaymentHandlerDeps)
			payload string
			status  int
			want    string
		}{
			{"domain", func(d *PaymentHandlerDeps) {
				d.DomainRepo = unavailablePaymentDomain{}
				d.RequireSignature = version.mode == paymentCreateModeV1
			}, payload, 401, "invalid API credentials"},
			{"wallet", func(d *PaymentHandlerDeps) { d.WalletRepo = unavailablePaymentWallet{} }, payload, 500, "wallet creation failed"},
			{"keys", func(d *PaymentHandlerDeps) {
				d.IdempotencyRepo = unavailablePaymentKeys{newFakePaymentIdempotencyRepo()}
			}, payload, 500, "idempotency check failed"},
			{"malformed", func(*PaymentHandlerDeps) {}, `{"order_id":{}}`, 400, "Invalid JSON body"},
		} {
			t.Run(version.field+"/"+tc.name, func(t *testing.T) {
				deps, _, repo, _ := newPaymentCreateHandlerTestDeps(nil, nil)
				tc.setup(&deps)
				app := fiber.New()
				app.Post(version.path, handlePaymentCreate(deps, version.mode))
				status, body := performPaymentCreateRequest(t, app, version.path, tc.payload, "error-case")
				if status != tc.status || body[version.field] != tc.want || len(body) != 2 || repo.createCalls != 0 {
					t.Fatalf("status=%d response=%v session count=%d", status, body, repo.createCalls)
				}
				if version.mode == paymentCreateModeV1 && body["result"] != "error" || version.mode == paymentCreateModeLegacy && body["success"] != false {
					t.Fatalf("unexpected envelope %v", body)
				}
			})
		}
	}
}

func TestTransferErrorsOnlyUseKnownBusinessReasons(t *testing.T) {
	for _, expected := range []error{
		repositories.ErrRefundLimitExceeded,
		outboundPolicyError("velocity limit exceeded"),
	} {
		err := fmt.Errorf("%s: %w", privateDiagnostic, expected)
		if got := transferErrorMessage(err, "failed"); got != expected.Error() {
			t.Fatalf("got %q, want %q", got, expected)
		}
	}
	if got := transferErrorMessage(fmt.Errorf("%s: %w", privateDiagnostic, repositories.ErrInsufficientAvailableBalance), "failed"); got != insufficientBalanceMessage {
		t.Fatalf("insufficient balance returned %q", got)
	}
	if got := transferErrorMessage(errors.New(privateDiagnostic), "failed"); got != "failed" {
		t.Fatalf("unknown error returned %q", got)
	}
	status, message := idempotencyCheckError(fmt.Errorf("%s: %w", privateDiagnostic, repositories.ErrIdempotencyConflict))
	if status != fiber.StatusConflict || message != repositories.ErrIdempotencyConflict.Error() {
		t.Fatalf("unexpected conflict %d %q", status, message)
	}
}

func TestTransferStatusHidesHistoricalProviderErrors(t *testing.T) {
	payout := models.WithdrawalRequest{Status: models.WithdrawalStatusProcessing, Error: privateDiagnostic, TxHash: "test-hash"}
	refund := models.Refund{Status: models.RefundStatusFailed, Error: privateDiagnostic}
	responses := []fiber.Map{v1PayoutResponse(payout), v1RefundResponse(refund)}
	for _, response := range responses {
		if msg, ok := response["error"].(string); !ok || msg == "" {
			t.Fatal("missing public error")
		}
	}
	if responses[0]["tx_hash"] != payout.TxHash || responses[0]["status"] != payout.Status || responses[1]["status"] != refund.Status {
		t.Fatal("transfer status or transaction hash changed")
	}
	if got := v1RefundResponse(models.Refund{})["error"]; got != "" {
		t.Fatalf("unexpected error %v", got)
	}
	views := []any{responses, dealerWithdrawalViews([]models.WithdrawalRequest{payout}), dealerRefundViews([]models.Refund{refund})}
	serialized, err := json.Marshal(views)
	if err != nil || strings.Contains(string(serialized), "private-marker") {
		t.Fatalf("transfer detail exposed or serialization failed: %v", err)
	}
}

func TestPublicReadinessOmitsCheckDiagnostics(t *testing.T) {
	checks := []types.V1ReadinessCheck{
		{Name: "database", OK: false, Error: privateDiagnostic},
		{Name: "chain.ethereum.provider_health", OK: true, Details: "selected=private-marker"},
	}
	public := v1PublicReadinessChecks(checks)
	if len(public) != 2 || public[0].OK || public[0].Error == "" || !public[1].OK || public[1].Error != "" {
		t.Fatalf("incorrect public check results: %+v", public)
	}
	if checks[0].Error != privateDiagnostic || checks[1].Details != "selected=private-marker" {
		t.Fatal("operator diagnostics changed")
	}
	body, err := json.Marshal(public)
	if err != nil || strings.Contains(string(body), "private-marker") {
		t.Fatalf("check details exposed or serialization failed: %v", err)
	}
}

func TestLoginFlashDiscardsLegacyOIDCDiagnostics(t *testing.T) {
	app := fiber.New()
	app.Get("/login", func(c fiber.Ctx) error {
		var data DealerPageData
		applyFlash(c, &data)
		return c.SendString(data.OIDCDebug)
	})
	req := httptest.NewRequest(http.MethodGet, "/login", nil)
	req.AddCookie(&http.Cookie{Name: flashDebugCookie, Value: base64.RawURLEncoding.EncodeToString([]byte(privateDiagnostic))})
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.ContentLength != 0 {
		t.Fatalf("legacy diagnostics still rendered, status=%d size=%d", resp.StatusCode, resp.ContentLength)
	}
}
